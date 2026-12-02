// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/JunoVM/junocode/internal/proto"
)

// item is one row of the palette: the name is what the filter matches,
// the description shows next to it, run executes it.
type item struct {
	Name, Desc string
	Run        func()
}

// filter keeps the items whose name matches q, ranked: a name starting
// with q first, one containing it next, one merely spelling its letters
// last; equal ranks are ordered by name. The empty query keeps the
// original order.
func filter(items []item, q string) []item {
	if q == "" {
		return items
	}
	ql := strings.ToLower(q)
	type hit struct {
		it   item
		rank int
	}
	var hits []hit
	for _, it := range items {
		n := strings.ToLower(it.Name)
		switch {
		case strings.HasPrefix(n, ql):
			hits = append(hits, hit{it, 0})
		case strings.Contains(n, ql):
			hits = append(hits, hit{it, 1})
		case subsequence(n, ql):
			hits = append(hits, hit{it, 2})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		return strings.ToLower(hits[i].it.Name) < strings.ToLower(hits[j].it.Name)
	})
	out := make([]item, len(hits))
	for i, h := range hits {
		out[i] = h.it
	}
	return out
}

// subsequence reports whether the letters of want appear in name in
// order; it is the loosest match a query can make.
func subsequence(name, want string) bool {
	wr := []rune(want)
	i := 0
	for _, r := range name {
		if i < len(wr) && r == wr[i] {
			i++
		}
	}
	return i == len(wr)
}

// visible is the largest number of items Draw shows at once.
const visible = 8

// palette is the inline, filterable list '/' opens under the prompt:
// the query first, then at most visible matches, the selected row
// reversed. It never takes over the screen. Closing erases its rows
// (no alt screen).
type palette struct {
	all, shown []item
	q          string
	sel        int
	rows       int
	open       bool
	w          io.Writer
	pick       *item
}

type paletteItem = item

// palResult is what feed reports to the caller.
type palResult int

const (
	palNone palResult = iota
	palEnter
	palCancel
)

func newPalette(w io.Writer, items []item) *palette {
	p := &palette{w: w}
	p.reset(items)
	return p
}

func (p *palette) width() int {
	if _, c := termSize(); c > 0 {
		return c
	}
	return 80
}

// feed applies input keys; Enter and Esc report the close, the caller closes.
func (p *palette) feed(b []byte) palResult {
	done, ch := p.Key(b)
	switch {
	case done && ch != nil:
		c := *ch
		p.pick = &c
		return palEnter
	case done:
		return palCancel
	}
	p.Draw(p.w, p.width())
	return palNone
}

// chosen is the item Enter picked.
func (p *palette) chosen() (item, bool) {
	if p.pick == nil {
		return item{}, false
	}
	return *p.pick, true
}

func (p *palette) close() { p.Close(p.w); p.open = false; p.pick = nil }

func (p *palette) erase() { p.Erase(p.w) }

func (p *palette) draw() { p.Draw(p.w, p.width()) }

// replace swaps the items and draws the palette.
func (p *palette) replace(items []item) {
	p.reset(items)
	p.Draw(p.w, p.width())
}

// undoBox asks for the confirmation of an undo.
func undoBox(w io.Writer) {
	io.WriteString(w, "\r\n"+"restore the last checkpoint? [y/N] ")
}

// reset replaces the items and clears the filter.
func (p *palette) reset(items []item) {
	p.all, p.shown = items, filter(items, "")
	p.q, p.sel = "", 0
}

