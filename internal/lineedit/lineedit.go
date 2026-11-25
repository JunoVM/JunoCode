// Copyright 2026, Dario Casalinuovo. All rights reserved.

// Package lineedit is a small terminal line editor: raw-mode input with
// cursor editing, multi-line input, per-workspace history with incremental
// search, and completion through a callback. It draws inline in normal
// scrollback, never in the alternate screen.
//
// The editor is driven by Feed, which consumes keyboard bytes and returns
// the events the host must act on (submit, cancel, quit). Between calls the
// host writes its own output; Suspend clears the drawn prompt and Redraw
// puts it back.
package lineedit

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

// bracketed paste markers; the host enables them with ESC[?2004h.
var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")
)

// Config configures an Editor.
type Config struct {
	// Out is the drawing target; nil means os.Stdout.
	Out io.Writer
	// Prompt returns the text drawn before the line; nil or empty means "> ".
	Prompt func() string
	// Complete returns candidates replacing the non-blank run of characters
	// before the cursor; nil means no completion. Candidates are full
	// replacements: a directory candidate ends with "/", otherwise a single
	// candidate gets a trailing space.
	Complete func(line string, pos int) []string
	// History receives submitted lines; nil keeps no history.
	History *History
	// Width is the terminal width in columns; 0 queries it on each redraw.
	Width int
}

// EventKind classifies an event returned by Feed.
type EventKind int

const (
	// EventNone means editing continued; nothing for the host to do.
	EventNone EventKind = iota
	// EventSubmit: Line holds the submitted text (it may contain '\n').
	EventSubmit
	// EventEsc: Esc was pressed; cancel the running turn or ask.
	EventEsc
	// EventInterrupt: Ctrl-C cleared the line (and drew "^C").
	EventInterrupt
	// EventQuit: Ctrl-D on an empty line; the host should leave.
	EventQuit
	// EventSlash: '/' was typed on an empty line and was NOT inserted;
	// the host opens its command palette.
	EventSlash
	// EventExpand: Ctrl-O was pressed; the host shows the full output of
	// the last tool.
	EventExpand
)

// Event is one input event. Line carries the text for EventSubmit.
type Event struct {
	Kind EventKind
	Line string
}

// Editor edits one input line on a terminal. It is not safe for concurrent
// use; the host serialises Feed, Suspend and Redraw.
type Editor struct {
	cfg     Config
	out     io.Writer
	buf     []rune // the line, '\n' included for multi-line input
	cur     int    // cursor offset in runes
	drawn   bool   // the prompt and line are on screen
	rows    int    // terminal rows the drawing occupies
	srch    bool   // incremental search is active
	q       []rune // search query
	match   int    // index into the search matches
	draft   []rune // line saved when a history search starts
	esc     []byte // partial escape sequence held across Feed calls
	list    []string
	crow    int    // row of the cursor in the current drawing
	histAt  int    // history browser position, -1 outside
	hdraft  []rune // line saved when history browsing starts
	paste   []byte // bracketed paste collected until its end marker
	pasting bool
}

// New creates an editor with cfg; a nil Out means os.Stdout.
func New(cfg Config) *Editor {
	if cfg.Out == nil {
		cfg.Out = os.Stdout
	}
	return &Editor{cfg: cfg, out: cfg.Out, histAt: -1}
}

// Line returns the line currently being edited.
func (e *Editor) Line() string { return string(e.buf) }

// SetLine replaces the line and puts the cursor at its end (used for a
// proposed command or a palette fallback). The display is redrawn when it
// is up.
func (e *Editor) SetLine(s string) {
	e.buf = []rune(s)
	e.cur = len(e.buf)
	e.list = nil
	e.histAt = -1
	e.srch = false
	if e.drawn {
		e.Redraw()
	}
}

// promptText is the prompt the host asked for, or the search prompt.
func (e *Editor) promptText() string {
	if e.srch {
		return "(search `" + string(e.q) + "') "
	}
	if e.cfg.Prompt != nil {
		if p := e.cfg.Prompt(); p != "" {
			return p
		}
	}
	return "> "
}

