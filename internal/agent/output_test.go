// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/provider"
)

func waitResult(t *testing.T, tx *txLog) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if r := tx.find("tool_result"); len(r) > 0 {
			return r[0]
		}
		<-waitTick()
	}
	t.Fatal("no tool_result")
	return nil
}

// tool_result carries the folded head and the line count; the full output
// never enters the record (the transcript) but LastOutput has it.
func TestToolResultHeadLinesAndLastOutput(t *testing.T) {
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "bash", map[string]any{"command": "printf 'l1\\nl2\\nl3\\nl4\\nl5\\n'"}),
		}},
		provider.MockResponse{Text: "done"})
	ws := t.TempDir()
	// the run class must be allowed or the turn waits for an approval
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow"})

	a.Send("run it")
	res := waitResult(t, tx)

	// bash prefixes its output with the exit line
	if got, _ := res["head"].([]string); len(got) != 3 || got[1] != "l1" || got[2] != "l2" {
		t.Fatalf("head = %#v", res["head"])
	}
	if got, _ := res["lines"].(int); got != 6 {
		t.Fatalf("lines = %#v", res["lines"])
	}
	if _, has := res["output"]; has {
		t.Fatal("the full output must not be in the record")
	}
	// LastOutput has the whole thing, with the record's id and tool name
	id, name, out := a.LastOutput()
	if name != "bash" {
		t.Fatalf("name = %q", name)
	}
	if id != mustID(t, res) {
		t.Fatalf("id = %q, record id = %q", id, res["id"])
	}
	for _, want := range []string{"l1", "l2", "l3", "l4", "l5"} {
		if !strings.Contains(out, want) {
			t.Fatalf("LastOutput misses %q: %q", want, out)
		}
	}
}

func mustID(t *testing.T, m map[string]any) string {
	t.Helper()
	id, _ := m["id"].(string)
	if id == "" {
		t.Fatalf("no id in %#v", m)
	}
	return id
}

// a long result keeps only the first three lines in the record.
func TestToolResultHeadIsCapped(t *testing.T) {
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "bash", map[string]any{"command": "seq 1 50"}),
		}},
		provider.MockResponse{Text: "done"})
	ws := t.TempDir()
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow"})

	a.Send("count")
	res := waitResult(t, tx)

	if got, _ := res["head"].([]string); len(got) != 3 || got[0] != "exit: 0" {
		t.Fatalf("head = %#v", res["head"])
	}
	if got, _ := res["lines"].(int); got != 51 {
		t.Fatalf("lines = %#v", res["lines"])
	}
	_, _, out := a.LastOutput()
	if !strings.Contains(out, "50") {
		t.Fatalf("LastOutput lost the tail: %q", out)
	}
}

// an edit carries its preview diff on the approval (before it runs) and on
// the tool_result (after).
func TestEditDiffOnApprovalAndResult(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\nfunc old() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("e1", "edit", map[string]any{"filePath": "main.go", "oldString": "old", "newString": "new"}),
		}},
		provider.MockResponse{Text: "done"})
	// no approvals configured: the write class waits, so the approval
	// record is written before the tool runs
	a, tx := newAgent(t, ws, prov, nil)

	a.Send("rename it")
	waitPending(t, a, tx)
	appr := tx.find("approval")
	if len(appr) == 0 {
		t.Fatal("no approval record")
	}
	d, _ := appr[0]["diff"].(string)
	if !strings.Contains(d, "-func old()") || !strings.Contains(d, "+func new()") {
		t.Fatalf("approval diff = %q", d)
	}
	id, _ := appr[0]["id"].(string)
	if err := a.Answer(id, "approve", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()

	res := tx.find("tool_result")
	if len(res) == 0 {
		t.Fatal("no tool_result")
	}
	rd, _ := res[0]["diff"].(string)
	if !strings.Contains(rd, "+func new()") {
		t.Fatalf("result diff = %q", rd)
	}
}
