// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func items() []paletteItem {
	return []paletteItem{
		{Name: "/sessions", Desc: "list and resume sessions"},
		{Name: "/diff", Desc: "workspace changes this session"},
		{Name: "/undo", Desc: "restore the session snapshot"},
		{Name: "/model", Desc: "switch the model"},
	}
}

func keys(its []paletteItem) []string {
	out := make([]string, len(its))
	for i, it := range its {
		out[i] = it.Name
	}
	return out
}

func TestFilterItems(t *testing.T) {
	all := items()
	if got := keys(filter(all, "")); strings.Join(got, ",") != "/sessions,/diff,/undo,/model" {
		t.Fatalf("empty filter: %v", got)
	}
	if got := keys(filter(all, "/sess")); len(got) != 1 || got[0] != "/sessions" {
		t.Fatalf("key match: %v", got)
	}
	// the match is on the name, case insensitively, ranked prefix first
	if got := keys(filter(all, "SESS")); len(got) != 1 || got[0] != "/sessions" {
		t.Fatalf("case: %v", got)
	}
	if got := keys(filter(all, "dif")); len(got) != 1 || got[0] != "/diff" {
		t.Fatalf("name match: %v", got)
	}
	if got := keys(filter(all, "mdl")); len(got) != 1 || got[0] != "/model" {
		t.Fatalf("subsequence: %v", got)
	}
	// several matches keep their order
	if got := keys(filter(all, "/")); len(got) != 4 {
		t.Fatalf("all keys: %v", got)
	}
	if got := filter(all, "zzz"); len(got) != 0 {
		t.Fatalf("no match: %v", got)
	}
}

func TestPaletteFeed(t *testing.T) {
	var b bytes.Buffer
	p := newPalette(&b, items())
	if p.open {
		t.Fatal("new palette must be closed")
	}
	p.draw()
	if !p.open || !strings.Contains(b.String(), "/") {
		t.Fatalf("draw: %q", b.String())
	}
	// typing narrows the list
	if ev := p.feed([]byte("se")); ev != palNone {
		t.Fatalf("typing event = %v", ev)
	}
	if p.q != "se" {
		t.Fatalf("filter = %q", p.q)
	}
	if len(p.shown) != 1 || p.shown[0].Name != "/sessions" {
		t.Fatalf("shown = %+v", p.shown)
	}
	// backspace widens it again
	p.feed([]byte{0x7f, 0x7f})
	if p.q != "" {
		t.Fatalf("filter = %q", p.q)
	}
	// up wraps to the last item, down wraps back
	p.feed([]byte{0x1b, '[', 'A'})
	if p.sel != 3 {
		t.Fatalf("up at top = %d", p.sel)
	}
	p.feed([]byte{0x1b, '[', 'B', 0x1b, '[', 'B'})
	if p.sel != 1 {
		t.Fatalf("down twice = %d", p.sel)
	}
	// Enter runs the selected item
	if ev := p.feed([]byte{0x0d}); ev != palEnter {
		t.Fatalf("enter event = %v", ev)
	}
	if it, ok := p.chosen(); !ok || it.Name != "/diff" {
		t.Fatalf("chosen = %+v", it)
	}
	// Esc closes with a cancel event, keeping the filter for the line
	p.q = "ab"
	if ev := p.feed([]byte{0x1b}); ev != palCancel {
		t.Fatalf("esc event = %v", ev)
	}
	// Enter with no match does nothing
	p.q = "zzz"
	p.refilter()
	p.sel = 0
	if ev := p.feed([]byte{0x0d}); ev != palNone {
		t.Fatalf("empty enter = %v", ev)
	}
}