// Feed consumes keyboard bytes and returns the events they produced. It
// draws as needed; while the editor is suspended it only updates the buffer.
// An escape sequence split across calls is held; a lone ESC byte at the end
// of a chunk is the Esc key. A bracketed paste is inserted as one
// multi-line line: nothing inside it is submitted or interpreted.
func (e *Editor) Feed(b []byte) []Event {
	var evs []Event
	for i := 0; i < len(b); i++ {
		if e.pasting {
			// everything up to the end marker is paste (it may span chunks)
			e.paste = append(e.paste, b[i:]...)
			k := bytes.Index(e.paste, pasteEnd)
			if k < 0 {
				return evs
			}
			text, rest := e.paste[:k], e.paste[k+len(pasteEnd):]
			e.pasting, e.paste = false, nil
			e.insertPaste(string(text))
			b, i = rest, -1 // what follows the marker is keys again
			continue
		}
		c := b[i]
		if len(e.esc) > 0 {
			e.esc = append(e.esc, c)
			st, a, r := seqAction(e.esc)
			switch st {
			case seqIncomplete:
				continue
			case seqInvalid:
				e.esc = e.esc[:0]
			case seqDone:
				e.esc = e.esc[:0]
				evs = append(evs, e.apply(a, r)...)
				if a == actPasteStart {
					b, i = b[i+1:], -1 // the rest of the chunk is paste
					continue
				}
			}
			continue
		}
		switch {
		case c == 0x1b:
			if i == len(b)-1 {
				evs = append(evs, e.apply(actEsc, 0)...)
			} else {
				e.esc = append(e.esc, c)
			}
		case c >= 0x80:
			r, size := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && size <= 1 {
				continue
			}
			i += size - 1
			evs = append(evs, e.apply(actInsert, r)...)
		default:
			a, r, ok := byteAction(c, e)
			if !ok {
				continue
			}
			evs = append(evs, e.apply(a, r)...)
		}
	}
	return evs
}

// Suspend clears the drawn prompt and line from the terminal so the host
// can write other output; drawing resumes at Redraw.
func (e *Editor) Suspend() {
	if !e.drawn {
		return
	}
	e.erase()
	e.drawn = false
	e.rows = 0
	e.list = nil
}

// Redraw draws the prompt and the current line again at the cursor. When
// the display is up it is first cleared.
func (e *Editor) Redraw() {
	if e.drawn {
		e.erase()
	}
	e.draw()
}

// refresh redraws only when the display is up (Feed must not resurrect a
// display the host suspended).
func (e *Editor) refresh() {
	if e.drawn {
		e.Redraw()
	}
}

// width is the terminal width for this redraw.
func (e *Editor) width() int {
	if e.cfg.Width > 0 {
		return e.cfg.Width
	}
	var ws [4]uint16
	f, ok := e.out.(*os.File)
	if !ok {
		return 80
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); errno != 0 || ws[1] == 0 {
		return 80
	}
	return int(ws[1])
}

// wordStart walks back from i over separators and then one word
// (letters, digits and '_').
func wordStart(s []rune, i int) int {
	for i > 0 && !isWord(s[i-1]) {
		i--
	}
	for i > 0 && isWord(s[i-1]) {
		i--
	}
	return i
}

// wordEnd walks forward from i over separators and then one word.
func wordEnd(s []rune, i int) int {
	for i < len(s) && !isWord(s[i]) {
		i++
	}
	for i < len(s) && isWord(s[i]) {
		i++
	}
	return i
}

func isWord(r rune) bool {
	return r == '_' || r >= 0x30 && r <= 0x39 || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= 0x80
}

// commonPrefix is the longest common prefix of ss.
func commonPrefix(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	p := ss[0]
	for _, s := range ss[1:] {
		for !strings.HasPrefix(s, p) {
			p = p[:len(p)-1]
		}
	}
	return p
}

// tokenStart is the beginning of the non-blank run before pos.
func tokenStart(s []rune, pos int) int {
	for pos > 0 && !isSpace(s[pos-1]) {
		pos--
	}
	return pos
}

func isSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }

// runeWidth counts one rune as one column (good enough for our prompts).
func runeWidth(r rune) int {
	if r == '\t' {
		return 8
	}
	return 1
}

// ---- drawing ----

