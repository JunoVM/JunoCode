// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package lineedit

import (
	"bytes"
	"strings"
	"testing"
)

// newEd returns an editor drawing into a buffer at a fixed width.
func newEd(h *History, c func(string, int) []string) (*Editor, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	ed := New(Config{
		Out:      buf,
		Width:    40,
		Prompt:   func() string { return "> " },
		History:  h,
		Complete: c,
	})
	return ed, buf
}

func kinds(evs []Event) []EventKind {
	out := make([]EventKind, len(evs))
	for i, ev := range evs {
		out[i] = ev.Kind
	}
	return out
}

func TestTypingAndCursorEditing(t *testing.T) {
	ed, _ := newEd(nil, nil)
	ed.Feed([]byte("hello"))
	if got := ed.Line(); got != "hello" {
		t.Fatalf("Line() = %q, want hello", got)
	}
	// left twice, insert
	ed.Feed([]byte{0x1b, '[', 'D'})
	ed.Feed([]byte{0x1b, '[', 'D'})
	ed.Feed([]byte("X"))
	if got := ed.Line(); got != "helXlo" {
		t.Fatalf("after left-left insert: %q", got)
	}
	// home + delete-forward
	ed.Feed([]byte{0x01})
	ed.Feed([]byte{0x1b, '[', '3', '~'})
	if got := ed.Line(); got != "elXlo" {
		t.Fatalf("after home delete: %q", got)
	}
	// end + backspace
	ed.Feed([]byte{0x05})
	ed.Feed([]byte{0x7f})
	if got := ed.Line(); got != "elXl" {
		t.Fatalf("after end backspace: %q", got)
	}
	// Ctrl-U clears everything
	ed.Feed([]byte{0x15})
	if got := ed.Line(); got != "" {
		t.Fatalf("after Ctrl-U: %q", got)
	}
	// Ctrl-A, Ctrl-K: kill to end
	ed.Feed([]byte("abc"))
	ed.Feed([]byte{0x01})
	ed.Feed([]byte{0x0b})
	if got := ed.Line(); got != "" {
		t.Fatalf("after home Ctrl-K: %q", got)
	}
}

func TestWordEditing(t *testing.T) {
	ed, _ := newEd(nil, nil)
	ed.Feed([]byte("src/main.go"))
	ed.Feed([]byte{0x1b, 'b'}) // Alt-b: back over "go"
	if got := ed.Line(); got != "src/main.go" {
		t.Fatalf("Alt-b must not change the line: %q", got)
	}
	// move to end, then Alt-b once lands on '.', twice on '/'
	ed.Feed([]byte{0x05})
	ed.Feed([]byte{0x1b, 'b'})
	ed.Feed([]byte{0x7f}) // delete the '.'
	if got := ed.Line(); got != "src/maingo" {
		t.Fatalf("after word-back delete: %q", got)
	}
	// Ctrl-Right (ESC [1;5C) jumps a word forward
	ed, _ = newEd(nil, nil)
	ed.Feed([]byte("one two three"))
	ed.Feed([]byte{0x01}) // home
	ed.Feed([]byte{0x1b, '[', '1', ';', '5', 'C'})
	ed.Feed([]byte{0x1b, '[', '1', ';', '5', 'C'})
	ed.Feed([]byte("X"))
	if got := ed.Line(); got != "one twoX three" {
		t.Fatalf("after two Ctrl-Right insert: %q", got)
	}
	// Alt-f moves forward one word
	ed, _ = newEd(nil, nil)
	ed.Feed([]byte("one two"))
	ed.Feed([]byte{0x01}) // home
	ed.Feed([]byte{0x1b, 'f'})
	ed.Feed([]byte("X"))
	if got := ed.Line(); got != "oneX two" {
		t.Fatalf("after Alt-f insert: %q", got)
	}
	// Ctrl-W kills the word before the cursor
	ed, _ = newEd(nil, nil)
	ed.Feed([]byte("ab cd"))
	ed.Feed([]byte{0x17})
	if got := ed.Line(); got != "ab " {
		t.Fatalf("after Ctrl-W: %q", got)
	}
}

func TestUTF8Input(t *testing.T) {
	ed, _ := newEd(nil, nil)
	ed.Feed([]byte("héllo"))
	if got := ed.Line(); got != "héllo" {
		t.Fatalf("Line() = %q, want héllo", got)
	}
	ed.Feed([]byte{0x7f})
	if got := ed.Line(); got != "héll" {
		t.Fatalf("after backspace: %q", got)
	}
}

