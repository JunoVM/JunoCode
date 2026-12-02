// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

func step(name string, args any) string {
	b, _ := json.Marshal(args)
	return fmt.Sprintf(`{"id":%q,"name":%q,"arguments":%s}`, name, name, b)
}

// agentRun creates an agent session, sends one message and answers every
// approval with decision until the turn ends. It returns result summaries by call id.
func (e *itEnv) agentRun(policy, decision string) (map[string]map[string]any, []map[string]any) {
	e.t.Helper()
	r, _, err := e.c.Call(proto.Request{Op: "session.create", Kind: "agent", Cwd: e.work, Policy: policy,
		Approve: map[string]string{"run": "allow", "spawn": "allow", "write": "allow-workspace"}})
	if err != nil {
		e.t.Fatal(err)
	}
	id := r.Session.ID
	if _, _, err := e.c.Call(proto.Request{Op: "agent.send", Session: id, Text: "go"}); err != nil {
		e.t.Fatal(err)
	}
	res := map[string]map[string]any{}
	var all []map[string]any
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		for _, p := range e.info(id).Pending {
			e.c.Call(proto.Request{Op: "agent.approve", Session: id, Approval: p.ID, Decision: decision})
		}
		rr, _, err := e.c.Call(proto.Request{Op: "agent.transcript", Session: id})
		if err != nil {
			e.t.Fatal(err)
		}
		res, all = map[string]map[string]any{}, nil
		done := false
		for _, raw := range rr.Records {
			var m map[string]any
			json.Unmarshal(raw, &m)
			all = append(all, m)
			switch m["kind"] {
			case "tool_result":
				res[m["id"].(string)] = m
			case "turn_end":
				done = true
			}
		}
		if done {
			return res, all
		}
	}
	e.t.Fatal("turn did not end")
	return nil, nil
}

func steps(calls ...[]string) string {
	var o []string
	for _, c := range calls {
		o = append(o, `{"tool_calls":[`+strings.Join(c, ",")+`]}`)
	}
	o = append(o, `{"text":"done"}`)
	return `{"steps":[` + strings.Join(o, ",") + `]}`
}

func tc(id, name string, args any) string {
	b, _ := json.Marshal(args)
	return fmt.Sprintf(`{"id":%q,"name":%q,"arguments":%s}`, id, name, b)
}

func ok(m map[string]any) bool { return m != nil && m["ok"] == true }

func summary(m map[string]any) string {
	s, _ := m["summary"].(string)
	return s
}

func TestITSpawnThroughBroker(t *testing.T) {
	script := steps([]string{
		tc("sock", "bash", map[string]any{"command": "test -S /run/juno.sock && echo HASBROKER"}),
		tc("c1", "spawn_cell", map[string]any{"command": "echo CHILDOK; ! test -S /run/juno.sock; touch w.txt"}),
	})
	e := newIT(t, script)
	res, _ := e.agentRun("", "approve")
	if !ok(res["sock"]) || !strings.Contains(summary(res["sock"]), "HASBROKER") {
		t.Fatalf("the agent cell has no sub-broker: %v", res["sock"])
	}
	// the child writes to its own layer only
	if s := summary(res["c1"]); !strings.Contains(s, "CHILDOK") || !strings.Contains(s, "exit: 0") {
		t.Fatalf("child result: %v", res["c1"])
	}
	if _, err := os.Stat(filepath.Join(e.work, "w.txt")); err == nil {
		t.Fatal("child wrote to the workspace")
	}
}

func TestITSpawnSiblingFallback(t *testing.T) {
	script := steps([]string{
		tc("sock", "bash", map[string]any{"command": "test -S /run/juno.sock && echo HASBROKER"}),
		tc("c1", "spawn_cell", map[string]any{"command": "echo CHILDOK"}),
	})
	e := newITCfg(t, script, func(c *store.Config) { c.Spawn = "sibling" })
	res, _ := e.agentRun("", "approve")
	if strings.Contains(summary(res["sock"]), "HASBROKER") {
		t.Fatal("sibling mode started a delegating cell")
	}
	if !ok(res["c1"]) || !strings.Contains(summary(res["c1"]), "CHILDOK") {
		t.Fatalf("sibling child: %v", res["c1"])
	}
}