// content is what the editor draws: prompt, line and completion list.
func (e *Editor) content() string {
	s := e.promptText() + string(e.buf)
	if len(e.list) > 0 {
		s += "\n" + strings.Join(e.list, "\n")
	}
	return s
}

// visualPos walks s and reports the (row, col) it ends at, modelling the
// terminal's deferred wrap: a rune that does not fit starts a new row.
func visualPos(s string, w int) (int, int) {
	row, col := 0, 0
	for _, r := range s {
		if r == '\n' {
			row++
			col = 0
			continue
		}
		rw := runeWidth(r)
		if w > 0 && col+rw > w {
			row++
			col = 0
		}
		col += rw
	}
	return row, col
}

// visualRows is the number of rows s occupies (the row the cursor ends on
// included).
func visualRows(s string, w int) int {
	row, _ := visualPos(s, w)
	return row + 1
}

// erase removes the drawn rows, leaving the cursor at their first column.
// The cursor may sit anywhere inside the drawing (at the edit position),
// so it walks to the bottom row first and then erases upwards.
func (e *Editor) erase() {
	if e.rows <= 0 {
		return
	}
	var b strings.Builder
	b.WriteString("\r")
	if d := e.rows - 1 - e.crow; d > 0 {
		fmt.Fprintf(&b, "\x1b[%dB", d)
	}
	for i := 0; i < e.rows; i++ {
		b.WriteString("\x1b[2K")
		if i < e.rows-1 {
			b.WriteString("\x1b[A")
		}
	}
	b.WriteString("\r")
	e.out.Write([]byte(b.String()))
}

// draw writes the content and puts the cursor back at the edit position.
func (e *Editor) draw() {
	s := e.content()
	w := e.width()
	target := e.promptText() + string(e.buf[:e.cur])
	endRow, _ := visualPos(s, w)
	crow, ccol := visualPos(target, w)
	var b strings.Builder
	b.WriteString(s)
	b.WriteString("\r")
	if d := crow - endRow; d < 0 {
		fmt.Fprintf(&b, "\x1b[%dA", -d)
	} else if d > 0 {
		fmt.Fprintf(&b, "\x1b[%dB", d)
	}
	if ccol > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", ccol)
	}
	e.out.Write([]byte(b.String()))
	e.rows = visualRows(s, w)
	e.crow = crow
	e.drawn = true
}

// ---- key handling ----

type action int

const (
	actNone action = iota
	actInsert
	actBackspace
	actDelete
	actLeft
	actRight
	actHome
	actEnd
	actWordLeft
	actWordRight
	actKillLine
	actKillEnd
	actKillWord
	actClearScreen
	actSubmit
	actInterrupt
	actQuit
	actEsc
	actSlash
	actExpand
	actOlder
	actNewer
	actSearch
	actTab
	actInsertNL
	actPasteStart
)

const (
	seqIncomplete = iota
	seqDone
	seqInvalid
)

// byteAction maps a single control byte to an action. '/' on an empty line
// is the slash event, otherwise a plain rune.
func byteAction(c byte, e *Editor) (action, rune, bool) {
	switch c {
	case 0x01:
		return actHome, 0, true
	case 0x02:
		return actLeft, 0, true
	case 0x03:
		return actInterrupt, 0, true
	case 0x04:
		return actQuit, 0, true
	case 0x05:
		return actEnd, 0, true
	case 0x06:
		return actRight, 0, true
	case 0x09:
		return actTab, 0, true
	case 0x0a:
		return actInsertNL, 0, true
	case 0x0b:
		return actKillEnd, 0, true
	case 0x0c:
		return actClearScreen, 0, true
	case 0x0d:
		return actSubmit, 0, true
	case 0x0e:
		return actNewer, 0, true
	case 0x0f:
		return actExpand, 0, true
	case 0x10:
		return actOlder, 0, true
	case 0x11:
		return actNewer, 0, true
	case 0x12:
		return actSearch, 0, true
	case 0x15:
		return actKillLine, 0, true
	case 0x17:
		return actKillWord, 0, true
	case 0x7f, 0x08:
		return actBackspace, 0, true
	}
	if c < 0x20 {
		return actNone, 0, false
	}
	if c == '/' && len(e.buf) == 0 && !e.srch {
		return actSlash, 0, true
	}
	return actInsert, rune(c), true
}