// Key applies a chunk of input keys: printable runes and backspace edit
// the query, Up and Down move the selection (wrapping at both ends),
// Enter picks the selected item and a lone Esc closes with none. done
// reports the close; chosen is nil unless Enter picked an item.
func (p *palette) Key(b []byte) (done bool, chosen *item) {
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == 0x1b:
			if i+2 < len(b) && b[i+1] == '[' && (b[i+2] == 'A' || b[i+2] == 'B') {
				p.move(b[i+2] == 'B')
				i += 2
				continue
			}
			if i == len(b)-1 {
				return true, nil // a lone Esc closes without a choice
			}
		case c == '\r' || c == '\n':
			if p.sel >= 0 && p.sel < len(p.shown) {
				return true, &p.shown[p.sel]
			}
		case c == 0x7f || c == 0x08:
			p.backspace()
		case c >= 0x20:
			r, size := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && size <= 1 {
				continue
			}
			p.q += string(r)
			p.refilter()
			i += size - 1
		}
	}
	return false, nil
}

// Draw draws the palette under the prompt: the query, then the matches
// (at most visible, the selected row reversed), after erasing whatever
// was drawn before, and remembers its rows for that erasing.
func (p *palette) Draw(w io.Writer, width int) {
	p.Erase(w)
	var b strings.Builder
	b.WriteString("/" + p.q + "\n")
	if len(p.shown) == 0 {
		b.WriteString(dim + "(no match)" + reset + "\n")
	} else {
		start := 0
		if p.sel >= visible {
			start = p.sel - visible + 1
		}
		for i := start; i < len(p.shown) && i < start+visible; i++ {
			row := p.shown[i].Name
			if d := strings.TrimSpace(p.shown[i].Desc); d != "" {
				row += "  " + d
			}
			if i == p.sel {
				b.WriteString("\x1b[7m" + cut(row, width) + reset + "\n")
			} else {
				b.WriteString("  " + cut(row, width) + "\n")
			}
		}
	}
	s := b.String()
	io.WriteString(w, s)
	p.rows = strings.Count(s, "\n")
	p.open = true
}

// Erase removes the drawn rows; the query and the selection stay.
func (p *palette) Erase(w io.Writer) {
	if p.rows == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("\r")
	for i := 0; i < p.rows; i++ {
		b.WriteString("\x1b[2K")
		if i < p.rows-1 {
			b.WriteString("\x1b[A")
		}
	}
	b.WriteString("\r")
	io.WriteString(w, b.String())
	p.rows = 0
}

// Close erases the palette and clears the filter: nothing of it stays
// on the screen.
func (p *palette) Close(w io.Writer) {
	p.Erase(w)
	p.q, p.sel = "", 0
	p.shown = p.all
	p.open = false
}

// refilter applies the query to the items and starts the selection over.
func (p *palette) refilter() {
	p.shown = filter(p.all, p.q)
	p.sel = 0
}

// backspace drops the last rune of the query.
func (p *palette) backspace() {
	if p.q == "" {
		return
	}
	r := []rune(p.q)
	p.q = string(r[:len(r)-1])
	p.refilter()
}

// move walks the selection one row, wrapping at both ends.
func (p *palette) move(down bool) {
	n := len(p.shown)
	if n == 0 {
		return
	}
	if down {
		p.sel = (p.sel + 1) % n
		return
	}
	p.sel--
	if p.sel < 0 {
		p.sel = n - 1
	}
}

// cut shortens a row to width runes.
func cut(s string, width int) string {
	if width <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) > width {
		return string(r[:width])
	}
	return s
}

// sessionItems lists the sessions of one kind as "id  dir  state" rows;
// choosing one calls run with its id and directory.
func sessionItems(c *proto.Client, kind string, run func(id, dir string)) ([]item, error) {
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil {
		return nil, err
	}
	var items []item
	for _, s := range r.Sessions {
		if kind != "" && s.Kind != kind {
			continue
		}
		sid, dir := s.ID, s.Dir
		if dir == "" {
			dir = s.Cwd
		}
		label := strings.TrimSpace(dir + "  " + s.State)
		items = append(items, item{Name: sid, Desc: label, Run: func() { run(sid, dir) }})
	}
	return items, nil
}

// undoRefusal is why /undo cannot run now, or "".
func undoRefusal(busy bool) string {
	if busy {
		return "busy: wait for the turn to end before /undo"
	}
	return ""
}
