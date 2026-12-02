// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
)

func poolRun(t *testing.T, n int, calls ...provider.ToolCall) (map[string]map[string]any, *agent.Agent, string) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "f.txt"), []byte("orig\n"), 0o644)
	prov := script(t, provider.MockResponse{ToolCalls: calls}, provider.MockResponse{Text: "done"})
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov, SB: l, Spawner: l,
		Pool: &agenttest.Pool{Dir: ws, N: n}, Tx: tx,
		Approve: map[string]string{"run": "allow", "write": "allow-workspace", "spawn": "allow"}})
	a.Send("go")
	a.Wait()
	return resultsByID(tx), a, ws
}

func ce(id, slot, cmd string) provider.ToolCall {
	return call(id, "cell_exec", map[string]any{"slot": slot, "command": cmd})
}

func sum(r map[string]any) string { s, _ := r["summary"].(string); return s }

func TestSlotsIsolatedAndReset(t *testing.T) {
	res, a, ws := poolRun(t, 3,
		ce("a", "s1", "echo one > f.txt; cat f.txt"),
		ce("b", "s2", "echo two > f.txt; cat f.txt"),
		ce("c", "s1", "cat f.txt"),
		ce("d", "", "cat f.txt"),
		call("l", "cell_list", map[string]any{}),
		call("r", "cell_reset", map[string]any{"slot": "s1"}),
		ce("e", "s1", "cat f.txt"),
		call("st", "cell_stop", map[string]any{"slot": "s2"}),
		ce("f", "s2", "true"),
		call("q", "cell_exec", map[string]any{"slot": "s4", "command": "true"}))
	if b, _ := os.ReadFile(filepath.Join(ws, "f.txt")); string(b) != "orig\n" {
		t.Fatalf("real workspace changed: %q", b)
	}
	for id, want := range map[string]string{"a": "one", "b": "two", "c": "one", "d": "orig", "e": "orig"} {
		if !strings.Contains(sum(res[id]), want) {
			t.Errorf("%s: %q", id, sum(res[id]))
		}
	}
	if !strings.Contains(sum(res["a"]), "slots: 1/3 used") || !strings.Contains(sum(res["d"]), "slots: 3/3 used") {
		t.Errorf("usage lines: %q %q", sum(res["a"]), sum(res["d"]))
	}
	if l := sum(res["l"]); !strings.Contains(l, "s1 running") || !strings.Contains(l, "s3 running") {
		t.Errorf("list: %q", l)
	}
	if !strings.Contains(sum(res["r"]), "slots: 2/3 used") {
		t.Errorf("reset: %q", sum(res["r"]))
	}
	if r := res["f"]; r["ok"] == true || !strings.Contains(sum(r), "cell_reset") {
		t.Errorf("exec on stopped slot: %v", r)
	}
	if r := res["q"]; r["ok"] == true || !strings.Contains(sum(r), "quota") {
		t.Errorf("slot beyond quota: %v", r)
	}
	if _, n := limits(a); n != 3 {
		t.Errorf("max slots %d", n)
	}
}

func TestSpawnCellIsOneShot(t *testing.T) {
	res, a, ws := poolRun(t, 2,
		call("x", "spawn_cell", map[string]any{"command": "echo hi > f.txt; cat f.txt"}),
		call("y", "spawn_cell", map[string]any{"command": "cat f.txt"}))
	if !strings.Contains(sum(res["x"]), "hi") || !strings.Contains(sum(res["y"]), "orig") {
		t.Errorf("one-shot: %q %q", sum(res["x"]), sum(res["y"]))
	}
	if !strings.Contains(sum(res["y"]), "slots: 0/2 used") {
		t.Errorf("usage: %q", sum(res["y"]))
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "f.txt")); string(b) != "orig\n" {
		t.Fatalf("real workspace changed: %q", b)
	}
	if _, n := limits(a); n != 2 {
		t.Errorf("max slots %d", n)
	}
}

func limits(a *agent.Agent) (int, int) {
	_, _, c, m := a.Limits()
	return c, m
}

