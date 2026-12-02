// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

// session-idle-stop: an idle agent session loses its cell but keeps record
// and transcript, a busy one is left alone, and a stopped one resumes.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/provider"
)

// blockProv blocks every stream until released, so a turn stays busy.
type blockProv struct {
	provider.Provider
	release chan struct{}
}

func (b *blockProv) Stream(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return b.Provider.Stream(ctx, req)
}

func (b *blockProv) Complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return b.Provider.Complete(ctx, req)
}

func waitState(t *testing.T, s *Server, id, want string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if s.lookup(id).Info().State == want {
			return
		}
	}
	t.Fatalf("state %q, want %q", s.lookup(id).Info().State, want)
}

func TestIdleStopAndResume(t *testing.T) {
	s, dirs, c, id := storeAgentSeeds(t, "IDLE1")
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	endWait(t, c, id)
	s.SessionIdleStop = 200 * time.Millisecond
	go s.stopIdleLoop()
	waitState(t, s, id, "idle")
	in := s.lookup(id).Info()
	if in.LastActive == 0 || in.Busy {
		t.Fatalf("info %+v", in)
	}
	// the meta file is written after the agent closes, a moment after the state changes
	var st string
	for end := time.Now().Add(5 * time.Second); st != "idle" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		for _, m := range dirs.LoadMetas() {
			if m.ID == id {
				st = m.State
			}
		}
	}
	if st != "idle" {
		t.Fatalf("stored state %q", st)
	}
	if b, _ := os.ReadFile(filepath.Join(dirs.Session(id), "transcript.jsonl")); !strings.Contains(string(b), "remember IDLE1") {
		t.Fatal("transcript lost")
	}
	// next use resumes it, history intact
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: "again"}); err != nil {
		t.Fatalf("send after idle stop: %v", err)
	}
	for end := time.Now().Add(5 * time.Second); s.lookup(id).Info().State != "running" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
	}
	if st := s.lookup(id).Info().State; st != "running" && st != "idle" {
		t.Fatalf("state %q", st)
	}
	// it stops again once idle: stopped, then resumed, then stopped
	waitState(t, s, id, "idle")
}

func TestIdleStopSkipsBusy(t *testing.T) {
	bp := &blockProv{release: make(chan struct{})}
	s, _, c, id := storeAgentSeeds(t, "IDLE2", func(s *Server) {
		bp.Provider = s.env.Prov
		s.env.Prov = bp
	})
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: "slow"}); err != nil {
		t.Fatal(err)
	}
	s.SessionIdleStop = 100 * time.Millisecond
	go s.stopIdleLoop()
	time.Sleep(600 * time.Millisecond)
	in := s.lookup(id).Info()
	if in.State != "running" || !in.Busy {
		t.Fatalf("busy session touched: %+v", in)
	}
	close(bp.release)
	endWait(t, c, id)
	waitState(t, s, id, "idle")
}

func TestIdleStopOffByDefault(t *testing.T) {
	s, _, c, id := storeAgentSeeds(t, "IDLE3")
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	endWait(t, c, id)
	time.Sleep(300 * time.Millisecond)
	if st := s.lookup(id).Info().State; st != "running" {
		t.Fatalf("state %q", st)
	}
}