func TestMultiLineSubmit(t *testing.T) {
	ed, buf := newEd(nil, nil)
	ed.Feed([]byte("for i"))
	ed.Feed([]byte{0x1b, 0x0d}) // Alt-Enter inserts a newline
	if got := ed.Line(); got != "for i\n" {
		t.Fatalf("after Alt-Enter: %q", got)
	}
	ed.Feed([]byte("done"))
	evs := ed.Feed([]byte{0x0d})
	if len(evs) != 1 || evs[0].Kind != EventSubmit {
		t.Fatalf("events = %v, want one submit", kinds(evs))
	}
	if evs[0].Line != "for i\ndone" {
		t.Fatalf("submitted %q", evs[0].Line)
	}
	if got := ed.Line(); got != "" {
		t.Fatalf("line after submit = %q", got)
	}
	// submit erased the drawing
	if strings.Contains(buf.String(), "> for i") {
		t.Fatalf("drawing not cleared on submit: %q", buf.String())
	}
}

// A bracketed paste becomes one multi-line line: its newlines do not
// submit, and Enter submits the whole paste as a single event.
func TestBracketedPasteJoinsLines(t *testing.T) {
	ed, _ := newEd(nil, nil)
	// the paste arrives split across reads, with CR line endings as a
	// terminal sends them
	if evs := ed.Feed([]byte("\x1b[200~echo one\r")); len(evs) != 0 {
		t.Fatalf("events during paste: %v", kinds(evs))
	}
	if evs := ed.Feed([]byte("\necho two\x1b[201~")); len(evs) != 0 {
		t.Fatalf("events at paste end: %v", kinds(evs))
	}
	if got := ed.Line(); got != "echo one\necho two" {
		t.Fatalf("pasted line = %q", got)
	}
	evs := ed.Feed([]byte{0x0d})
	if len(evs) != 1 || evs[0].Kind != EventSubmit || evs[0].Line != "echo one\necho two" {
		t.Fatalf("events = %v line %q; want one submit of the whole paste",
			kinds(evs), lineOf(evs))
	}
}

// The paste start marker is recognised across chunks and through the
// escape-sequence buffer; a stray end marker outside a paste is ignored.
func TestBracketedPasteSplitAndStray(t *testing.T) {
	ed, _ := newEd(nil, nil)
	if evs := ed.Feed([]byte("\x1b[200")); len(evs) != 0 {
		t.Fatalf("events on a partial start marker: %v", kinds(evs))
	}
	if evs := ed.Feed([]byte("~a\nb\x1b[201~!")); len(evs) != 0 {
		t.Fatalf("events around the paste: %v", kinds(evs))
	}
	if got := ed.Line(); got != "a\nb!" {
		t.Fatalf("line = %q, want %q", got, "a\nb!")
	}
	if evs := ed.Feed([]byte("\x1b[201~")); len(evs) != 0 {
		t.Fatalf("stray end marker produced %v", kinds(evs))
	}
	// keys after the paste behave normally
	evs := ed.Feed([]byte{0x0d})
	if len(evs) != 1 || evs[0].Line != "a\nb!" {
		t.Fatalf("events = %v line %q", kinds(evs), lineOf(evs))
	}
}

// lineOf is the submitted line of the events, if any.
func lineOf(evs []Event) string {
	for _, ev := range evs {
		if ev.Kind == EventSubmit {
			return ev.Line
		}
	}
	return ""
}

