// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

// The route helper cell (jc-llm) must be gone when the daemon leaves by any
// path but Crash: a fake juno records every call it gets.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/store"
)

// fakeJuno is a juno binary stand-in: it appends its argv to a log and
// answers the --json replies junogo reads. rm sleeps first, so a caller that
// returns before the removal is over is caught.
type fakeJuno struct {
	bin string
	log string
}

func newFakeJuno(t *testing.T) *fakeJuno {
	t.Helper()
	dir := t.TempDir()
	f := &fakeJuno{bin: filepath.Join(dir, "juno"), log: filepath.Join(dir, "calls")}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_JUNO_LOG"
case "$1" in
ps)  printf '{"ok":true,"cells":%s}\n' "${FAKE_JUNO_CELLS:-[]}" ;;
rm)  sleep "${FAKE_JUNO_RM_SLEEP:-0}"; printf '{"ok":true}\n' ;;
*)   printf '{"ok":true}\n' ;;
esac
`
	if err := os.WriteFile(f.bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_JUNO_LOG", f.log)
	t.Setenv("FAKE_JUNO_RM_SLEEP", "0.3")
	t.Setenv("FAKE_JUNO_CELLS", "[]")
	return f
}

// cells sets what ps reports.
func (f *fakeJuno) cells(t *testing.T, names ...string) {
	t.Helper()
	rows := make([]map[string]string, 0, len(names))
	for _, n := range names {
		rows = append(rows, map[string]string{"name": n, "state": "running"})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_JUNO_CELLS", string(b))
}

func (f *fakeJuno) calls(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(f.log)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func (f *fakeJuno) reset() { os.WriteFile(f.log, nil, 0o600) }

// started reports whether a cell was started.
func (f *fakeJuno) started(t *testing.T, cell string) bool {
	t.Helper()
	for _, c := range f.calls(t) {
		if strings.HasPrefix(c, "run ") && strings.Contains(c, "--name "+cell+" ") {
			return true
		}
	}
	return false
}

// removed reports whether the cell was removed.
func (f *fakeJuno) removed(t *testing.T, cell string) bool {
	t.Helper()
	for _, c := range f.calls(t) {
		if strings.HasPrefix(c, "rm ") && strings.Contains(c, " "+cell+" ") {
			return true
		}
	}
	return false
}

// routeCfg configures one remote profile, so the registry starts jc-llm.
func routeCfg(t *testing.T, f *fakeJuno) store.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte("provider = openai\nbase-url = https://example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := store.LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	cfg.JunoBin = f.bin
	return cfg
}

// startIdle is startServer with an idle-exit deadline (0: never).
func startIdle(t *testing.T, cfg store.Config, idle time.Duration) (*Server, store.Dirs) {
	t.Helper()
	dirs := isolate(t)
	s, err := New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.IdleExit = idle
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	return s, dirs
}

// startRoute drives one provider request: the registry builds its route and
// the first dial starts the helper cell (the cell socket is not there, so
// the request itself fails).
func startRoute(t *testing.T, s *Server, f *fakeJuno) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.reg.Stream(ctx, provider.Request{Model: "m1"})
	if !f.started(t, "jc-llm") {
		t.Fatalf("route cell not started: %v", f.calls(t))
	}
}

// The Close path removes the helper cell before it returns.
func TestCloseRemovesRouteCell(t *testing.T) {
	f := newFakeJuno(t)
	s, _ := startIdle(t, routeCfg(t, f), 0)
	startRoute(t, s, f)
	f.reset()
	s.Close()
	if !f.removed(t, "jc-llm") {
		t.Fatalf("Close left the route cell: %v", f.calls(t))
	}
}

// The idle-exit path removes it too: the socket goes first, the removal
// after, and Close waits for that before the caller may exit.
func TestIdleExitRemovesRouteCell(t *testing.T) {
	f := newFakeJuno(t)
	s, dirs := startIdle(t, routeCfg(t, f), 500*time.Millisecond)
	startRoute(t, s, f)
	f.reset()
	end := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(dirs.Socket()); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the idle exit never closed the socket")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.Close()
	if !f.removed(t, "jc-llm") {
		t.Fatalf("idle exit left the route cell: %v", f.calls(t))
	}
}

// Crash is the one path that leaves the cells behind.
func TestCrashLeavesRouteCell(t *testing.T) {
	f := newFakeJuno(t)
	s, _ := startIdle(t, routeCfg(t, f), 0)
	startRoute(t, s, f)
	f.reset()
	s.Crash()
	s.Close()
	if f.removed(t, "jc-llm") {
		t.Fatalf("Crash removed the route cell: %v", f.calls(t))
	}
}
