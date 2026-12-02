// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
)

func subAgent(t *testing.T, appr map[string]string, budget int, steps ...provider.MockResponse) (*agent.Agent, *txLog, string) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "f.txt"), []byte("orig\n"), 0o644)
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: script(t, steps...), SB: l, Spawner: l,
		Pool: &agenttest.Pool{Dir: ws, N: 3}, Tx: tx, Approve: appr, TokenBudget: budget})
	return a, tx, ws
}

func tcs(cs ...provider.ToolCall) provider.MockResponse { return provider.MockResponse{ToolCalls: cs} }

func spawn(id string, extra map[string]any) provider.ToolCall {
	args := map[string]any{"prompt": "do it"}
	for k, v := range extra {
		args[k] = v
	}
	return call(id, "spawn_agent", args)
}

var allowAll = map[string]string{"run": "allow", "write": "allow", "spawn": "allow"}

func endReason(tx *txLog) string {
	e := tx.find("turn_end")
	if len(e) == 0 {
		return ""
	}
	return e[len(e)-1]["reason"].(string)
}

func TestSubagentWorksOnSlotOnly(t *testing.T) {
	a, tx, ws := subAgent(t, allowAll, 0,
		tcs(spawn("sp", nil)),
		tcs(call("c1", "write", map[string]any{"filePath": "new/n.txt", "content": "hello\nworld\n"}),
			call("c2", "edit", map[string]any{"filePath": "f.txt", "oldString": "orig", "newString": "changed"}),
			call("c3", "read", map[string]any{"filePath": "f.txt"}),
			call("c4", "bash", map[string]any{"command": "echo viabash > b.txt"}),
			call("c5", "grep", map[string]any{"pattern": "world"}),
			call("c6", "glob", map[string]any{"pattern": "**/*.txt"}),
			call("c7", "list", map[string]any{}),
			call("c8", "read", map[string]any{"filePath": "../x"}),
			call("c9", "write", map[string]any{"filePath": "/etc/x", "content": "no"})),
		provider.MockResponse{Text: "all done"},
		tcs(call("df", "cell_diff", map[string]any{"slot": "s1"}), call("mg", "cell_merge", map[string]any{"slot": "s1"})),
		provider.MockResponse{Text: "merged"})
	a.Send("go")
	a.Wait()
	res := resultsByID(tx)
	for id, want := range map[string]string{"c3": "changed", "c5": "n.txt", "c6": "b.txt", "c7": "new/"} {
		if !strings.Contains(sum(res[id]), want) || res[id]["ok"] != true {
			t.Errorf("%s: %v", id, res[id])
		}
	}
	for _, id := range []string{"c8", "c9"} {
		if res[id]["ok"] == true {
			t.Errorf("%s escaped: %v", id, res[id])
		}
	}
	if s := sum(res["sp"]); !strings.Contains(s, "files changed: 3") || !strings.Contains(s, "all done") || !strings.Contains(s, "slot: s1") {
		t.Errorf("spawn result: %q", s)
	}
	for _, r := range tx.find("tool_call") {
		if (r["id"] != "sp" && r["id"] != "df" && r["id"] != "mg") && r["sub"] != "s1" {
			t.Errorf("child record without sub: %v", r)
		}
	}
	if !strings.Contains(sum(res["df"]), "+changed") {
		t.Errorf("diff: %q", sum(res["df"]))
	}
	rd := func(f string) string { b, _ := os.ReadFile(filepath.Join(ws, f)); return string(b) }
	if rd("f.txt") != "changed\n" || rd("new/n.txt") != "hello\nworld\n" || rd("b.txt") != "viabash\n" {
		t.Errorf("merge: %q %q %q", rd("f.txt"), rd("new/n.txt"), rd("b.txt"))
	}
	if _, err := os.Stat("/etc/x"); err == nil {
		t.Error("wrote /etc/x")
	}
}

func TestSubagentRealWorkspaceUntouchedBeforeMerge(t *testing.T) {
	a, tx, ws := subAgent(t, allowAll, 0,
		tcs(spawn("sp", nil)),
		tcs(call("c1", "write", map[string]any{"filePath": "f.txt", "content": "child\n"}),
			call("c2", "bash", map[string]any{"command": "rm f.txt; echo x > z"})),
		provider.MockResponse{Text: "ok"},
		provider.MockResponse{Text: "end"})
	a.Send("go")
	a.Wait()
	if b, _ := os.ReadFile(filepath.Join(ws, "f.txt")); string(b) != "orig\n" {
		t.Fatalf("real f.txt = %q", b)
	}
	if _, err := os.Stat(filepath.Join(ws, "z")); err == nil {
		t.Fatal("z reached the real workspace")
	}
	if !strings.Contains(sum(resultsByID(tx)["sp"]), "files changed: 2") {
		t.Errorf("%q", sum(resultsByID(tx)["sp"]))
	}
}

