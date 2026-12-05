// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
)

type txLog struct {
	mu sync.Mutex
	r  []map[string]any
}

func (l *txLog) Add(kind string, f map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := map[string]any{"kind": kind}
	for k, v := range f {
		m[k] = v
	}
	l.r = append(l.r, m)
}

func (l *txLog) find(kind string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var o []map[string]any
	for _, m := range l.r {
		if m["kind"] == kind {
			o = append(o, m)
		}
	}
	return o
}

func call(id, name string, args any) provider.ToolCall {
	b, _ := json.Marshal(args)
	return provider.ToolCall{ID: id, Name: name, Arguments: b}
}

func script(t *testing.T, steps ...provider.MockResponse) provider.Provider {
	b, _ := json.Marshal(provider.MockScript{Steps: steps})
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := provider.NewMock(p)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func newAgent(t *testing.T, ws string, prov provider.Provider, appr map[string]string) (*agent.Agent, *txLog) {
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	return agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov,
		SB: l, Spawner: l, Tx: tx, Approve: appr}), tx
}

func TestEditRunFix(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "a.txt"), []byte("bad\n"), 0o644)
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "bash", map[string]any{"command": "grep -q good a.txt"})}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("2", "edit", map[string]any{"filePath": "a.txt", "oldString": "bad", "newString": "good"})}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("3", "bash", map[string]any{"command": "grep -q good a.txt"})}},
		provider.MockResponse{Text: "fixed"})
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow", "write": "allow-workspace"})
	if err := a.Send("fix a.txt"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	b, _ := os.ReadFile(filepath.Join(ws, "a.txt"))
	if string(b) != "good\n" {
		t.Fatalf("a.txt = %q", b)
	}
	if n := len(tx.find("tool_call")); n != 3 {
		t.Fatalf("tool_call records = %d", n)
	}
	if n := len(tx.find("decision")); n != 3 {
		t.Fatalf("decision records = %d", n)
	}
}

func TestApprovalDeny(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "write", map[string]any{"filePath": "x", "content": "y"})}},
		provider.MockResponse{Text: "ok"})
	a, tx := newAgent(t, ws, prov, nil)
	a.Send("write")
	deadline := time.Now().Add(5 * time.Second)
	for len(a.Pending()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no approval requested")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := a.Answer(a.Pending()[0].ID, "deny", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if _, err := os.Stat(filepath.Join(ws, "x")); err == nil {
		t.Fatal("denied write happened")
	}
	d := tx.find("decision")
	if len(d) != 1 || d[0]["decision"] != "deny" {
		t.Fatalf("decisions = %v", d)
	}
}

func TestWorkspaceConfinement(t *testing.T) {
	ws := t.TempDir()
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "secret"), []byte("s"), 0o644)
	os.Symlink(out, filepath.Join(ws, "link"))
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "read", map[string]any{"filePath": "../" + filepath.Base(out) + "/secret"}),
			call("2", "read", map[string]any{"filePath": "link/secret"}),
			call("3", "write", map[string]any{"filePath": "link/new", "content": "z"})}},
		provider.MockResponse{Text: "done"})
	a, tx := newAgent(t, ws, prov, map[string]string{"write": "allow-workspace"})
	a.Send("go")
	a.Wait()
	if _, err := os.Stat(filepath.Join(out, "new")); err == nil {
		t.Fatal("write escaped the workspace")
	}
	for _, r := range tx.find("tool_result") {
		if r["ok"] == true {
			t.Fatalf("escape succeeded: %v", r)
		}
	}
}

func TestNetworkAlwaysAsks(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "bash", map[string]any{"command": "true", "network": true})}},
		provider.MockResponse{Text: "ok"})
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow"})
	a.Send("net")
	deadline := time.Now().Add(5 * time.Second)
	for len(a.Pending()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("network run was not held for approval")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := a.Answer(a.Pending()[0].ID, "approve", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	res := tx.find("tool_result")
	if len(res) != 1 || res[0]["ok"] == true || !strings.Contains(res[0]["summary"].(string), "POLICY_DENIED") {
		t.Fatalf("results = %v", res)
	}
}

func TestNetworkDenyPolicy(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "bash", map[string]any{"command": "true", "network": true})}},
		provider.MockResponse{Text: "ok"})
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow", "network": "deny"})
	a.Send("net")
	a.Wait()
	if len(a.Pending()) != 0 || len(tx.find("approval")) != 0 {
		t.Fatal("denied network call left an approval")
	}
	res := tx.find("tool_result")
	if len(res) != 1 || res[0]["ok"] == true || !strings.Contains(res[0]["summary"].(string), "network denied by policy") {
		t.Fatalf("results = %v", res)
	}
	d := tx.find("decision")
	if len(d) != 1 || d[0]["decision"] != "deny" || d[0]["by"] != "policy:deny" {
		t.Fatalf("decisions = %v", d)
	}
}

