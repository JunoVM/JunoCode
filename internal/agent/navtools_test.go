// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/provider"
)

func results(tx *txLog) []string {
	var out []string
	for _, r := range tx.find("tool_result") {
		s, _ := r["summary"].(string)
		out = append(out, s)
	}
	return out
}

func lastTurnEnd(t *testing.T, tx *txLog) map[string]any {
	e := tx.find("turn_end")
	if len(e) == 0 {
		t.Fatal("no turn_end")
	}
	return e[len(e)-1]
}

// TestLoopGuardStops: the same call with the same result, again and again,
// gets a warning from the third time and ends the turn at the sixth.
func TestLoopGuardStops(t *testing.T) {
	ws := t.TempDir()
	var steps []provider.MockResponse
	for i := 0; i < 20; i++ {
		steps = append(steps, tcs(call(fmt.Sprint("c", i), "bash", map[string]any{"command": "true"})))
	}
	steps = append(steps, provider.MockResponse{Text: "never"})
	a, tx := newAgent(t, ws, script(t, steps...), allowAll)
	a.Send("go")
	a.Wait()
	end := lastTurnEnd(t, tx)
	if end["reason"] != "loop" {
		t.Fatalf("reason %v, want loop", end["reason"])
	}
	if n := len(tx.find("tool_call")); n != 6 {
		t.Fatalf("%d calls ran, want 6", n)
	}
}

// TestLoopGuardPollingOK: the same call whose result changes is a poll, not
// a loop.
func TestLoopGuardPollingOK(t *testing.T) {
	ws := t.TempDir()
	var steps []provider.MockResponse
	for i := 0; i < 10; i++ {
		steps = append(steps, tcs(call(fmt.Sprint("c", i), "bash", map[string]any{"command": "date +%N"})))
	}
	steps = append(steps, provider.MockResponse{Text: "done"})
	a, tx := newAgent(t, ws, script(t, steps...), allowAll)
	a.Send("go")
	a.Wait()
	if end := lastTurnEnd(t, tx); end["reason"] != "final" {
		t.Fatalf("reason %v, want final", end["reason"])
	}
}

func TestTodo(t *testing.T) {
	ws := t.TempDir()
	todos := []map[string]any{{"content": "read code", "status": "done"},
		{"content": "fix bug", "status": "in_progress"}, {"content": "run tests", "status": "pending"}}
	a, tx := newAgent(t, ws, script(t,
		tcs(call("t1", "todo", map[string]any{"todos": todos})),
		tcs(call("t2", "todo", map[string]any{"todos": []map[string]any{{"content": "x", "status": "maybe"}}})),
		provider.MockResponse{Text: "ok"}), allowAll)
	a.Send("go")
	a.Wait()
	r := results(tx)
	if len(r) != 2 || !strings.Contains(r[0], "[x] read code") || !strings.Contains(r[0], "[>] fix bug") ||
		!strings.Contains(r[0], "[ ] run tests") {
		t.Fatalf("todo result %q", r)
	}
	if !strings.Contains(r[1], "bad status") {
		t.Fatalf("bad status accepted: %q", r[1])
	}
}

func TestOutline(t *testing.T) {
	ws := t.TempDir()
	c := "#include <stdio.h>\n#define MAX 4\nstruct cell {\n\tint x;\n};\n" +
		"static int helper(int a)\n{\n\tif (a)\n\t\treturn 1;\n\treturn 0;\n}\n" +
		"int juno_start(struct cell *c, const char *name);\n" +
		"int\nother(void)\n{\n\treturn helper(2);\n}\n"
	g := "package x\n\nimport \"fmt\"\n\ntype T struct{}\n\nfunc (t T) M() {\n\tfmt.Println()\n}\n\nfunc F() {}\n"
	os.WriteFile(filepath.Join(ws, "a.c"), []byte(c), 0o644)
	os.WriteFile(filepath.Join(ws, "b.go"), []byte(g), 0o644)
	a, tx := newAgent(t, ws, script(t,
		tcs(call("o1", "outline", map[string]any{"filePath": "a.c"})),
		tcs(call("o2", "outline", map[string]any{"filePath": "b.go"})),
		tcs(call("o3", "outline", map[string]any{"filePath": "a.txt"})),
		provider.MockResponse{Text: "ok"}), allowAll)
	a.Send("go")
	a.Wait()
	var full []string
	for _, r := range tx.find("tool_result") {
		o, _ := r["output"].(string)
		if o == "" {
			o, _ = r["summary"].(string)
		}
		full = append(full, strings.Join(strings.Fields(o), " "))
	}
	if len(full) != 3 {
		t.Fatalf("results %q", full)
	}
	for _, want := range []string{"2 #define MAX 4", "3 struct cell", "6 static int helper(int a)", "12 int juno_start(", "14 other(void)"} {
		if !strings.Contains(full[0], want) {
			t.Errorf("C outline lacks %q:\n%s", want, full[0])
		}
	}
	if strings.Contains(full[0], "return") || strings.Contains(full[0], "if (a)") {
		t.Errorf("C outline has statements:\n%s", full[0])
	}
	for _, want := range []string{"5 type T struct{}", "7 func (t T) M()", "11 func F()"} {
		if !strings.Contains(full[1], want) {
			t.Errorf("Go outline lacks %q:\n%s", want, full[1])
		}
	}
	if !strings.Contains(full[2], "does not know") {
		t.Errorf("txt: %q", full[2])
	}
}

// TestEmptyReplyNudged: an empty reply is nudged, not taken as the answer;
// three in a row end the turn "empty".
func TestEmptyReplyNudged(t *testing.T) {
	ws := t.TempDir()
	a, tx := newAgent(t, ws, script(t, provider.MockResponse{}, provider.MockResponse{Text: "done"}), allowAll)
	a.Send("go")
	a.Wait()
	if end := lastTurnEnd(t, tx); end["reason"] != "final" || end["text"] != "done" || len(tx.find("nudge")) != 1 {
		t.Fatalf("end %v, nudges %d", end, len(tx.find("nudge")))
	}
	a2, tx2 := newAgent(t, t.TempDir(), script(t, provider.MockResponse{}, provider.MockResponse{}, provider.MockResponse{}), allowAll)
	a2.Send("go")
	a2.Wait()
	if end := lastTurnEnd(t, tx2); end["reason"] != "empty" {
		t.Fatalf("end %v", end)
	}
}