func TestCtrlCInterrupt(t *testing.T) {
	ed, buf := newEd(nil, nil)
	ed.Redraw()
	ed.Feed([]byte("abc"))
	evs := ed.Feed([]byte{0x03})
	if len(evs) != 1 || evs[0].Kind != EventInterrupt {
		t.Fatalf("events = %v, want one interrupt", kinds(evs))
	}
	if got := ed.Line(); got != "" {
		t.Fatalf("line after Ctrl-C = %q", got)
	}
	if !strings.Contains(buf.String(), "^C") {
		t.Fatalf("^C not drawn: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "> ") {
		t.Fatalf("fresh prompt not drawn after ^C: %q", buf.String())
	}
	// while suspended Ctrl-C only clears the buffer
	ed.Feed([]byte("xyz"))
	ed.Suspend()
	before := buf.Len()
	evs = ed.Feed([]byte{0x03})
	if len(evs) != 1 || evs[0].Kind != EventInterrupt {
		t.Fatalf("suspended events = %v", kinds(evs))
	}
	if buf.Len() != before {
		t.Fatalf("suspended Ctrl-C must draw nothing (grew %d bytes)", buf.Len()-before)
	}
	if got := ed.Line(); got != "" {
		t.Fatalf("suspended line = %q", got)
	}
}

func TestCtrlDQuitOrDelete(t *testing.T) {
	ed, _ := newEd(nil, nil)
	ed.Feed([]byte("ab"))
	ed.Feed([]byte{0x01}) // home
	evs := ed.Feed([]byte{0x04})
	if len(evs) != 0 {
		t.Fatalf("Ctrl-D on non-empty line must not quit: %v", kinds(evs))
	}
	if got := ed.Line(); got != "b" {
		t.Fatalf("Ctrl-D must delete forward: %q", got)
	}
	evs = ed.Feed([]byte{0x04}) // deletes the last rune
	if len(evs) != 0 || ed.Line() != "" {
		t.Fatalf("events=%v line=%q, want nothing and empty", kinds(evs), ed.Line())
	}
	evs = ed.Feed([]byte{0x04}) // now empty
	if len(evs) != 1 || evs[0].Kind != EventQuit {
		t.Fatalf("events = %v, want quit", kinds(evs))
	}
}

func TestSlashEvent(t *testing.T) {
	ed, _ := newEd(nil, nil)
	evs := ed.Feed([]byte("/"))
	if len(evs) != 1 || evs[0].Kind != EventSlash {
		t.Fatalf("events = %v, want slash", kinds(evs))
	}
	if got := ed.Line(); got != "" {
		t.Fatalf("slash must not be inserted: %q", got)
	}
	// '/' inside a line is an ordinary rune
	ed.Feed([]byte("a"))
	evs = ed.Feed([]byte("/"))
	if len(evs) != 0 || ed.Line() != "a/" {
		t.Fatalf("events=%v line=%q", kinds(evs), ed.Line())
	}
}

func TestExpandAndEscEvents(t *testing.T) {
	ed, _ := newEd(nil, nil)
	evs := ed.Feed([]byte{0x0f})
	if len(evs) != 1 || evs[0].Kind != EventExpand {
		t.Fatalf("events = %v, want expand", kinds(evs))
	}
	evs = ed.Feed([]byte{0x1b})
	if len(evs) != 1 || evs[0].Kind != EventEsc {
		t.Fatalf("events = %v, want esc", kinds(evs))
	}
	// a split sequence is held, not mistaken for Esc
	ed.Feed([]byte{0x1b, '['})
	evs = ed.Feed([]byte{'C'})
	if len(evs) != 0 {
		t.Fatalf("arrow split across feeds produced %v", kinds(evs))
	}
	if ed.Line() != "" {
		t.Fatalf("right arrow on empty line changed line: %q", ed.Line())
	}
}

func TestHistoryBrowse(t *testing.T) {
	h := &History{}
	h.e = []string{"make test", "go build", "git status"}
	ed, _ := newEd(h, nil)
	ed.Feed([]byte("draft"))
	ed.Feed([]byte{0x10}) // Ctrl-P: newest
	if ed.Line() != "git status" {
		t.Fatalf("first up = %q", ed.Line())
	}
	ed.Feed([]byte{0x10})
	if ed.Line() != "go build" {
		t.Fatalf("second up = %q", ed.Line())
	}
	ed.Feed([]byte{0x11}) // Ctrl-N
	if ed.Line() != "git status" {
		t.Fatalf("down = %q", ed.Line())
	}
	ed.Feed([]byte{0x11})
	if ed.Line() != "draft" {
		t.Fatalf("down past newest restores draft: %q", ed.Line())
	}
	// with no history, Up does nothing
	empty, _ := newEd(&History{}, nil)
	empty.Feed([]byte("x"))
	empty.Feed([]byte{0x10})
	if empty.Line() != "x" {
		t.Fatalf("up with empty history changed line: %q", empty.Line())
	}
}

func TestHistoryBrowseThenEdit(t *testing.T) {
	h := &History{}
	h.e = []string{"one", "two"}
	ed, _ := newEd(h, nil)
	ed.Feed([]byte{0x10})
	if ed.Line() != "two" {
		t.Fatalf("up = %q", ed.Line())
	}
	// editing leaves the browser; the next Up starts over at the newest
	ed.Feed([]byte{0x7f})
	ed.Feed([]byte{0x10})
	if ed.Line() != "two" {
		t.Fatalf("after edit, up = %q", ed.Line())
	}
}

func TestCtrlRSearch(t *testing.T) {
	h := &History{}
	h.e = []string{"make test", "go build"}
	ed, buf := newEd(h, nil)
	ed.Redraw()
	ed.Feed([]byte("draft"))
	evs := ed.Feed([]byte{0x12})
	if len(evs) != 0 {
		t.Fatalf("entering search returned %v", kinds(evs))
	}
	if !strings.Contains(buf.String(), "(search `") {
		t.Fatalf("search prompt missing: %q", buf.String())
	}
	// empty query matches everything: newest first
	if ed.Line() != "go build" {
		t.Fatalf("initial match = %q", ed.Line())
	}
	ed.Feed([]byte{0x12}) // older match
	if ed.Line() != "make test" {
		t.Fatalf("older match = %q", ed.Line())
	}
	// narrow the query
	ed.Feed([]byte{0x1b, '[', 'B'}) // down: newer match
	if ed.Line() != "go build" {
		t.Fatalf("newer match = %q", ed.Line())
	}
	ed.Feed([]byte("uild"))
	if ed.Line() != "go build" {
		t.Fatalf("narrowed match = %q", ed.Line())
	}
	// Enter submits the match
	evs = ed.Feed([]byte{0x0d})
	if len(evs) != 1 || evs[0].Kind != EventSubmit || evs[0].Line != "go build" {
		t.Fatalf("events = %v (%+v)", kinds(evs), evs)
	}
	// no match: Enter returns to editing with the original line
	ed.Feed([]byte("keep"))
	ed.Feed([]byte{0x12})
	ed.Feed([]byte("zzzz"))
	if ed.Line() != "keep" {
		t.Fatalf("no-match line = %q", ed.Line())
	}
	evs = ed.Feed([]byte{0x0d})
	if len(evs) != 0 {
		t.Fatalf("no-match enter returned %v", kinds(evs))
	}
	if ed.Line() != "keep" {
		t.Fatalf("line after no-match enter = %q", ed.Line())
	}
	// Esc cancels the search without an Esc event
	ed.Feed([]byte{0x12})
	ed.Feed([]byte("go"))
	evs = ed.Feed([]byte{0x1b})
	if len(evs) != 0 {
		t.Fatalf("search Esc returned %v, want none", kinds(evs))
	}
	if ed.Line() != "keep" {
		t.Fatalf("search Esc restored %q", ed.Line())
	}
	// after search, Esc is a real Esc event again
	evs = ed.Feed([]byte{0x1b})
	if len(evs) != 1 || evs[0].Kind != EventEsc {
		t.Fatalf("events = %v, want esc", kinds(evs))
	}
}

func TestCompletionSingle(t *testing.T) {
	c := func(line string, pos int) []string {
		return []string{"make"}
	}
	ed, _ := newEd(nil, c)
	ed.Feed([]byte("ma"))
	evs := ed.Feed([]byte{0x09})
	if len(evs) != 0 {
		t.Fatalf("tab returned %v", kinds(evs))
	}
	if ed.Line() != "make " {
		t.Fatalf("single candidate = %q, want %q", ed.Line(), "make ")
	}
}

func TestCompletionCommonPrefixAndList(t *testing.T) {
	c := func(line string, pos int) []string {
		if strings.HasPrefix(line[:pos], "mak") {
			return []string{"make"}
		}
		return []string{"make", "manual"}
	}
	ed, buf := newEd(nil, c)
	ed.Redraw()
	ed.Feed([]byte("m"))
	evs := ed.Feed([]byte{0x09})
	if len(evs) != 0 {
		t.Fatalf("tab returned %v", kinds(evs))
	}
	if ed.Line() != "ma" {
		t.Fatalf("common prefix = %q", ed.Line())
	}
	if strings.Contains(buf.String(), "manual") {
		t.Fatalf("progress must not draw the list: %q", buf.String())
	}
	// second tab: no progress, list appears
	ed.Feed([]byte{0x09})
	out := buf.String()
	if !strings.Contains(out, "make") || !strings.Contains(out, "manual") {
		t.Fatalf("list missing: %q", out)
	}
	// typing clears the list; the next tab completes the single candidate
	ed.Feed([]byte("k"))
	ed.Feed([]byte{0x09})
	if ed.Line() != "make " {
		t.Fatalf("after k tab: %q", ed.Line())
	}
}

func TestCompletionListCapped(t *testing.T) {
	c := func(line string, pos int) []string {
		out := make([]string, 15)
		for i := range out {
			out[i] = "item"
		}
		out[0] = "item0"
		out[1] = "item1"
		// all share no prefix beyond the token, so the list is drawn
		return out
	}
	ed, buf := newEd(nil, c)
	ed.Redraw()
	ed.Feed([]byte("x"))
	ed.Feed([]byte{0x09})
	out := buf.String()
	if !strings.Contains(out, "… 5 more") {
		t.Fatalf("capped list missing: %q", out)
	}
	if n := strings.Count(out, "item"); n > 11 {
		t.Fatalf("list drew %d entries, want <= 11", n)
	}
}

func TestCompletionNoneRingsBell(t *testing.T) {
	c := func(line string, pos int) []string { return nil }
	ed, buf := newEd(nil, c)
	ed.Feed([]byte("zz"))
	ed.Feed([]byte{0x09})
	if !strings.Contains(buf.String(), "\a") {
		t.Fatalf("no bell drawn")
	}
	if ed.Line() != "zz" {
		t.Fatalf("line = %q", ed.Line())
	}
	// no callback at all: also a bell, no panic
	ed2, buf2 := newEd(nil, nil)
	ed2.Feed([]byte{0x09})
	if !strings.Contains(buf2.String(), "\a") {
		t.Fatalf("no bell without callback")
	}
}

func TestSuspendRedraw(t *testing.T) {
	ed, buf := newEd(nil, nil)
	ed.Redraw()
	ed.Feed([]byte("hi"))
	if !strings.Contains(buf.String(), "> hi") {
		t.Fatalf("prompt+line not drawn: %q", buf.String())
	}
	ed.Suspend()
	if !strings.Contains(buf.String(), "\x1b[2K") {
		t.Fatalf("suspend must erase: %q", buf.String())
	}
	// a no-op when already suspended
	before := buf.Len()
	ed.Suspend()
	if buf.Len() != before {
		t.Fatalf("second suspend drew %d bytes", buf.Len()-before)
	}
	// Feed while suspended updates the buffer without drawing
	ed.Feed([]byte("x"))
	if buf.Len() != before {
		t.Fatalf("feed while suspended drew %d bytes", buf.Len()-before)
	}
	if ed.Line() != "hix" {
		t.Fatalf("line while suspended = %q", ed.Line())
	}
	// Redraw brings the prompt (and the new line) back
	ed.Redraw()
	if !strings.Contains(buf.String(), "> hix") {
		t.Fatalf("redraw missing line: %q", buf.String())
	}
	// SetLine while drawn refreshes the display
	ed.SetLine("proposed")
	if !strings.Contains(buf.String(), "> proposed") {
		t.Fatalf("SetLine not drawn: %q", buf.String())
	}
}

func TestWrapSmallWidth(t *testing.T) {
	buf := &bytes.Buffer{}
	ed := New(Config{Out: buf, Width: 5, Prompt: func() string { return "> " }})
	ed.Redraw()
	ed.Feed([]byte("abcdefgh"))
	ed.Suspend() // must not panic and must erase both rows
	if !strings.Contains(buf.String(), "\x1b[A") {
		t.Fatalf("wrapped erase must move up: %q", buf.String())
	}
	ed.Redraw()
	if !strings.Contains(buf.String(), "> abcdefgh") {
		t.Fatalf("redraw after wrap: %q", buf.String())
	}
}

func TestSubmitEmptyLine(t *testing.T) {
	ed, _ := newEd(nil, nil)
	evs := ed.Feed([]byte{0x0d})
	if len(evs) != 1 || evs[0].Kind != EventSubmit || evs[0].Line != "" {
		t.Fatalf("events = %+v", evs)
	}
}

func TestClearScreen(t *testing.T) {
	ed, buf := newEd(nil, nil)
	ed.Redraw()
	ed.Feed([]byte("abc"))
	ed.Feed([]byte{0x0c})
	if !strings.Contains(buf.String(), "\x1b[2J") {
		t.Fatalf("clear screen missing")
	}
	if !strings.Contains(buf.String(), "> abc") {
		t.Fatalf("line not redrawn after clear")
	}
}
