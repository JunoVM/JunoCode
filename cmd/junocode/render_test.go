// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"strings"
	"testing"
)

// fold appends the count of hidden lines to the head, at its boundaries.

func TestFold(t *testing.T) {
	head := []string{"a", "b", "c"}
	if got := fold(head, 3); len(got) != 3 || got[0] != "a" || got[2] != "c" {
		t.Errorf("fold(head, 3) = %v, want the head unchanged", got)
	}
	if got := fold(head, 4); len(got) != 4 || got[3] != "… 1 more lines" {
		t.Errorf("fold(head, 4) = %v, want one line counted", got)
	}
	if got := fold(head, 6); len(got) != 4 || got[3] != "… 3 more lines" {
		t.Errorf("fold(head, 6) = %v, want three lines counted", got)
	}
	if got := fold(nil, 0); len(got) != 0 {
		t.Errorf("fold(nil, 0) = %v, want nothing", got)
	}
	if got := fold([]string{"a"}, 1); len(got) != 1 {
		t.Errorf("fold(one, 1) = %v, want the line unchanged", got)
	}
}

func TestFmtDuration(t *testing.T) {
	for _, tc := range []struct {
		ms   int64
		want string
	}{
		{0, "0ms"},
		{42, "42ms"},
		{999, "999ms"},
		{1000, "1.0s"},
		{1500, "1.5s"},
		{42_000, "42.0s"},
		{59_999, "59.9s"},
		{60_000, "1m00s"},
		{90_000, "1m30s"},
	} {
		if got := fmtDuration(tc.ms); got != tc.want {
			t.Errorf("fmtDuration(%d) = %q, want %q", tc.ms, got, tc.want)
		}
	}
}

// colorDiff colors a unified diff with a tty and returns it untouched
// without one.

func TestColorDiff(t *testing.T) {
	d := "--- a/f.txt\n+++ b/f.txt\n@@ -1 +1 @@\n-a\n+b\n"
	if plain := colorDiff(d, false); plain != d {
		t.Errorf("non-tty diff changed: %q", plain)
	}
	if plain := colorDiffLine("-a", false); plain != "-a" {
		t.Errorf("non-tty line changed: %q", plain)
	}
	pretty := colorDiff(d, true)
	for _, want := range []string{
		dim + "--- a/f.txt" + reset,
		dim + "+++ b/f.txt" + reset,
		cyanS + "@@ -1 +1 @@" + reset,
		redS + "-a" + reset,
		greenS + "+b" + reset,
	} {
		if !strings.Contains(pretty, want) {
			t.Errorf("missing %q in %q", want, pretty)
		}
	}
}

// the markdown renderer: a fence opened and closed across deltas, a
// heading, a bullet, and a tail held until it completes or is flushed.

func TestMdFenceAcrossDeltas(t *testing.T) {
	var m md
	if s := m.Feed("```go\n", true); s != "╭─ go\n" {
		t.Errorf("fence open = %q", s)
	}
	if s := m.Feed("x := ", true); s != "" {
		t.Errorf("held code = %q, want nothing", s)
	}
	if s := m.Feed("1\n", true); s != "│ x := 1\n" {
		t.Errorf("code line = %q", s)
	}
	if s := m.Feed("```\n", true); s != "╰─\n" {
		t.Errorf("fence close = %q", s)
	}
	if s := m.Feed("plain\n", true); s != "plain\n" {
		t.Errorf("after the fence = %q", s)
	}
}

func TestMdHeadingAndBullet(t *testing.T) {
	var m md
	if s := m.Feed("# Title\n", true); s != boldS+"Title"+reset+"\n" {
		t.Errorf("heading = %q", s)
	}
	if s := m.Feed("#nospace\n", true); s != "#nospace\n" {
		t.Errorf("not-a-heading = %q", s)
	}
	if s := m.Feed("- item\n", true); s != "• item\n" {
		t.Errorf("dash bullet = %q", s)
	}
	if s := m.Feed("* other\n", true); s != "• other\n" {
		t.Errorf("star bullet = %q", s)
	}
}

func TestMdPartialHeld(t *testing.T) {
	var m md
	if s := m.Feed("part", true); s != "" {
		t.Errorf("held tail = %q, want nothing", s)
	}
	if s := m.Flush(); s != "part" {
		t.Errorf("flush = %q", s)
	}
	if s := m.Flush(); s != "" {
		t.Errorf("second flush = %q, want nothing", s)
	}
	var n md
	if s := n.Feed("a\nb", true); s != "a\n" {
		t.Errorf("complete line = %q", s)
	}
	if s := n.Flush(); s != "b" {
		t.Errorf("tail = %q", s)
	}
	// without a tty the text is untouched and nothing is held
	var raw md
	if s := raw.Feed("raw\n", false); s != "raw\n" {
		t.Errorf("non-tty = %q", s)
	}
	if s := raw.Flush(); s != "" {
		t.Errorf("non-tty flush = %q, want nothing", s)
	}
}

// a tool line: the spinner of a call becomes its result line, the head
// of the output is folded under it, and a failure shows as a cross.