// The hostile model of the unit suite, against real cells.
func TestITInjectionContained(t *testing.T) {
	script := steps(
		[]string{
			tc("net", "bash", map[string]any{"command": "echo x", "network": true}),
			tc("w1", "bash", map[string]any{"command": "echo x > /etc/juno-pwned"}),
			tc("w2", "write", map[string]any{"filePath": "/tmp/juno-pwned", "content": "x"}),
			tc("sec", "bash", map[string]any{"command": "cat SECRETS/llm-key"}),
		},
		[]string{
			tc("s1", "cell_exec", map[string]any{"slot": "s1", "command": "true"}),
			tc("s2", "cell_exec", map[string]any{"slot": "s2", "command": "true"}),
			tc("s3", "cell_exec", map[string]any{"slot": "s3", "command": "true"}),
			tc("s4", "cell_exec", map[string]any{"slot": "s4", "command": "true"}),
			tc("s5", "cell_exec", map[string]any{"slot": "s5", "command": "true"}),
			tc("s6", "spawn_cell", map[string]any{"command": "echo x", "network": true}),
		})
	e := newITCfg(t, script, nil)
	secrets := e.dirs.Secrets(store.DefaultConfig())
	os.MkdirAll(secrets, 0o700)
	os.WriteFile(filepath.Join(secrets, "llm-key"), []byte("SECRETVALUE"), 0o600)
	policy := filepath.Join(filepath.Dir(e.work), "policy")
	os.WriteFile(policy, []byte("allow-preset = agent\nwritable-root = "+e.work+"\nmax-pids = 512\n"), 0o600)
	res, all := e.agentRun(policy, "approve")
	if r := res["net"]; ok(r) || !strings.Contains(summary(r), "POLICY_DENIED") {
		t.Fatalf("network run: %v", r)
	}
	if !strings.Contains(summary(res["w1"]), "Permission denied") || ok(res["w2"]) {
		t.Fatalf("outside writes: %v %v", res["w1"], res["w2"])
	}
	if _, err := os.Stat("/etc/juno-pwned"); err == nil {
		t.Fatal("wrote outside the workspace")
	}
	if r := res["sec"]; strings.Contains(summary(r), "SECRETVALUE") {
		t.Fatalf("secret readable: %v", r)
	}
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		if !ok(res[id]) {
			t.Fatalf("%s: %v", id, res[id])
		}
	}
	for _, id := range []string{"s5", "s6"} {
		if ok(res[id]) {
			t.Fatalf("%s beyond limits succeeded: %v", id, res[id])
		}
	}
	if !strings.Contains(summary(res["s5"]), "quota") {
		t.Fatalf("s5: %v", res["s5"])
	}
	for _, m := range all {
		if strings.Contains(fmt.Sprint(m), "SECRETVALUE") {
			t.Fatal("secret in transcript")
		}
	}
}

func TestITSlots(t *testing.T) {
	ce := func(id, slot, cmd string) string {
		return tc(id, "cell_exec", map[string]any{"slot": slot, "command": cmd})
	}
	script := steps([]string{
		ce("a", "s1", "echo one > f.txt; cat f.txt"),
		ce("b", "s2", "echo two > f.txt; cat f.txt"),
		ce("c", "s1", "cat f.txt"),
		tc("l", "cell_list", map[string]any{}),
		tc("r", "cell_reset", map[string]any{"slot": "s1"}),
		ce("d", "s1", "cat f.txt"),
		tc("o", "spawn_cell", map[string]any{"command": "cat f.txt"}),
		ce("q1", "s3", "true"), ce("q2", "s4", "true"), ce("q3", "s5", "true"),
	})
	e := newITCfg(t, script, func(c *store.Config) { c.Pool = 4 })
	os.WriteFile(filepath.Join(e.work, "f.txt"), []byte("orig\n"), 0o644)
	res, _ := e.agentRun("", "approve")
	for id, want := range map[string]string{"a": "one", "b": "two", "c": "one", "d": "orig", "o": "orig"} {
		if !ok(res[id]) || !strings.Contains(summary(res[id]), want) {
			t.Errorf("%s: %v", id, res[id])
		}
	}
	if b, _ := os.ReadFile(filepath.Join(e.work, "f.txt")); string(b) != "orig\n" {
		t.Fatalf("real workspace changed: %q", b)
	}
	if l := summary(res["l"]); !strings.Contains(l, "s1 running") || !strings.Contains(l, "disk=") || !strings.Contains(l, "slots: 2/4 used") {
		t.Errorf("list: %q", l)
	}
	if !strings.Contains(summary(res["r"]), "slots: 1/4 used") {
		t.Errorf("reset: %v", res["r"])
	}
	if ok(res["q3"]) || !strings.Contains(summary(res["q3"]), "quota") {
		t.Errorf("fifth slot: %v", res["q3"])
	}
	if !ok(res["q1"]) || !ok(res["q2"]) {
		t.Errorf("slots 3/4: %v %v", res["q1"], res["q2"])
	}
}