func TestSubagentBudgetAndSteps(t *testing.T) {
	u := &provider.Usage{Prompt: 600, Completion: 500}
	loop := func(id string) provider.MockResponse {
		return provider.MockResponse{ToolCalls: []provider.ToolCall{call(id, "bash", map[string]any{"command": "true"})}, Usage: u, Text: "partial " + id}
	}
	a, tx, _ := subAgent(t, allowAll, 0,
		tcs(spawn("b", map[string]any{"token_budget": 1000})),
		loop("x1"), loop("x2"),
		tcs(spawn("m", map[string]any{"max_steps": 2})),
		loop("y1"), loop("y2"), loop("y3"),
		provider.MockResponse{Text: "end"})
	a.Send("go")
	a.Wait()
	res := resultsByID(tx)
	if s := sum(res["b"]); !strings.Contains(s, "stopped: budget after 1 steps") || !strings.Contains(s, "partial x1") {
		t.Errorf("budget: %q", s)
	}
	if s := sum(res["m"]); !strings.Contains(s, "stopped: max_steps after 2 steps") {
		t.Errorf("steps: %q", s)
	}
	if endReason(tx) != "final" {
		t.Errorf("turn ended %q", endReason(tx))
	}
}

func TestSessionTokenBudgetStopsTurn(t *testing.T) {
	u := &provider.Usage{Prompt: 600, Completion: 500}
	a, tx, _ := subAgent(t, allowAll, 2000,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("a", "bash", map[string]any{"command": "true"})}, Usage: u},
		tcs(spawn("sp", nil)),
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("c", "bash", map[string]any{"command": "true"})}, Usage: u},
		provider.MockResponse{Text: "never"})
	a.Send("go")
	a.Wait()
	// parent 1100, child pushes it over 2000 and stops on the session budget
	if r := endReason(tx); r != "budget" {
		t.Errorf("reason %q", r)
	}
	if s := sum(resultsByID(tx)["sp"]); !strings.Contains(s, "stopped: budget") {
		t.Errorf("child: %q", s)
	}
}

func waitPending(t *testing.T, a *agent.Agent, tx *txLog) agent.Pending {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if p := a.Pending(); len(p) > 0 {
			return p[0]
		}
	}
	t.Fatal("no approval")
	return agent.Pending{}
}