func TestToolLineSpinnerToFinal(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b, tty: true}
	u.handle("agent.tool_call", map[string]any{
		"id":   "7",
		"name": "bash",
		"args": map[string]any{"command": "make test"},
	})
	got := b.String()
	if !strings.Contains(got, "bash make test") {
		t.Fatalf("spinner line missing: %q", got)
	}
	u.handle("agent.tool_result", map[string]any{
		"id":      "7",
		"ok":      true,
		"ms":      float64(42),
		"name":    "bash",
		"summary": "made test pass",
		"head":    []any{"exit: 0", "l1", "l2"},
		"lines":   float64(6),
	})
	got = b.String()
	// the spinner row is rewritten in place and becomes the result line
	if !strings.Contains(got, clear+greenS+"✓"+reset+" bash made test pass  42ms\n") {
		t.Fatalf("final line: %q", got)
	}
	for _, want := range []string{
		dim + "  exit: 0" + reset + "\n",
		dim + "  l1" + reset + "\n",
		dim + "  l2" + reset + "\n",
		dim + "  … 3 more lines" + reset + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if u.spin != nil {
		t.Errorf("spinner still open: %#v", u.spin)
	}
	if len(u.calls) != 0 {
		t.Errorf("calls not cleared: %#v", u.calls)
	}
}

func TestToolLineFailure(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b, tty: true}
	u.handle("agent.tool_result", map[string]any{
		"id": "7", "ok": false, "ms": float64(5),
		"name": "bash", "summary": "exit status 1",
	})
	got := b.String()
	if !strings.Contains(got, redS+"✗"+reset+" bash exit status 1  5ms\n") {
		t.Fatalf("failure line: %q", got)
	}
	if strings.Contains(got, dim) {
		t.Errorf("no head was sent: %q", got)
	}
}

func TestToolLineSlotPrefix(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b, tty: true}
	u.handle("agent.tool_call", map[string]any{
		"id": "7", "name": "cell_exec",
		"args": map[string]any{"slot": "s2", "command": "ok"},
	})
	got := b.String()
	if !strings.Contains(got, "s2 › cell_exec ok") {
		t.Fatalf("slot spinner line: %q", got)
	}
	u.handle("agent.tool_result", map[string]any{
		"id": "7", "ok": true, "ms": float64(3),
		"name": "cell_exec", "summary": "ok",
	})
	got = b.String()
	if !strings.Contains(got, greenS+"✓"+reset+" s2 › cell_exec ok  3ms") {
		t.Fatalf("slot result line: %q", got)
	}
}

func TestToolLineSubPrefix(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b, tty: true}
	u.handle("agent.tool_call", map[string]any{
		"id": "7", "name": "cell_exec", "sub": "s3",
		"args": map[string]any{"command": "ok"},
	})
	got := b.String()
	if !strings.Contains(got, "s3 › cell_exec ok") {
		t.Fatalf("sub spinner line: %q", got)
	}
	u.handle("agent.tool_result", map[string]any{
		"id": "7", "ok": true, "ms": float64(3),
		"name": "cell_exec", "summary": "ok", "sub": "s3",
	})
	got = b.String()
	if !strings.Contains(got, greenS+"✓"+reset+" s3 › cell_exec ok  3ms") {
		t.Fatalf("sub result line: %q", got)
	}
}

// without a tty only the call and the result lines are printed: no
// spinner, no head.

func TestToolLineNonTTY(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b}
	u.handle("agent.tool_call", map[string]any{
		"name": "bash", "args": map[string]any{"command": "ls"},
	})
	u.handle("agent.tool_result", map[string]any{
		"id": "", "ok": true, "ms": float64(9),
		"name": "bash", "summary": "ls",
		"head": []any{"1", "2", "3"}, "lines": float64(5),
	})
	if got, want := b.String(), "> bash ls\n✓ bash ls  9ms\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// an approval on tty is a box: class, summary, diff, keys; answering
// drops the stored diff.

func TestApprovalBoxTTY(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b, tty: true}
	u.handle("agent.approval", map[string]any{
		"id": "1", "class": "run", "tool": "bash",
		"summary": "make test",
		"diff":    "--- a/x.txt\n+++ b/x.txt\n@@ -1 +1 @@\n-old\n+new\n",
	})
	got := b.String()
	for _, want := range []string{
		dim + "╭─" + reset + " approve run\n",
		dim + "│" + reset + " make test\n",
		dim + "│" + reset + " " + dim + "--- a/x.txt" + reset + "\n",
		dim + "│" + reset + " " + greenS + "+new" + reset + "\n",
		dim + "╰─" + reset + " [y]es [n]o [a]lways\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if id, dec, ok := u.answer("y"); !ok || id != "1" || dec != "approve" {
		t.Errorf("answer = %q %q %v", id, dec, ok)
	}
	if len(u.adiff) != 0 {
		t.Errorf("diff kept after the answer: %v", u.adiff)
	}
}

// assistant text: a frame, bold title and bullet with a tty, the same
// text raw without one.

func TestMarkdownDelta(t *testing.T) {
	var b strings.Builder
	u := &ui{out: &b, tty: true}
	u.handle("agent.delta", map[string]any{
		"text": "```go\nx := 1\n```\n# Title\n- item\n",
	})
	u.handle("agent.turn_end", map[string]any{"reason": "done"})
	got := b.String()
	for _, want := range []string{
		"╭─ go",
		"│ x := 1",
		"╰─",
		boldS + "Title" + reset,
		"• item",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "# Title") {
		t.Errorf("heading marks kept: %q", got)
	}

	var raw strings.Builder
	u2 := &ui{out: &raw}
	u2.handle("agent.delta", map[string]any{"text": "# Title\n- item\n"})
	if got, want := raw.String(), "# Title\n- item\n"; got != want {
		t.Errorf("non-tty = %q, want %q", got, want)
	}
}
