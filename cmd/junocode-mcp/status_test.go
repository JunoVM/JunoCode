// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// The status computed from fixture transcripts: max_steps, an approval
// waiting, a dead session.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
)

// mcpRoot makes a state root as junocode-mcp lays it out, with an
// instance record.
func mcpRoot(t *testing.T) string {
	t.Helper()
	base := os.TempDir()
	if len(base) > 24 {
		base = "/tmp" // keep the socket path short
	}
	root, err := os.MkdirTemp(base, "jcm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	for _, d := range []string{"config/junocode", "run/junocode", "data/junocode/sessions", "state", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func mcpTx(t *testing.T, root, id string, lines ...string) {
	t.Helper()
	dir := filepath.Join(root, "data/junocode/sessions", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"),
		[]byte(joinLines(lines)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

func recJSON(ts int64, kind string, fields map[string]any) string {
	m := map[string]any{"ts": ts, "kind": kind}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func statusOf(t *testing.T, root, id string, alive bool) *Status {
	t.Helper()
	st, err := sessionStatus(dirs(root), id, alive)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A turn that hit the step limit: reason max_steps, steps at the limit,
// the counts status reports.
func TestStatusMaxSteps(t *testing.T) {
	root := mcpRoot(t)
	if err := os.WriteFile(filepath.Join(root, "config/junocode/config"), []byte("max-steps = 40\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := int64(1700000000000)
	mcpTx(t, root, "deadbeef",
		recJSON(base, "user", map[string]any{"text": "go"}),
		recJSON(base+1000, "tool_call", map[string]any{"id": "c1", "name": "read", "args": map[string]any{"filePath": "a.go"}}),
		recJSON(base+120000, "tool_call", map[string]any{"id": "c2", "name": "write", "args": map[string]any{"filePath": "b.go"}}),
		recJSON(base+130000, "tool_call", map[string]any{"id": "c3", "name": "bash", "args": map[string]any{"command": "cat > x <<EOF"}}),
		recJSON(base+240000, "turn_end", map[string]any{"reason": "max_steps", "steps": 40}),
		recJSON(base+250000, "usage", map[string]any{"model": "m", "spent": 1200, "total_prompt": 1000, "total_completion": 200}))
	st := statusOf(t, root, "deadbeef", false)
	if st.State != "idle" {
		t.Errorf("state = %q, want idle (the turn ended)", st.State)
	}
	if st.TurnEnd != "max_steps" || st.Steps != 40 {
		t.Errorf("turn_end = %q steps = %d, want max_steps 40", st.TurnEnd, st.Steps)
	}
	if st.MaxSteps != 40 {
		t.Errorf("max_steps = %d, want 40 from the config", st.MaxSteps)
	}
	if st.Calls != 3 || st.Writes != 2 || st.Reads != 1 {
		t.Errorf("calls %d writes %d reads %d, want 3/2/1", st.Calls, st.Writes, st.Reads)
	}
	if st.Minutes == nil || *st.Minutes != 2.0 {
		t.Errorf("minutes_to_first_write = %v, want 2", st.Minutes)
	}
	if st.Spent != 1200 || st.Tokens == nil || st.Tokens.Prompt != 1000 || st.Tokens.Completion != 200 {
		t.Errorf("tokens: spent %d detail %+v", st.Spent, st.Tokens)
	}
	// only the write tool's target is known; the shell redirect is counted
	// as a write but its file is not parsed out of the command
	if len(st.Files) != 1 || st.Files[0] != "b.go" {
		t.Errorf("files = %v", st.Files)
	}
}

// An approval without a decision stops everything: state approval, the
// class and summary reported.
func TestStatusApprovalPending(t *testing.T) {
	root := mcpRoot(t)
	base := int64(1700000000000)
	mcpTx(t, root, "cafe0001",
		recJSON(base, "user", map[string]any{"text": "go"}),
		recJSON(base+1000, "tool_call", map[string]any{"id": "c1", "name": "bash", "args": map[string]any{"command": "curl http://x"}}),
		recJSON(base+1100, "approval", map[string]any{"id": "ap1", "call": "c1", "class": "network", "summary": "fetch  http://x"}),
		recJSON(base+1200, "turn_end", map[string]any{"reason": "max_steps", "steps": 3}),
		recJSON(base+2000, "user", map[string]any{"text": "again"}),
		recJSON(base+3000, "approval", map[string]any{"id": "ap2", "call": "c9", "class": "write", "summary": "edit main.go"}))
	st := statusOf(t, root, "cafe0001", true)
	if st.State != "approval" {
		t.Fatalf("state = %q, want approval", st.State)
	}
	if st.Pending == nil || st.Pending.ID != "ap2" || st.Pending.Class != "write" || st.Pending.Summary != "edit main.go" {
		t.Errorf("pending = %+v, want ap2 write", st.Pending)
	}
}

// An approval answered is not pending any more.
func TestStatusApprovalAnswered(t *testing.T) {
	root := mcpRoot(t)
	base := int64(1700000000000)
	mcpTx(t, root, "cafe0002",
		recJSON(base, "user", map[string]any{"text": "go"}),
		recJSON(base+1000, "approval", map[string]any{"id": "ap1", "class": "write", "summary": "edit a"}),
		recJSON(base+1500, "decision", map[string]any{"id": "ap1", "decision": "approve", "by": "user"}),
		recJSON(base+60000, "turn_end", map[string]any{"reason": "final", "steps": 2}))
	st := statusOf(t, root, "cafe0002", true)
	if st.State != "idle" || st.Pending != nil {
		t.Errorf("state %q pending %+v, want idle none", st.State, st.Pending)
	}
}

// Dead: a turn running and no daemon answering. With a daemon answering it
// is running; with the turn ended it is idle.
func TestStatusDead(t *testing.T) {
	root := mcpRoot(t)
	mcpTx(t, root, "cafe0003",
		recJSON(1700000000000, "user", map[string]any{"text": "go"}))
	st := statusOf(t, root, "cafe0003", false)
	if st.State != "dead" {
		t.Errorf("running turn without daemon: %q, want dead", st.State)
	}
	st = statusOf(t, root, "cafe0003", true)
	if st.State != "running" {
		t.Errorf("running turn with daemon: %q, want running", st.State)
	}
}

// The default max-steps when the config has none.
func TestStatusDefaultSteps(t *testing.T) {
	root := mcpRoot(t)
	mcpTx(t, root, "cafe0004",
		recJSON(1700000000000, "user", map[string]any{"text": "go"}),
		recJSON(1700000060000, "turn_end", map[string]any{"reason": "max_steps", "steps": 100}))
	st := statusOf(t, root, "cafe0004", false)
	if st.MaxSteps != 100 || st.Steps != 100 {
		t.Errorf("steps %d/%d, want 100/100", st.Steps, st.MaxSteps)
	}
}

// instance.json is written and read back.
func TestInstanceRoundTrip(t *testing.T) {
	root := mcpRoot(t)
	in := &Instance{Name: "demo", Workspace: "/tmp/w", PlanFile: "/tmp/w/PLAN.md",
		MaxSteps: 40, Created: 1234, Sessions: []string{"deadbeef"}}
	if err := in.save(root); err != nil {
		t.Fatal(err)
	}
	got, err := loadInstance(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "demo" || got.Workspace != "/tmp/w" || got.MaxSteps != 40 || len(got.Sessions) != 1 {
		t.Errorf("round trip: %+v", got)
	}
}

// A config value the store rejects is reported verbatim, not swallowed.
func TestSpawnBadConfigValue(t *testing.T) {
	root := mcpRoot(t)
	path := filepath.Join(root, "config/junocode/config")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// the store's own wording for a value it refuses: approve.network takes
	// ask or deny per store.ApproveKeys, and deny is the default already.
	// A bad value is "always", which no class accepts
	if err := os.WriteFile(path, []byte("approve.network = always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadConfig(path); err == nil {
		t.Fatal("bad approve.network accepted")
	} else if !strings.Contains(err.Error(), "approve.network must be one of") {
		t.Errorf("error %q does not name the key and its values", err)
	}
	if err := os.WriteFile(path, []byte("max-steps = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadConfig(path); err == nil || !strings.Contains(err.Error(), "bad max-steps") {
		t.Errorf("bad max-steps: %v", err)
	}
}

// A state root spawned by path is recorded and listed, once, while it still
// looks like a root.
func TestListPathRoots(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("JUNOCODE_RUNS", t.TempDir()) // an empty runs dir
	root := filepath.Join(t.TempDir(), "r1")
	if err := os.MkdirAll(filepath.Join(root, "data", "junocode", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	for _, r := range []string{root, root, gone} {
		if err := recordPathRoot(r); err != nil {
			t.Fatal(err)
		}
	}
	if got := pathRoots(); len(got) != 2 {
		t.Fatalf("recorded %v, want root and gone once each", got)
	}
	rows, err := instanceRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != root {
		t.Fatalf("rows %+v, want only %s", rows, root)
	}
}

// A session the daemon still lists busy after its turn ended reads idle,
// as junocode_status reports it.
func TestDaemonRowStateFollowsTranscript(t *testing.T) {
	root := mcpRoot(t)
	base := int64(1700000000000)
	mcpTx(t, root, "feed0001",
		recJSON(base, "user", map[string]any{"text": "go"}),
		recJSON(base+1000, "turn_end", map[string]any{"reason": "done", "steps": 1}))
	d := dirs(root)
	if got := daemonRowState(d, "feed0001", true, "busy", true, false); got != "idle" {
		t.Errorf("state = %q, want idle", got)
	}
	if got := daemonRowState(d, "nosuch", true, "idle", true, false); got != "running" {
		t.Errorf("no transcript: state = %q, want running", got)
	}
}

// parseConfigLines never writes into the shared temp dir: a planted
// symlink at the old fixed name is left untouched.
func TestParseConfigLinesNoTempFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	target := filepath.Join(tmp, "victim")
	if err := os.Symlink(target, filepath.Join(tmp, "jcmcp-cfg")); err != nil {
		t.Fatal(err)
	}
	c, err := parseConfigLines("max-steps = 7\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxSteps != 7 {
		t.Errorf("max-steps = %d, want 7", c.MaxSteps)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink target written: %v", err)
	}
}
