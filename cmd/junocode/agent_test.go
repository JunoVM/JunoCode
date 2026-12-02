// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAgentUIPlain(t *testing.T) {
	var b bytes.Buffer
	u := &ui{out: &b}
	u.handle("agent.thinking", nil)
	u.handle("agent.delta", map[string]any{"text": "hello"})
	u.handle("agent.tool_call", map[string]any{"name": "bash", "args": map[string]any{"command": "ls  -la"}})
	u.handle("agent.reasoning", map[string]any{"ms": 5, "bytes": 99})
	u.handle("agent.turn_end", map[string]any{"reason": "final"})
	got := b.String()
	want := "thought for 0s\nhello\n> bash ls -la\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if strings.Contains(got, "\x1b") {
		t.Fatal("escape codes on a non-tty")
	}
}

func TestAgentUITTYStatus(t *testing.T) {
	var b bytes.Buffer
	u := &ui{out: &b, tty: true}
	u.handle("agent.thinking", nil)
	u.think = time.Now().Add(-3 * time.Second)
	u.tick()
	u.handle("agent.reasoning", nil)
	s := b.String()
	if !strings.Contains(s, "thinking… 3s") || !strings.Contains(s, "thought for 3s") {
		t.Fatalf("status lines missing: %q", s)
	}
	if strings.Count(s, "\n") != 1 {
		t.Fatalf("status must stay on one line: %q", s)
	}
}

func TestAgentUIApproval(t *testing.T) {
	var b bytes.Buffer
	u := &ui{out: &b}
	u.handle("agent.approval", map[string]any{"id": "a1", "class": "run", "summary": "make"})
	u.handle("agent.approval", map[string]any{"id": "a2", "class": "write", "summary": "x"})
	if _, _, ok := u.answer("maybe"); ok {
		t.Fatal("bad answer accepted")
	}
	if id, d, _ := u.answer("y"); id != "a1" || d != "approve" {
		t.Fatalf("%s %s", id, d)
	}
	if id, d, _ := u.answer("a"); id != "a2" || d != "always" {
		t.Fatalf("%s %s", id, d)
	}
}

func TestUsageLine(t *testing.T) {
	if got := usageLine(12300, 9800, 410); got != "12.3k in (9.8k cached) · 410 out" {
		t.Fatal(got)
	}
}

func TestIsAnswerStray(t *testing.T) {
	for _, l := range []string{"a", " Y ", "no", "always", "yes", "n"} {
		if !isAnswer(l) {
			t.Fatalf("%q must be treated as an approval answer", l)
		}
	}
	for _, l := range []string{"", "ab", "yes please", ":q", "fix it"} {
		if isAnswer(l) {
			t.Fatalf("%q must go to the model", l)
		}
	}
}

func TestAgentCommand(t *testing.T) {
	for _, c := range []struct {
		in, cmd string
		unknown bool
	}{
		{"/exit", ":q", false}, {"/quit", ":q", false}, {"/help", ":help", false},
		{":commands", ":help", false}, {":r", ":r", false}, {":bogus", "", true},
		{"/foo", "", true}, {"/tmp/x", "", false}, {"/tmp/x is broken", "", false},
		{"hello", "", false}, {"/", "", false},
	} {
		cmd, unk := agentCommand(c.in)
		if cmd != c.cmd || unk != c.unknown {
			t.Errorf("%q: got %q,%v want %q,%v", c.in, cmd, unk, c.cmd, c.unknown)
		}
	}
}

// Non-tty stdin is read in blocks: a message ends at a blank line or at
// the end of the input, never at every line.
func TestReadMessages(t *testing.T) {
	got := func(in string) []string {
		ch := make(chan string, 8)
		readMessages(strings.NewReader(in), ch)
		var out []string
		for m := range ch {
			out = append(out, m)
		}
		return out
	}
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"fix the\nbug in parse\n\nrun the tests\n", []string{"fix the\nbug in parse", "run the tests"}},
		{"one line\ntwo lines", []string{"one line\ntwo lines"}},
		{":q\n", []string{":q"}},
		{"", nil},
		{"\n\n", nil},
	} {
		if out := got(tc.in); !slices.Equal(out, tc.want) {
			t.Errorf("readMessages(%q) = %q, want %q", tc.in, out, tc.want)
		}
	}
}