// seqAction parses a complete-or-growing escape sequence.
func seqAction(s []byte) (int, action, rune) {
	if len(s) == 0 || s[0] != 0x1b {
		return seqInvalid, actNone, 0
	}
	if len(s) == 1 {
		return seqIncomplete, actNone, 0
	}
	switch s[1] {
	case '[':
		for k := 2; k < len(s); k++ {
			if s[k] >= 0x40 && s[k] <= 0x7e {
				return csiAction(string(s[2:k]), s[k])
			}
		}
		if len(s) > 16 {
			return seqInvalid, actNone, 0
		}
		return seqIncomplete, actNone, 0
	case 'O':
		if len(s) < 3 {
			return seqIncomplete, actNone, 0
		}
		switch s[2] {
		case 'A':
			return seqDone, actOlder, 0
		case 'B':
			return seqDone, actNewer, 0
		case 'C':
			return seqDone, actRight, 0
		case 'D':
			return seqDone, actLeft, 0
		case 'H':
			return seqDone, actHome, 0
		case 'F':
			return seqDone, actEnd, 0
		}
		return seqInvalid, actNone, 0
	case 'b':
		return seqDone, actWordLeft, 0
	case 'f':
		return seqDone, actWordRight, 0
	case '\r', '\n':
		return seqDone, actInsertNL, 0
	case 0x1b:
		return seqDone, actEsc, 0
	}
	// Alt-<byte>: recognised, ignored by apply.
	return seqDone, actNone, 0
}

// csiAction maps ESC [ params final.
func csiAction(params string, final byte) (int, action, rune) {
	mod := ""
	if i := strings.IndexByte(params, ';'); i >= 0 {
		mod = params[i+1:]
	}
	switch final {
	case 'A':
		return seqDone, actOlder, 0
	case 'B':
		return seqDone, actNewer, 0
	case 'C':
		if mod == "5" {
			return seqDone, actWordRight, 0
		}
		return seqDone, actRight, 0
	case 'D':
		if mod == "5" {
			return seqDone, actWordLeft, 0
		}
		return seqDone, actLeft, 0
	case 'H':
		return seqDone, actHome, 0
	case 'F':
		return seqDone, actEnd, 0
	case '~':
		switch strings.SplitN(params, ";", 2)[0] {
		case "1":
			return seqDone, actHome, 0
		case "3":
			return seqDone, actDelete, 0
		case "4":
			return seqDone, actEnd, 0
		case "200":
			return seqDone, actPasteStart, 0
		}
		return seqDone, actNone, 0
	}
	return seqDone, actNone, 0
}

