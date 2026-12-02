// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package shell understands the byte streams of an interactive shell on a
// pty: prompt marks, the directory, full-screen mode, a plain-text
// scrollback, and the interception of questions typed at an empty prompt.
package shell

import (
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Prompt is where the shell is in its prompt cycle.
type Prompt int

const (
	PromptNone    Prompt = iota // before the first mark, or between D and A
	PromptDrawing               // A seen: the prompt is being printed
	PromptInput                 // B seen: waiting for a command line
	PromptRunning               // C seen: a command runs
)

func (p Prompt) String() string {
	return [...]string{"none", "prompt", "input", "running"}[p]
}

// Mark is an OSC 133 mark seen in the output.
type Mark struct {
	Kind byte // 'A' 'B' 'C' 'D'
	Exit int  // for 'D'
}

const rawKeep = 32 << 10

// Tracker follows the output stream (Feed) and the input stream (Input) of
// one session. It is safe for concurrent use.
type Tracker struct {
	mu sync.Mutex

	prompt   Prompt
	cwd      string
	exit     int
	alt      bool
	maxLines int
	lines    []string
	cur      []rune
	col      int
	raw      []byte

	// output parser
	ps   int
	buf  []byte
	u8   []byte
	strT int // string kind: 0 none 1 OSC 2 other (DCS, PM, APC, SOS)

	// input state
	dirty  bool
	icpt   bool
	iline  []byte
	iesc   int
	asking bool
}

const (
	psGround = iota
	psEsc
	psEscInt
	psCSI
	psStr
	psStrEsc
)

// NewTracker keeps at most maxLines lines of scrollback.
func NewTracker(maxLines int) *Tracker {
	if maxLines < 1 {
		maxLines = 1
	}
	return &Tracker{maxLines: maxLines}
}

// State is a snapshot.
type State struct {
	Prompt Prompt
	Cwd    string
	Exit   int
	Alt    bool
}

func (t *Tracker) State() State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return State{t.prompt, t.cwd, t.exit, t.alt}
}

// Tail returns the last n lines of plain text, the unfinished line included.
func (t *Tracker) Tail(n int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	all := t.lines
	if len(t.cur) > 0 {
		all = append(append([]string(nil), all...), strings.TrimRight(string(t.cur), " "))
	}
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	return append([]string(nil), all...)
}

// RawTail is the most recent raw output, for replay on attach; empty while a
// full-screen program runs.
func (t *Tracker) RawTail() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.alt {
		return nil
	}
	return append([]byte(nil), t.raw...)
}

// Feed consumes output bytes and returns the marks they carried.
func (t *Tracker) Feed(p []byte) []Mark {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.alt {
		t.raw = append(t.raw, p...)
		if len(t.raw) > 2*rawKeep {
			t.raw = append([]byte(nil), t.raw[len(t.raw)-rawKeep:]...)
		}
	}
	var marks []Mark
	for _, b := range p {
		t.step(b, &marks)
	}
	return marks
}

func (t *Tracker) step(b byte, marks *[]Mark) {
	switch t.ps {
	case psGround:
		switch {
		case b == 0x1b:
			t.flushU8()
			t.ps = psEsc
		case b < 0x20 || b == 0x7f:
			t.flushU8()
			t.control(b)
		default:
			t.u8 = append(t.u8, b)
			if utf8.FullRune(t.u8) {
				r, _ := utf8.DecodeRune(t.u8)
				t.u8 = t.u8[:0]
				t.put(r)
			}
		}
	case psEsc:
		switch {
		case b == '[':
			t.ps, t.buf = psCSI, t.buf[:0]
		case b == ']':
			t.ps, t.strT, t.buf = psStr, 1, t.buf[:0]
		case b == 'P' || b == '_' || b == '^' || b == 'X':
			t.ps, t.strT, t.buf = psStr, 2, t.buf[:0]
		case b >= 0x20 && b <= 0x2f:
			t.ps = psEscInt
		default:
			t.ps = psGround
		}
	case psEscInt:
		if b < 0x20 || b > 0x2f {
			t.ps = psGround
		}
	case psCSI:
		if b >= 0x40 && b <= 0x7e {
			t.csi(t.buf, b)
			t.ps = psGround
		} else if len(t.buf) < 64 {
			t.buf = append(t.buf, b)
		}
	case psStr:
		switch b {
		case 0x07:
			t.endStr(marks)
		case 0x1b:
			t.ps = psStrEsc
		default:
			if len(t.buf) < 4096 {
				t.buf = append(t.buf, b)
			}
		}
	case psStrEsc:
		if b == '\\' {
			t.endStr(marks)
		} else {
			t.ps = psStr
			if len(t.buf) < 4096 {
				t.buf = append(t.buf, 0x1b, b)
			}
		}
	}
}