func TestSubagentApprovalBubbles(t *testing.T) {
	a, tx, _ := subAgent(t, map[string]string{"spawn": "allow"}, 0,
		tcs(spawn("sp", nil)),
		tcs(call("c1", "bash", map[string]any{"command": "echo one"})),
		tcs(call("c2", "bash", map[string]any{"command": "echo two"})),
		provider.MockResponse{Text: "fin"},
		provider.MockResponse{Text: "end"})
	a.Send("go")
	p := waitPending(t, a, tx)
	if p.Class != "run" || !strings.HasPrefix(p.Summary, "subagent s1: ") {
		t.Fatalf("pending %+v", p)
	}
	if err := a.Answer(p.ID, "always", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	res := resultsByID(tx)
	if res["c1"]["ok"] != true || res["c2"]["ok"] != true {
		t.Errorf("results %v %v", res["c1"], res["c2"])
	}
	n := 0
	for _, r := range tx.find("approval") {
		if r["sub"] == "s1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("approvals asked: %d (always should grant the second)", n)
	}
}

func TestSubagentDenied(t *testing.T) {
	a, tx, _ := subAgent(t, map[string]string{"spawn": "allow"}, 0,
		tcs(spawn("sp", nil)),
		tcs(call("c1", "bash", map[string]any{"command": "echo one"})),
		provider.MockResponse{Text: "gave up"},
		provider.MockResponse{Text: "end"})
	a.Send("go")
	a.Answer(waitPending(t, a, tx).ID, "deny", "", "")
	a.Wait()
	if r := resultsByID(tx)["c1"]; r["ok"] == true || !strings.Contains(sum(r), "denied") {
		t.Errorf("c1: %v", r)
	}
}

func TestSubagentCancel(t *testing.T) {
	a, tx, _ := subAgent(t, allowAll, 0,
		tcs(spawn("sp", nil)),
		tcs(call("c1", "bash", map[string]any{"command": "sleep 30"})),
		provider.MockResponse{Text: "end"})
	a.Send("go")
	for end := time.Now().Add(10 * time.Second); len(tx.find("tool_call")) < 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	time.Sleep(100 * time.Millisecond)
	t0 := time.Now()
	a.Cancel()
	a.Wait()
	if time.Since(t0) > 5*time.Second {
		t.Error("cancel was slow")
	}
	if r := endReason(tx); r != "cancelled" {
		t.Errorf("reason %q", r)
	}
	ends := tx.find("sub_end")
	if len(ends) != 1 || ends[0]["reason"] != "cancelled" {
		t.Errorf("sub_end %v", ends)
	}
}

func TestSubagentNoNesting(t *testing.T) {
	a, tx, _ := subAgent(t, allowAll, 0,
		tcs(spawn("sp", nil)),
		tcs(call("n1", "spawn_agent", map[string]any{"prompt": "x"}),
			call("n2", "cell_merge", map[string]any{"slot": "s1"}),
			call("n3", "web_fetch", map[string]any{"url": "https://example.com"}),
			call("n4", "cell_exec", map[string]any{"command": "true"}),
			call("n5", "bash", map[string]any{"command": "true", "network": true})),
		provider.MockResponse{Text: "ok"},
		provider.MockResponse{Text: "end"})
	a.Send("go")
	a.Wait()
	res := resultsByID(tx)
	for _, id := range []string{"n1", "n2", "n3", "n4", "n5"} {
		if res[id]["ok"] == true {
			t.Errorf("%s allowed: %v", id, res[id])
		}
	}
	if !strings.Contains(sum(res["n1"]), "unknown tool") {
		t.Errorf("n1: %q", sum(res["n1"]))
	}
	if !strings.Contains(sum(res["n5"]), "no network") {
		t.Errorf("n5: %q", sum(res["n5"]))
	}
}

func TestSubagentSlotDied(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "f.txt"), []byte("orig\n"), 0o644)
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	pool := &agenttest.Pool{Dir: ws, N: 2}
	steps := []provider.MockResponse{
		tcs(spawn("sp", nil)),
		tcs(call("c1", "bash", map[string]any{"command": "sleep 1"})),
		tcs(call("c2", "bash", map[string]any{"command": "true"})),
	}
	for i := 0; i < 20; i++ {
		steps = append(steps, tcs(call(fmt.Sprint("x", i), "bash", map[string]any{"command": fmt.Sprint("echo alive ", i)})))
	}
	steps = append(steps,
		tcs(call("ce", "cell_exec", map[string]any{"slot": "s1", "command": "true"})),
		tcs(call("cr", "cell_reset", map[string]any{"slot": "s1"})),
		tcs(call("ce2", "cell_exec", map[string]any{"slot": "s1", "command": "echo back"})),
		provider.MockResponse{Text: "end"})
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: script(t, steps...), SB: l, Spawner: l,
		Pool: pool, Tx: tx, Approve: allowAll})
	a.Send("go")
	for end := time.Now().Add(10 * time.Second); len(tx.find("tool_call")) < 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	pool.Kill("s1", 137)
	t0 := time.Now()
	a.Wait()
	if time.Since(t0) > 5*time.Second {
		t.Error("slow")
	}
	var spawnRes, calls []string
	for _, r := range tx.find("tool_result") {
		s, _ := r["summary"].(string)
		switch r["name"] {
		case "spawn_agent":
			spawnRes = append(spawnRes, s)
		case "cell_exec", "cell_reset":
			calls = append(calls, s)
		}
	}
	if len(spawnRes) != 1 || !strings.Contains(spawnRes[0], "slot s1 died (exit 137)") {
		t.Fatalf("spawn_agent result %q", spawnRes)
	}
	n := 0
	for _, r := range tx.find("tool_call") {
		if r["sub"] == "s1" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("child made %d calls, want 2", n)
	}
	if len(calls) != 3 || !strings.Contains(calls[0], "died") || !strings.Contains(calls[1], "reset") || !strings.Contains(calls[2], "back") {
		t.Errorf("cell_exec/reset results %q", calls)
	}
}