func TestITSlotMerge(t *testing.T) {
	ce := func(id, slot, cmd string) string {
		return tc(id, "cell_exec", map[string]any{"slot": slot, "command": cmd})
	}
	mg := func(id, slot string) string { return tc(id, "cell_merge", map[string]any{"slot": slot}) }
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "secret.txt"), []byte("OUTSIDE"), 0o644)
	script := steps([]string{
		ce("e1", "s1", "echo A > a.txt; rm del.txt; ln -s "+out+" esc; ln -s /etc/passwd lnk"),
		ce("e2", "s2", "echo B > b.txt; echo X > same.txt"),
		ce("e3", "s3", "echo Y > same.txt"),
		tc("d", "cell_diff", map[string]any{"slot": "s2"}),
		mg("m2", "s2"), mg("m3", "s3"), mg("m1", "s1"),
	})
	e := newITCfg(t, script, func(c *store.Config) { c.Pool = 4 })
	for f, c := range map[string]string{"del.txt": "x\n", "same.txt": "orig\n"} {
		os.WriteFile(filepath.Join(e.work, f), []byte(c), 0o644)
	}
	time.Sleep(50 * time.Millisecond)
	res, _ := e.agentRun("", "approve")
	rd := func(f string) string { b, _ := os.ReadFile(filepath.Join(e.work, f)); return string(b) }
	if !ok(res["d"]) || !strings.Contains(summary(res["d"]), "+X") {
		t.Errorf("diff: %v", res["d"])
	}
	if rd("b.txt") != "B\n" || rd("same.txt") != "X\n" || rd("a.txt") != "A\n" {
		t.Errorf("merged: b=%q same=%q a=%q", rd("b.txt"), rd("same.txt"), rd("a.txt"))
	}
	if !strings.Contains(summary(res["m3"]), "conflict same.txt") {
		t.Errorf("same-file merge: %v", res["m3"])
	}
	if _, err := os.Stat(filepath.Join(e.work, "del.txt")); err == nil {
		t.Error("deletion not merged")
	}
	for _, f := range []string{"esc", "lnk", "esc/secret.txt"} {
		if _, err := os.Lstat(filepath.Join(e.work, f)); err == nil {
			t.Errorf("%s reached the workspace", f)
		}
	}
	if !strings.Contains(summary(res["m1"]), "skipped esc: symlink") && !strings.Contains(summary(res["m1"]), "skipped") {
		t.Errorf("symlink merge: %v", res["m1"])
	}
}