func TestCellDiffMerge(t *testing.T) {
	ws := t.TempDir()
	for f, c := range map[string]string{"f.txt": "orig\n", "g.txt": "g\n", "d.txt": "gone\n"} {
		os.WriteFile(filepath.Join(ws, f), []byte(c), 0o644)
	}
	prov := script(t, provider.MockResponse{ToolCalls: []provider.ToolCall{
		ce("a", "s1", "echo A > f.txt; rm d.txt; echo new > n.txt; ln -s /etc/passwd lnk; printf 'x\\0y' > bin.dat"),
		ce("b", "s2", "echo B > f.txt; echo G > g.txt"),
	}}, provider.MockResponse{Text: "done"})
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov, SB: l, Spawner: l,
		Pool: &agenttest.Pool{Dir: ws, N: 2}, Tx: &txLog{},
		Approve: map[string]string{"run": "allow", "write": "allow", "spawn": "allow"}})
	a.Send("go")
	a.Wait()
	time.Sleep(30 * time.Millisecond)
	d, err := a.CellDiff("s1")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"--- a/f.txt\n+++ b/f.txt", "-orig\n+A", "--- /dev/null\n+++ b/n.txt", "--- a/d.txt\n+++ /dev/null", "-gone",
		"binary file changed: bin.dat", "skipped lnk: symlink"} {
		if !strings.Contains(d, w) {
			t.Errorf("diff lacks %q:\n%s", w, d)
		}
	}
	m, err := a.CellMerge("s1")
	if err != nil || strings.Contains(m, "s1 reset") || !strings.Contains(m, "deleted d.txt") {
		t.Errorf("merge s1 (a skipped symlink keeps the slot): %q %v", m, err)
	}
	rd := func(f string) string { b, _ := os.ReadFile(filepath.Join(ws, f)); return string(b) }
	if rd("f.txt") != "A\n" || rd("n.txt") != "new\n" {
		t.Errorf("merged files: %q %q", rd("f.txt"), rd("n.txt"))
	}
	if _, err := os.Stat(filepath.Join(ws, "d.txt")); err == nil {
		t.Error("deletion not merged")
	}
	if _, err := os.Lstat(filepath.Join(ws, "lnk")); err == nil {
		t.Error("symlink merged")
	}
	m, _ = a.CellMerge("s2")
	if !strings.Contains(m, "conflict f.txt") || !strings.Contains(m, "merged g.txt") {
		t.Errorf("second merge: %q", m)
	}
	if rd("g.txt") != "G\n" || rd("f.txt") != "A\n" {
		t.Errorf("after s2: g=%q f=%q", rd("g.txt"), rd("f.txt"))
	}
	if _, err := a.CellMerge("s2", "../x"); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Errorf("escaping path: %v", err)
	}
	if _, err := a.CellMerge("s3"); err == nil {
		t.Error("merge of a free slot")
	}
}

func TestBuildDirExcludedFromDiffAndMerge(t *testing.T) {
	ws := t.TempDir()
	os.MkdirAll(filepath.Join(ws, "build"), 0o755)
	os.WriteFile(filepath.Join(ws, "build", "o.txt"), []byte("old\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "f.txt"), []byte("orig\n"), 0o644)
	prov := script(t, provider.MockResponse{ToolCalls: []provider.ToolCall{
		ce("a", "s1", "echo new > build/o.txt; echo x > build/n.txt; echo src > f.txt; echo b > buildx"),
		call("d", "cell_diff", map[string]any{"slot": "s1"}),
		call("m", "cell_merge", map[string]any{"slot": "s1"}),
	}}, provider.MockResponse{Text: "done"})
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov, SB: l, Spawner: l,
		Pool: &agenttest.Pool{Dir: ws, N: 2}, Tx: tx, BuildDir: "build",
		Approve: map[string]string{"run": "allow", "write": "allow-workspace", "spawn": "allow"}})
	a.Send("go")
	a.Wait()
	res := resultsByID(tx)
	if d := sum(res["d"]); strings.Contains(d, "build/") || !strings.Contains(d, "f.txt") || !strings.Contains(d, "buildx") {
		t.Errorf("diff: %q", d)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "build", "o.txt")); string(b) != "old\n" {
		t.Errorf("build output merged: %q", b)
	}
	if _, err := os.Stat(filepath.Join(ws, "build", "n.txt")); err == nil {
		t.Error("new build file merged")
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "f.txt")); string(b) != "src\n" {
		t.Errorf("source not merged: %q", b)
	}
}

func TestPoolPrepare(t *testing.T) {
	ws := t.TempDir()
	prov := script(t, provider.MockResponse{ToolCalls: []provider.ToolCall{call("p", "pool_prepare", map[string]any{})}},
		provider.MockResponse{Text: "done"})
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov, SB: l, Spawner: l,
		Pool: &agenttest.Pool{Dir: ws, N: 2}, Tx: tx, PoolBase: "mkdir -p build && echo ok > build/b",
		Approve: map[string]string{"run": "allow"}})
	a.Send("go")
	a.Wait()
	if b, _ := os.ReadFile(filepath.Join(ws, "build", "b")); string(b) != "ok\n" {
		t.Errorf("pool-base did not run in the workspace: %v", resultsByID(tx)["p"])
	}
}
