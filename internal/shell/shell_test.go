// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package shell

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
)

func osc(s string) string { return "\x1b]" + s + "\a" }

func at(t *Tracker) {
	t.Feed([]byte(osc("133;D;0") + osc("133;A") + "$ " + osc("133;B")))
}

func TestMarksAndCwd(t *testing.T) {
	tr := NewTracker(100)
	stream := osc("133;D;3") + osc("7;file://h/a%20b/c") + "\x1b]133;A\x1b\\" + "p$ " + osc("133;B")
	// feed byte by byte: sequences split across reads
	var marks []Mark
	for i := 0; i < len(stream); i++ {
		marks = append(marks, tr.Feed([]byte{stream[i]})...)
	}
	st := tr.State()
	if st.Prompt != PromptInput || st.Exit != 3 || st.Cwd != "/a b/c" {
		t.Fatalf("state %+v", st)
	}
	if len(marks) != 3 || marks[0].Kind != 'D' || marks[0].Exit != 3 {
		t.Fatalf("marks %+v", marks)
	}
	tr.Feed([]byte(osc("133;C")))
	if tr.State().Prompt != PromptRunning {
		t.Fatal("want running")
	}
}

func TestScrollbackAndAlt(t *testing.T) {
	tr := NewTracker(5)
	tr.Feed([]byte("one\r\ntwo\r\n\x1b[1;31mred\x1b[0m\r\nabcX\b\bYZ\r\n"))
	got := strings.Join(tr.Tail(10), "|")
	if got != "one|two|red|abYZ" {
		t.Fatalf("got %q", got)
	}
	tr.Feed([]byte("\x1b[?1049hSECRET\r\nmore\x1b[?1049l"))
	if tr.State().Alt {
		t.Fatal("alt stuck")
	}
	tr.Feed([]byte("after\r\n"))
	all := strings.Join(tr.Tail(10), "|")
	if strings.Contains(all, "SECRET") || strings.Contains(all, "more") || !strings.Contains(all, "after") {
		t.Fatalf("scrollback %q", all)
	}
	for _, seq := range []string{"\x1b[?47h", "\x1b[?1047h", "\x1b[?25;1049h"} {
		tr.Feed([]byte(seq))
		if !tr.State().Alt || tr.RawTail() != nil {
			t.Fatalf("%q did not enter alt", seq)
		}
		tr.Feed([]byte("HIDDEN\r\n"))
		tr.Feed([]byte("\x1b[?1049l\x1b[?47l\x1b[?1047l"))
	}
	if strings.Contains(strings.Join(tr.Tail(50), ""), "HIDDEN") {
		t.Fatal("alt text leaked")
	}
	// bounded
	for i := 0; i < 50; i++ {
		tr.Feed([]byte("x\r\n"))
	}
	if len(tr.Tail(0)) > 5 {
		t.Fatal("ring not bounded")
	}
	// an alt program that died: the next prompt resets
	tr.Feed([]byte("\x1b[?1049h" + osc("133;A")))
	if tr.State().Alt {
		t.Fatal("prompt mark must clear alt")
	}
}

func TestInterceptOnlyAtEmptyPrompt(t *testing.T) {
	tr := NewTracker(10)
	// not at a prompt: passes
	o := tr.Input([]byte("?x\r"), false)
	if string(o.Forward) != "?x\r" || len(o.Asks) != 0 {
		t.Fatalf("%+v", o)
	}
	at(tr)
	o = tr.Input([]byte("?how are \x7f\x7fyou\x1b[A\r"), false)
	if len(o.Forward) != 0 || len(o.Asks) != 1 || o.Asks[0] != "how aryou" {
		t.Fatalf("%+v", o)
	}
	if !tr.Intercepting() {
		t.Fatal("asking flag")
	}
	if o := tr.Input([]byte("zzz\x03"), false); !o.Cancel || len(o.Forward) != 0 {
		t.Fatalf("%+v", o)
	}
	tr.AskDone()
	// a dirty line: ? goes to the shell
	at(tr)
	o = tr.Input([]byte("ls ?"), false)
	if string(o.Forward) != "ls ?" || len(o.Asks) != 0 {
		t.Fatalf("%+v", o)
	}
	// backspacing the prefix hands the line back
	at(tr)
	o = tr.Input([]byte("?\x7fls"), false)
	if string(o.Forward) != "ls" {
		t.Fatalf("%+v", o)
	}
	// type-ahead before the prompt is drawn makes the line dirty
	tr.Feed([]byte(osc("133;D;0")))
	tr.Input([]byte("a"), false)
	tr.Feed([]byte(osc("133;A") + "$ " + osc("133;B")))
	if o := tr.Input([]byte("?q\r"), false); len(o.Asks) != 0 {
		t.Fatal("type-ahead line must not be intercepted")
	}
	// ctrl-c aborts and asks for a redraw
	at(tr)
	o = tr.Input([]byte("?abc\x03"), false)
	if !o.Redraw || len(o.Forward) != 0 || len(o.Asks) != 0 {
		t.Fatalf("%+v", o)
	}
	// empty question
	at(tr)
	if o := tr.Input([]byte("?  \r"), false); len(o.Asks) != 0 || !o.Redraw {
		t.Fatalf("%+v", o)
	}
	// alt screen never intercepts
	at(tr)
	tr.Feed([]byte("\x1b[?1049h"))
	if o := tr.Input([]byte("?q\r"), false); len(o.Asks) != 0 {
		t.Fatal("intercepted in alt screen")
	}
}

func TestChatMode(t *testing.T) {
	tr := NewTracker(10)
	at(tr)
	o := tr.Input([]byte("what is this\r"), true)
	if len(o.Asks) != 1 || o.Asks[0] != "what is this" || len(o.Forward) != 0 {
		t.Fatalf("%+v", o)
	}
	tr.AskDone()
	at(tr)
	if o := tr.Input([]byte("\r"), true); string(o.Forward) != "\r" {
		t.Fatalf("empty enter must reach bash: %+v", o)
	}
}

func TestKeyFilter(t *testing.T) {
	var f KeyFilter
	out, acts := f.Filter([]byte("ab\x1dd cd"))
	if string(out) != "ab" || len(acts) != 1 || acts[0] != ActDetach {
		t.Fatalf("%q %v", out, acts)
	}
	f = KeyFilter{}
	out, acts = f.Filter([]byte{'x', Escape})
	out2, acts2 := f.Filter([]byte{'?', 'y', Escape, Escape, Escape, 'q'})
	if string(out) != "x" || len(acts) != 0 || len(acts2) != 1 || acts2[0] != ActChat ||
		!bytes.Equal(out2, []byte{'y', Escape, Escape, 'q'}) {
		t.Fatalf("%q %v | %q %v", out, acts, out2, acts2)
	}
	// without the prefix key, every byte passes unchanged
	rnd := rand.New(rand.NewSource(1))
	in := make([]byte, 100000)
	for i := range in {
		for in[i] = byte(rnd.Intn(256)); in[i] == Escape; in[i] = byte(rnd.Intn(256)) {
		}
	}
	out, acts = (&KeyFilter{}).Filter(in)
	if !bytes.Equal(out, in) || len(acts) != 0 {
		t.Fatal("passthrough not exact")
	}
}

func FuzzFeed(f *testing.F) {
	f.Add([]byte("\x1b]133;D;1\a\x1b[?1049h\x1b[2K"))
	f.Fuzz(func(t *testing.T, b []byte) {
		tr := NewTracker(10)
		tr.Feed(b)
		tr.Input(b, false)
		tr.Tail(0)
	})
}