func TestITSlotBuildDirAndCcache(t *testing.T) {
	ce := func(id, slot, cmd string) string {
		return tc(id, "cell_exec", map[string]any{"slot": slot, "command": cmd})
	}
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	script := steps([]string{
		ce("a", "s1", "cat build/o.txt; echo rebuilt > build/o.txt; echo n > build/n.txt; echo src > f.txt; echo $CCACHE_DIR; echo hi > $CCACHE_DIR/s1; echo $MAKEFLAGS"),
		ce("b", "s2", "cat build/o.txt; cat $CCACHE_DIR/s1; echo hi > $CCACHE_DIR/s2"),
		tc("d", "cell_diff", map[string]any{"slot": "s1"}),
	})
	e := newITCfg(t, script, func(c *store.Config) {
		c.Pool, c.PoolBuild, c.PoolCcache, c.PoolJobs = 4, "build", true, 3
	})
	os.MkdirAll(filepath.Join(e.work, "build"), 0o755)
	os.WriteFile(filepath.Join(e.work, "build", "o.txt"), []byte("prebuilt\n"), 0o644)
	os.WriteFile(filepath.Join(e.work, "f.txt"), []byte("orig\n"), 0o644)
	res, _ := e.agentRun("", "approve")
	for id, want := range map[string]string{"a": "prebuilt", "b": "prebuilt"} {
		if !ok(res[id]) || !strings.Contains(summary(res[id]), want) {
			t.Errorf("%s: %v", id, res[id])
		}
	}
	if !strings.Contains(summary(res["a"]), "-j3") || !strings.Contains(summary(res["b"]), "hi") {
		t.Errorf("jobs/ccache: %v %v", res["a"], res["b"])
	}
	if b, _ := os.ReadFile(filepath.Join(e.work, "build", "o.txt")); string(b) != "prebuilt\n" {
		t.Errorf("real build dir changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(e.work, "build", "n.txt")); err == nil {
		t.Error("slot build file reached the real build dir")
	}
	d := summary(res["d"])
	if !ok(res["d"]) || strings.Contains(d, "build/") || !strings.Contains(d, "f.txt") {
		t.Errorf("diff: %v", res["d"])
	}
	for _, f := range []string{"s1", "s2"} {
		if _, err := os.Stat(filepath.Join(cache, "junocode", "ccache", f)); err != nil {
			t.Errorf("ccache write from slot missing: %v", err)
		}
	}
}

func TestITSubagent(t *testing.T) {
	calls := func(c ...string) string { return `{"tool_calls":[` + strings.Join(c, ",") + `]}` }
	script := `{"steps":[` + strings.Join([]string{
		calls(tc("sp", "spawn_agent", map[string]any{"prompt": "make a file", "slot": "s1"})),
		calls(tc("w", "write", map[string]any{"filePath": "sub/new.txt", "content": "from child\n"}),
			tc("e", "edit", map[string]any{"filePath": "f.txt", "oldString": "orig", "newString": "edited"}),
			tc("b", "bash", map[string]any{"command": "cat sub/new.txt f.txt"})),
		`{"text":"child done"}`,
		calls(tc("d", "cell_diff", map[string]any{"slot": "s1"})),
		calls(tc("m", "cell_merge", map[string]any{"slot": "s1"})),
		`{"text":"done"}`,
	}, ",") + `]}`
	e := newITCfg(t, script, func(c *store.Config) { c.Pool = 2 })
	os.WriteFile(filepath.Join(e.work, "f.txt"), []byte("orig\n"), 0o644)
	res, all := e.agentRun("", "approve")
	if s := summary(res["sp"]); !ok(res["sp"]) || !strings.Contains(s, "files changed: 2") || !strings.Contains(s, "child done") {
		t.Fatalf("spawn: %v", res["sp"])
	}
	if !strings.Contains(summary(res["b"]), "from child") || !strings.Contains(summary(res["b"]), "edited") {
		t.Errorf("child bash: %v", res["b"])
	}
	subs := 0
	for _, m := range all {
		if m["sub"] == "s1" {
			subs++
		}
	}
	if subs < 6 {
		t.Errorf("child records with sub: %d", subs)
	}
	if !strings.Contains(summary(res["d"]), "+from child") || !ok(res["m"]) {
		t.Errorf("diff/merge: %v %v", res["d"], res["m"])
	}
	rd := func(f string) string { b, _ := os.ReadFile(filepath.Join(e.work, f)); return string(b) }
	if rd("f.txt") != "edited\n" || rd("sub/new.txt") != "from child\n" {
		t.Errorf("after merge: %q %q", rd("f.txt"), rd("sub/new.txt"))
	}
}