// apply executes one action, returning any host events.
func (e *Editor) apply(a action, r rune) []Event {
	if e.srch {
		return e.applySearch(a, r)
	}
	switch a {
	case actInsert:
		e.buf = insertRune(e.buf, e.cur, r)
		e.cur++
		e.histAt = -1
		e.list = nil
		e.refresh()
	case actInsertNL:
		e.buf = insertRune(e.buf, e.cur, '\n')
		e.cur++
		e.histAt = -1
		e.list = nil
		e.refresh()
	case actBackspace:
		if e.cur > 0 {
			e.buf = append(e.buf[:e.cur-1], e.buf[e.cur:]...)
			e.cur--
			e.histAt = -1
			e.list = nil
			e.refresh()
		}
	case actDelete:
		if e.cur < len(e.buf) {
			e.buf = append(e.buf[:e.cur], e.buf[e.cur+1:]...)
			e.histAt = -1
			e.list = nil
			e.refresh()
		}
	case actLeft:
		if e.cur > 0 {
			e.cur--
			e.refresh()
		}
	case actRight:
		if e.cur < len(e.buf) {
			e.cur++
			e.refresh()
		}
	case actHome:
		e.cur = 0
		e.refresh()
	case actEnd:
		e.cur = len(e.buf)
		e.refresh()
	case actWordLeft:
		e.cur = wordStart(e.buf, e.cur)
		e.refresh()
	case actWordRight:
		e.cur = wordEnd(e.buf, e.cur)
		e.refresh()
	case actKillLine:
		e.buf = nil
		e.cur = 0
		e.histAt = -1
		e.list = nil
		e.refresh()
	case actKillEnd:
		if e.cur < len(e.buf) {
			e.buf = e.buf[:e.cur]
			e.histAt = -1
			e.list = nil
			e.refresh()
		}
	case actKillWord:
		if e.cur > 0 {
			s := wordStart(e.buf, e.cur)
			e.buf = append(e.buf[:s], e.buf[e.cur:]...)
			e.cur = s
			e.histAt = -1
			e.list = nil
			e.refresh()
		}
	case actClearScreen:
		e.out.Write([]byte("\x1b[2J\x1b[H"))
		if e.drawn {
			e.drawn = false
			e.rows = 0
			e.draw()
		}
	case actSubmit:
		return e.submit()
	case actInterrupt:
		return e.interrupt()
	case actQuit:
		if len(e.buf) == 0 {
			e.Suspend()
			return []Event{{Kind: EventQuit}}
		}
		return e.apply(actDelete, 0)
	case actEsc:
		return []Event{{Kind: EventEsc}}
	case actPasteStart:
		e.pasting = true
		e.paste = nil
	case actSlash:
		if len(e.buf) == 0 {
			return []Event{{Kind: EventSlash}}
		}
		return e.apply(actInsert, '/')
	case actExpand:
		return []Event{{Kind: EventExpand}}
	case actOlder:
		e.histOlder()
	case actNewer:
		e.histNewer()
	case actSearch:
		e.enterSearch()
	case actTab:
		return e.complete()
	}
	return nil
}

// applySearch handles keys while the incremental search is active.
func (e *Editor) applySearch(a action, r rune) []Event {
	switch a {
	case actInsert, actInsertNL:
		if a == actInsertNL {
			r = '\n'
		}
		e.q = append(e.q, r)
		e.match = 0
		e.searchApply()
		e.refresh()
	case actBackspace:
		if len(e.q) > 0 {
			e.q = e.q[:len(e.q)-1]
			e.match = 0
			e.searchApply()
			e.refresh()
		}
	case actOlder, actSearch:
		if m := e.matches(); e.match < len(m)-1 {
			e.match++
			e.searchApply()
			e.refresh()
		}
	case actNewer:
		if e.match > 0 {
			e.match--
			e.searchApply()
			e.refresh()
		}
	case actSubmit:
		if len(e.matches()) > 0 {
			return e.submit()
		}
		e.endSearch()
		e.refresh()
	case actEsc:
		e.endSearch()
		e.refresh()
	case actInterrupt:
		e.srch = false
		e.q = nil
		return e.interrupt()
	}
	return nil
}

// submit clears the line, records it in history and returns it.
func (e *Editor) submit() []Event {
	text := string(e.buf)
	e.srch = false
	e.list = nil
	e.histAt = -1
	if e.cfg.History != nil {
		e.cfg.History.Add(text)
	}
	e.buf = nil
	e.cur = 0
	e.Suspend()
	return []Event{{Kind: EventSubmit, Line: text}}
}

// interrupt is Ctrl-C: drop the line and draw a fresh prompt when the
// display is up; while suspended it only clears the buffer.
func (e *Editor) interrupt() []Event {
	wasDrawn := e.drawn
	e.Suspend()
	e.buf = nil
	e.cur = 0
	e.list = nil
	e.histAt = -1
	e.srch = false
	e.q = nil
	if wasDrawn {
		e.out.Write([]byte("^C\r\n"))
		e.draw()
	}
	return []Event{{Kind: EventInterrupt}}
}

// ---- history browsing ----

func (e *Editor) histOlder() {
	if e.cfg.History == nil {
		return
	}
	ents := e.cfg.History.Entries()
	if len(ents) == 0 {
		return
	}
	if e.histAt == -1 {
		e.hdraft = append([]rune{}, e.buf...)
		e.histAt = len(ents) - 1
	} else if e.histAt > 0 {
		e.histAt--
	} else {
		return
	}
	if e.histAt < len(ents) {
		e.buf = []rune(ents[e.histAt])
		e.cur = len(e.buf)
		e.list = nil
		e.refresh()
	}
}