func (t *Tracker) flushU8() {
	if len(t.u8) > 0 {
		t.u8 = t.u8[:0]
	}
}

func (t *Tracker) control(b byte) {
	if t.alt {
		return
	}
	switch b {
	case '\n':
		t.commit()
	case '\r':
		t.col = 0
	case '\b':
		if t.col > 0 {
			t.col--
		}
	case '\t':
		for n := 8 - t.col%8; n > 0; n-- {
			t.put(' ')
		}
	}
}

func (t *Tracker) put(r rune) {
	if t.alt {
		return
	}
	if t.col < len(t.cur) {
		t.cur[t.col] = r
	} else {
		for len(t.cur) < t.col {
			t.cur = append(t.cur, ' ')
		}
		t.cur = append(t.cur, r)
	}
	t.col++
	if len(t.cur) > 4096 {
		t.commit()
	}
}

func (t *Tracker) commit() {
	t.lines = append(t.lines, strings.TrimRight(string(t.cur), " "))
	if len(t.lines) > t.maxLines {
		t.lines = append([]string(nil), t.lines[len(t.lines)-t.maxLines:]...)
	}
	t.cur, t.col = t.cur[:0], 0
}

func param(s string, i, def int) int {
	f := strings.Split(s, ";")
	if i >= len(f) || f[i] == "" {
		return def
	}
	n, err := strconv.Atoi(f[i])
	if err != nil || n < 0 || n > 10000 {
		return def
	}
	return n
}

func (t *Tracker) csi(params []byte, final byte) {
	s := string(params)
	if len(s) > 0 && s[0] == '?' && (final == 'h' || final == 'l') {
		for _, f := range strings.Split(s[1:], ";") {
			if f == "1049" || f == "47" || f == "1047" {
				t.alt = final == 'h'
			}
		}
		return
	}
	if t.alt || (len(s) > 0 && (s[0] < '0' || s[0] > '9') && s[0] != ';') {
		return
	}
	switch final {
	case 'C':
		t.col += param(s, 0, 1)
	case 'D':
		t.col = max(0, t.col-param(s, 0, 1))
	case 'G':
		t.col = max(0, param(s, 0, 1)-1)
	case 'K':
		switch param(s, 0, 0) {
		case 0:
			if t.col < len(t.cur) {
				t.cur = t.cur[:t.col]
			}
		case 2:
			t.cur = t.cur[:0]
		}
	case 'P':
		n := param(s, 0, 1)
		if t.col < len(t.cur) {
			end := min(len(t.cur), t.col+n)
			t.cur = append(t.cur[:t.col], t.cur[end:]...)
		}
	}
}

func (t *Tracker) endStr(marks *[]Mark) {
	t.ps = psGround
	if t.strT != 1 {
		return
	}
	s := string(t.buf)
	num, rest, _ := strings.Cut(s, ";")
	switch num {
	case "133":
		t.mark(rest, marks)
	case "7":
		if u, err := url.Parse(rest); err == nil && u.Scheme == "file" && u.Path != "" {
			t.cwd = u.Path
		}
	}
}

func (t *Tracker) mark(s string, marks *[]Mark) {
	if s == "" {
		return
	}
	m := Mark{Kind: s[0]}
	switch s[0] {
	case 'A':
		t.prompt = PromptDrawing
		t.alt = false // a program that died in full-screen mode
	case 'B':
		t.prompt = PromptInput
	case 'C':
		t.prompt = PromptRunning
	case 'D':
		t.prompt = PromptNone
		t.dirty = false
		if _, v, ok := strings.Cut(s, ";"); ok {
			if n, err := strconv.Atoi(strings.SplitN(v, ";", 2)[0]); err == nil {
				t.exit = n
				m.Exit = n
			}
		}
	default:
		return
	}
	*marks = append(*marks, m)
}