func waitTick() <-chan time.Time { return time.After(5 * time.Millisecond) }

func TestSearchTools(t *testing.T) {
	ws := t.TempDir()
	os.MkdirAll(filepath.Join(ws, "src/sub"), 0o755)
	os.WriteFile(filepath.Join(ws, "src/a.go"), []byte("needle\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "src/sub/b.go"), []byte("x\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "c.txt"), []byte("needle\n"), 0o644)
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("g", "glob", map[string]any{"pattern": "src/**/*.go"}),
			call("l", "list", map[string]any{"ignore": []string{"*.txt"}}),
			call("s", "grep", map[string]any{"pattern": "need.e", "include": "*.go"})}},
		provider.MockResponse{Text: "done"})
	a, tx := newAgent(t, ws, prov, nil)
	if err := a.Send("find"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	rs := tx.find("tool_result")
	if len(rs) != 3 {
		t.Fatalf("results = %d", len(rs))
	}
	for _, r := range rs {
		if r["ok"] != true {
			t.Fatalf("failed: %v", r)
		}
	}
	if g := rs[0]["summary"].(string); !strings.Contains(g, "src/a.go") || !strings.Contains(g, "src/sub/b.go") {
		t.Errorf("glob: %q", g)
	}
	if l := rs[1]["summary"].(string); strings.Contains(l, "c.txt") || !strings.Contains(l, "src/sub/") {
		t.Errorf("list: %q", l)
	}
	if g := rs[2]["summary"].(string); !strings.Contains(g, "a.go:1:needle") || strings.Contains(g, "c.txt") {
		t.Errorf("grep: %q", g)
	}
}

func TestBatchRunsInModelOrder(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "write", map[string]any{"filePath": "n.txt", "content": "hi"}),
			call("2", "spawn_cell", map[string]any{"argv": []string{"cat", "n.txt"}}),
			call("3", "read", map[string]any{"filePath": "n.txt"})}},
		provider.MockResponse{Text: "done"})
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow", "write": "allow-workspace", "spawn": "allow"})
	if err := a.Send("go"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	rs := tx.find("tool_result")
	if len(rs) != 3 {
		t.Fatalf("results = %d", len(rs))
	}
	for i, id := range []string{"1", "2", "3"} {
		if rs[i]["id"] != id || rs[i]["ok"] != true {
			t.Fatalf("result %d = %v", i, rs[i])
		}
	}
	if s, _ := rs[1]["summary"].(string); !strings.Contains(s, "hi") {
		t.Fatalf("spawn_cell saw %q", s)
	}
}

type restartProv struct{ provider.Provider }

func (restartProv) Stream(_ context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	ch := make(chan provider.Chunk, 8)
	ch <- provider.Chunk{Delta: "partial junk"}
	ch <- provider.Chunk{Restart: true, Note: "stream stalled, retrying (1/2)"}
	ch <- provider.Chunk{Delta: "good answer"}
	close(ch)
	return ch, nil
}

func TestRestartDropsPartial(t *testing.T) {
	ws := t.TempDir()
	tx := &txLog{}
	var mu sync.Mutex
	var notes []string
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: restartProv{}, SB: l, Spawner: l,
		Tx: tx, Emit: func(ev string, d map[string]any) {
			if ev == "restart" {
				mu.Lock()
				notes = append(notes, d["note"].(string))
				mu.Unlock()
			}
		}})
	if err := a.Send("hi"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	mu.Lock()
	defer mu.Unlock()
	e := tx.find("turn_end")
	if len(e) != 1 || e[0]["text"] != "good answer" || len(notes) != 1 {
		t.Fatalf("%v %v", e, notes)
	}
}

func TestMockResponsesFinish(t *testing.T) {
	ws := t.TempDir()
	b, _ := json.Marshal(provider.MockScript{Responses: []provider.MockResponse{
		{Match: "list", Command: "ls"}, {Text: "all done"}}})
	p := filepath.Join(t.TempDir(), "r.json")
	os.WriteFile(p, b, 0o600)
	m, err := provider.NewMock(p)
	if err != nil {
		t.Fatal(err)
	}
	a, tx := newAgent(t, ws, m, map[string]string{"run": "allow"})
	if err := a.Send("list files"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	c := tx.find("tool_call")
	if len(c) != 1 || c[0]["name"] != "bash" {
		t.Fatalf("tool_call records = %v", c)
	}
	if r := tx.find("tool_result"); len(r) != 1 || r[0]["ok"] != true {
		t.Fatalf("tool_result records = %v", r)
	}
	e := tx.find("turn_end")
	if len(e) != 1 || e[0]["reason"] == "max_steps" || e[0]["text"] != "all done" {
		t.Fatalf("turn_end records = %v", e)
	}
}