func (e *Editor) histNewer() {
	if e.histAt == -1 || e.cfg.History == nil {
		return
	}
	ents := e.cfg.History.Entries()
	e.histAt++
	if e.histAt >= len(ents) {
		e.histAt = -1
		e.buf = append([]rune{}, e.hdraft...)
	} else {
		e.buf = []rune(ents[e.histAt])
	}
	e.cur = len(e.buf)
	e.list = nil
	e.refresh()
}

// ---- incremental search ----

func (e *Editor) enterSearch() {
	e.srch = true
	e.q = e.q[:0]
	e.match = 0
	e.draft = append([]rune{}, e.buf...)
	e.histAt = -1
	e.list = nil
	e.searchApply()
	e.refresh()
}

func (e *Editor) endSearch() {
	e.srch = false
	e.q = nil
	e.buf = append([]rune{}, e.draft...)
	e.cur = len(e.buf)
}

// matches returns history entries containing the query, newest first.
func (e *Editor) matches() []string {
	if e.cfg.History == nil {
		return nil
	}
	ents := e.cfg.History.Entries()
	q := strings.ToLower(string(e.q))
	out := make([]string, 0, len(ents))
	for i := len(ents) - 1; i >= 0; i-- {
		if strings.Contains(strings.ToLower(ents[i]), q) {
			out = append(out, ents[i])
		}
	}
	return out
}

// searchApply puts the current match (or the draft) on the line.
func (e *Editor) searchApply() {
	m := e.matches()
	if len(m) == 0 {
		e.buf = append([]rune{}, e.draft...)
		e.cur = len(e.buf)
		return
	}
	if e.match >= len(m) {
		e.match = len(m) - 1
	}
	e.buf = []rune(m[e.match])
	e.cur = len(e.buf)
}

// ---- completion ----

func (e *Editor) complete() []Event {
	if e.cfg.Complete == nil {
		e.out.Write([]byte("\a"))
		return nil
	}
	line := string(e.buf)
	cands := e.cfg.Complete(line, e.cur)
	if len(cands) == 0 {
		e.out.Write([]byte("\a"))
		return nil
	}
	ts := tokenStart(e.buf, e.cur)
	tok := string(e.buf[ts:e.cur])
	if len(cands) == 1 {
		rep := cands[0]
		if !strings.HasSuffix(rep, " ") && !strings.HasSuffix(rep, "/") {
			rep += " "
		}
		e.replaceToken(ts, rep)
		e.list = nil
		e.histAt = -1
		e.refresh()
		return nil
	}
	common := commonPrefix(cands)
	if len(common) > len(tok) && strings.HasPrefix(common, tok) {
		e.replaceToken(ts, common)
		e.list = nil
		e.histAt = -1
		e.refresh()
		return nil
	}
	show := cands
	var extra int
	if len(show) > 10 {
		extra = len(show) - 10
		show = show[:10]
	}
	e.list = append([]string{}, show...)
	if extra > 0 {
		e.list = append(e.list, fmt.Sprintf("… %d more", extra))
	}
	e.refresh()
	return nil
}

// replaceToken swaps the token ending at ts for rep.
func (e *Editor) replaceToken(ts int, rep string) {
	runes := []rune(rep)
	tail := append([]rune{}, e.buf[e.cur:]...)
	head := append([]rune{}, e.buf[:ts]...)
	e.buf = append(head, runes...)
	e.buf = append(e.buf, tail...)
	e.cur = ts + len(runes)
}

func insertRune(s []rune, pos int, r rune) []rune {
	out := make([]rune, 0, len(s)+1)
	out = append(out, s[:pos]...)
	out = append(out, r)
	out = append(out, s[pos:]...)
	return out
}

// insertPaste puts the pasted text in as one insertion: CRLF and CR become
// line breaks, the newlines stay in the line (Enter submits them together),
// and no key of the pasted text is acted on.
func (e *Editor) insertPaste(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	for _, r := range s {
		e.buf = insertRune(e.buf, e.cur, r)
		e.cur++
	}
	e.histAt = -1
	e.list = nil
	e.refresh()
}
