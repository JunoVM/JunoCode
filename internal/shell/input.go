// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package shell

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// Out is what to do with one chunk of keyboard input.
type Out struct {
	Forward []byte   // to the shell's pty
	Echo    []byte   // to the user's terminal
	Asks    []string // completed questions, in order
	Cancel  bool     // Ctrl-C while a question is pending
	Redraw  bool     // the shell should redraw its prompt line
}

func startsIntercept(b byte, chat bool) bool {
	if chat {
		return b >= 0x20 && b != 0x7f
	}
	return b == '?'
}

// Input routes keyboard bytes. A line is taken from the shell only when the
// shell sits at a prompt with nothing typed (or, in chat mode, any line typed
// there): the bytes are echoed by us, edited minimally, and never forwarded.
// Everything else goes to the shell untouched.
func (t *Tracker) Input(p []byte, chat bool) Out {
	t.mu.Lock()
	defer t.mu.Unlock()
	var o Out
	for _, b := range p {
		if t.asking {
			if b == 0x03 {
				o.Cancel = true
			}
			continue
		}
		if t.icpt {
			t.intercept(b, chat, &o)
			continue
		}
		if t.prompt == PromptInput && !t.dirty && !t.alt && startsIntercept(b, chat) {
			t.icpt, t.iesc = true, 0
			t.iline = append(t.iline[:0], b)
			o.Echo = append(o.Echo, b)
			continue
		}
		o.Forward = append(o.Forward, b)
		if t.prompt != PromptRunning {
			t.dirty = true
		}
	}
	return o
}

func (t *Tracker) intercept(b byte, chat bool, o *Out) {
	switch t.iesc {
	case 1:
		switch b {
		case '[':
			t.iesc = 2
		case 'O':
			t.iesc = 3
		default:
			t.iesc = 0
		}
		return
	case 2:
		if b >= 0x40 && b <= 0x7e {
			t.iesc = 0
		}
		return
	case 3:
		t.iesc = 0
		return
	}
	switch {
	case b == 0x1b:
		t.iesc = 1
	case b == '\r' || b == '\n':
		t.icpt = false
		q := string(t.iline)
		if !chat {
			q = strings.TrimPrefix(q, "?")
		}
		q = strings.TrimSpace(q)
		if q == "" {
			o.Echo = append(o.Echo, "\r\n"...)
			o.Redraw = true
			return
		}
		t.asking = true
		o.Asks = append(o.Asks, q)
	case b == 0x03:
		t.icpt = false
		o.Echo = append(o.Echo, "^C\r\n"...)
		o.Redraw = true
	case b == 0x7f || b == 0x08:
		if len(t.iline) > 0 {
			_, n := utf8.DecodeLastRune(t.iline)
			t.iline = t.iline[:len(t.iline)-n]
			o.Echo = append(o.Echo, "\b \b"...)
		}
		if len(t.iline) == 0 {
			t.icpt = false
		}
	case b == 0x15:
		o.Echo = append(o.Echo, bytes.Repeat([]byte("\b \b"), utf8.RuneCount(t.iline))...)
		t.iline, t.icpt = t.iline[:0], false
	case b < 0x20:
	default:
		if len(t.iline) < 4096 {
			t.iline = append(t.iline, b)
			o.Echo = append(o.Echo, b)
		}
	}
}

// AskDone ends the pending-question state set by Input.
func (t *Tracker) AskDone() {
	t.mu.Lock()
	t.asking = false
	t.mu.Unlock()
}

// Intercepting reports whether a question is being typed or answered.
func (t *Tracker) Intercepting() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.icpt || t.asking
}

// MarkDirty records that the line now holds text we typed for the user.
func (t *Tracker) MarkDirty() {
	t.mu.Lock()
	t.dirty = true
	t.mu.Unlock()
}
