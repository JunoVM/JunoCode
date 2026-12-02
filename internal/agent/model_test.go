// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
)

// modelProv records the model of each request and accepts "ok/..." specs.
type modelProv struct {
	provider.Provider
	mu     sync.Mutex
	models []string
}

func (p *modelProv) Stream(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	p.mu.Lock()
	p.models = append(p.models, req.Model)
	p.mu.Unlock()
	in, err := p.Provider.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make(chan provider.Chunk)
	go func() {
		defer close(out)
		for c := range in {
			out <- c
		}
		out <- provider.Chunk{Usage: &provider.Usage{Prompt: 10, Completion: 1}}
	}()
	return out, nil
}

func (p *modelProv) Validate(s string) error {
	if !strings.HasPrefix(s, "ok/") {
		return os.ErrInvalid
	}
	return nil
}

func modelAgent(t *testing.T, model string, steps ...provider.MockResponse) (*agent.Agent, *modelProv, *txLog) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "f.txt"), []byte("x\n"), 0o644)
	p := &modelProv{Provider: script(t, steps...)}
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: p, SB: l, Spawner: l, Model: model,
		Pool: &agenttest.Pool{Dir: ws, N: 2}, Tx: tx, Approve: allowAll})
	return a, p, tx
}

func TestSubagentInheritsAndOverridesModel(t *testing.T) {
	a, p, _ := modelAgent(t, "ok/parent",
		tcs(spawn("s1", nil)), provider.MockResponse{Text: "child1"}, // child inherits ok/parent
		tcs(spawn("s2", map[string]any{"model": "ok/other"})), provider.MockResponse{Text: "child2"},
		tcs(spawn("s3", map[string]any{"model": "bad/x"})),
		provider.MockResponse{Text: "end"})
	a.Send("go")
	a.Wait()
	// parent, child1, parent, parent, child2, parent, parent(after s3 failed) ...
	got := strings.Join(p.models, " ")
	if !strings.HasPrefix(got, "ok/parent ok/parent ok/parent ok/other ok/parent ok/parent") {
		t.Fatalf("models: %s", got)
	}
	u := a.Usage()
	if u["ok/parent"].Prompt != 50 || u["ok/other"].Prompt != 10 || u["ok/other"].Completion != 1 {
		t.Fatalf("usage: %+v", u)
	}
}

func TestSetModelAppliesToNextRequest(t *testing.T) {
	a, p, _ := modelAgent(t, "ok/one", provider.MockResponse{Text: "a"}, provider.MockResponse{Text: "b"})
	a.Send("1")
	a.Wait()
	a.SetModel("ok/two")
	a.Send("2")
	a.Wait()
	if strings.Join(p.models, " ") != "ok/one ok/two" || a.Model() != "ok/two" {
		t.Fatalf("%v %s", p.models, a.Model())
	}
	if m, _, _, _ := a.Limits(); m != "ok/two" {
		t.Fatal(m)
	}
}