func TestPaletteEraseAndReplace(t *testing.T) {
	var b bytes.Buffer
	p := newPalette(&b, items())
	p.draw()
	rows := p.rows
	if rows < 4 {
		t.Fatalf("rows = %d", rows)
	}
	before := b.Len()
	p.erase()
	if b.Len() <= before || !strings.Contains(b.String()[before:], "\x1b[2K") {
		t.Fatalf("erase drew nothing")
	}
	if p.rows != 0 {
		t.Fatalf("rows after erase = %d", p.rows)
	}
	// a second erase is a no-op
	before = b.Len()
	p.erase()
	if b.Len() != before {
		t.Fatalf("second erase wrote %d bytes", b.Len()-before)
	}
	// replace swaps the items (a sub-list) and reopens
	p.close()
	if p.open {
		t.Fatal("close must close")
	}
	p.replace([]paletteItem{{Name: "/x", Desc: "only item"}})
	if !p.open || p.q != "" || p.sel != 0 {
		t.Fatalf("replace state open=%v filter=%q sel=%d", p.open, p.q, p.sel)
	}
	if !strings.Contains(b.String(), "/x  only item") {
		t.Fatalf("replaced list missing: %q", b.String())
	}
}

func TestPaletteSelectedMarked(t *testing.T) {
	var b bytes.Buffer
	p := newPalette(&b, items())
	p.draw()
	s := b.String()
	if !strings.Contains(s, "\x1b[7m/sessions") {
		t.Fatalf("selected not inverse: %q", s)
	}
	if !strings.Contains(s, "  /diff") {
		t.Fatalf("unselected row: %q", s)
	}
}

func TestMinidiff(t *testing.T) {
	if got := minidiff("x", []byte("same\n"), []byte("same\n")); got != "" {
		t.Fatalf("identical: %q", got)
	}
	got := minidiff("x", []byte("one\ntwo\nthree\n"), []byte("one\nTWO\nthree\n"))
	if !strings.Contains(got, "--- a/x") || !strings.Contains(got, "+++ b/x") {
		t.Fatalf("headers: %q", got)
	}
	if !strings.Contains(got, "-two") || !strings.Contains(got, "+TWO") {
		t.Fatalf("change: %q", got)
	}
	// common lines stay out of the hunk
	if strings.Contains(got, "-three") || strings.Contains(got, "+three") {
		t.Fatalf("context leaked: %q", got)
	}
}

func TestSnapshotDiffRestore(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ws := t.TempDir()
	write := func(name, content string) {
		p := filepath.Join(ws, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\n")
	write("b.txt", "keep\n")
	write(filepath.Join(".git", "config"), "original\n")
	if err := takeSnapshot("sid", ws); err != nil {
		t.Fatal(err)
	}
	// change a, add c, delete b; .git is outside the snapshot
	write("a.txt", "two\n")
	write("c.txt", "new\n")
	if err := os.Remove(filepath.Join(ws, "b.txt")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(".git", "config"), "changed\n")

	diff := workspaceDiff("sid", ws)
	for _, want := range []string{"M a.txt", "A c.txt", "D b.txt", "+two"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("diff %q misses %q", diff, want)
		}
	}
	if strings.Contains(diff, "config") {
		t.Fatalf(".git must stay out of the diff: %q", diff)
	}

	if err := restoreSnapshot("sid", ws); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "a.txt")); string(got) != "one\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(ws, "b.txt")); err != nil || string(got) != "keep\n" {
		t.Fatalf("b.txt = %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "c.txt")); !os.IsNotExist(err) {
		t.Fatal("c.txt must be gone")
	}
	if got, _ := os.ReadFile(filepath.Join(ws, ".git", "config")); string(got) != "changed\n" {
		t.Fatalf(".git was touched: %q", got)
	}
	// after restoring there is nothing left to show
	if got := workspaceDiff("sid", ws); !strings.Contains(got, "no changes") {
		t.Fatalf("diff after restore: %q", got)
	}
}

func TestSnapshotNoSnapshotNoGit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// a fresh directory with no snapshot: without git the answer says so
	ws := t.TempDir()
	got := workspaceDiff("missing", ws)
	if !strings.Contains(got, "no session snapshot") && !strings.Contains(got, "no changes") {
		t.Fatalf("diff: %q", got)
	}
	if err := restoreSnapshot("missing", ws); err == nil {
		t.Fatal("restore without a snapshot must fail")
	}
}

func TestUndoRefusedWhenBusy(t *testing.T) {
	if undoRefusal(true) == "" {
		t.Fatal("busy must refuse")
	}
	if undoRefusal(false) != "" {
		t.Fatal("idle must allow")
	}
	var b bytes.Buffer
	undoBox(&b)
	if !strings.Contains(b.String(), "[y/N]") {
		t.Fatalf("box %q", b.String())
	}
}
