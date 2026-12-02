// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/JunoVM/junocode/internal/lineedit"
	"github.com/JunoVM/junocode/internal/proto"
)

const (
	dim   = "\x1b[2m"
	reset = "\x1b[0m"
	clear = "\r\x1b[2K"
)

// ui renders agent events. It is driven by one goroutine only.
type ui struct {
	out     io.Writer
	tty     bool
	barRows int       // terminal height the scroll region was set for
	midLine bool      // assistant text is on the current line
	think   time.Time // zero when not thinking
	pending []proto.PendingInfo
	// token counts: this turn (t) and the session (s)
	tIn, tCached, tOut int
	sIn, sCached, sOut int
	bar                barInfo
	project            string
	skills             []string
	// calls remembers the tool calls of this turn, lastCall is the one
	// whose spinner row is on screen, adiff carries an approval's diff to
	// its answer, and md holds the assistant text until a line completes.
	calls    map[string]toolCall
	lastCall string
	spin     *spinRow
	adiff    map[string]string
	md       md
}

// toolCall is what a tool call looked like when it started.
type toolCall struct {
	name, sum, pref string
	start           time.Time
}

// spinRow is the animated row of the tool call running right now; while it
// is set the row is the current terminal row and ends without a newline.
type spinRow struct {
	id    string
	name  string
	sum   string
	pref  string
	start time.Time
}

func (u *ui) w(s string) {
	if u.spin != nil {
		u.park()
	}
	io.WriteString(u.out, s)
}

func (u *ui) dimLine(s string) {
	if u.tty {
		u.w(dim + s + reset + "\n")
	} else {
		u.w(s + "\n")
	}
}

func (u *ui) fresh() {
	if u.midLine {
		u.w("\n")
		u.midLine = false
	}
}

// tick redraws the thinking status in place (terminals only).
func (u *ui) tick() {
	if u.spin != nil {
		u.drawSpin()
		return
	}
	if u.think.IsZero() || !u.tty {
		return
	}
	u.w(clear + dim + fmt.Sprintf("thinking… %ds", int(time.Since(u.think).Seconds())) + reset)
}

// spinFrames is the spinner animation of a running tool call.
var spinFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// drawSpin redraws the spinner row in place.
func (u *ui) drawSpin() {
	if u.spin == nil {
		return
	}
	f := spinFrames[(time.Since(u.spin.start).Milliseconds()/120)%int64(len(spinFrames))]
	io.WriteString(u.out, clear+dim+f+reset+" "+u.spin.pref+u.spin.name+" "+u.spin.sum)
}

// park freezes the spinner row with an ellipsis and ends it, so following
// output starts on a clean row; the call's result then prints normally.
func (u *ui) park() {
	if u.spin == nil {
		return
	}
	sp := u.spin
	u.spin = nil
	io.WriteString(u.out, clear+dim+"… "+sp.pref+sp.name+" "+sp.sum+reset+"\n")
}

// mdWrite hands assistant text to the renderer: complete lines are drawn
// (framed code, bold headings, bullets) and the tail is held until it
// finishes. Non-tty output is written untouched.
func (u *ui) mdWrite(t string) {
	if t == "" {
		return
	}
	u.w(u.md.Feed(t, u.tty))
}

// mdFlush writes the held tail (before other output takes the row).
func (u *ui) mdFlush() {
	s := u.md.Flush()
	if s == "" {
		return
	}
	u.w(s + "\n")
	u.midLine = false
}

// argSlot is the slot a slot tool runs in (its line gets the sN › prefix).
func argSlot(d map[string]any) string {
	m, _ := d["args"].(map[string]any)
	return str(m, "slot")
}

// endThink replaces the status with the final one-line summary.
func (u *ui) endThink() {
	if u.think.IsZero() {
		return
	}
	d := time.Since(u.think)
	u.think = time.Time{}
	if u.tty {
		u.w(clear)
	}
	u.dimLine(fmt.Sprintf("thought for %ds", int(d.Seconds()+0.5)))
}

func str(d map[string]any, k string) string { s, _ := d[k].(string); return s }

// headOf is the folded head of a tool result: its first lines.
func headOf(d map[string]any) []string {
	arr, _ := d["head"].([]any)
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// argSummary picks the interesting argument of a tool call.
func argSummary(args any) string {
	m, _ := args.(map[string]any)
	for _, k := range []string{"command", "filePath", "pattern", "path"} {
		if s := str(m, k); s != "" {
			return oneLine(s, 100)
		}
	}
	b, _ := json.Marshal(args)
	return oneLine(string(b), 100)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return s
}

// subPrefix is "sN: " for a subagent's event.
func subPrefix(d map[string]any) string { return subLabel(str(d, "sub")) }

// subLabel is subPrefix for a record that already carries the sub field.
func subLabel(sub string) string {
	if sub != "" {
		return sub + " › "
	}
	return ""
}

func num(d map[string]any, k string) int {
	f, _ := d[k].(float64)
	return int(f)
}

func kfmt(n int) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}

// usageLine formats "12.3k in (9.8k cached) · 410 out".
func usageLine(in, cached, out int) string {
	s := kfmt(in) + " in"
	if cached > 0 {
		s += " (" + kfmt(cached) + " cached)"
	}
	return s + " · " + kfmt(out) + " out"
}

func (u *ui) handle(ev string, d map[string]any) {
	switch ev {
	case "agent.usage":
		u.bar.Spent = num(d, "spent")
		if v, ok := d["cost"].(float64); ok {
			u.bar.Cost = v
		}
		u.tIn += num(d, "prompt")
		u.tCached += num(d, "cached")
		u.tOut += num(d, "completion")
		if str(d, "sub") != "" {
			// a subagent's totals are its own: add to the session's
			u.sIn += num(d, "prompt")
			u.sCached += num(d, "cached")
			u.sOut += num(d, "completion")
			return
		}
		u.bar.Prompt = num(d, "prompt")
		u.sIn, u.sCached, u.sOut = num(d, "total_prompt"), num(d, "total_cached"), num(d, "total_completion")
		return
	case "agent.elide":
		u.bar.Elides = num(d, "count")
		u.fresh()
		return
	case "agent.compact":
		u.bar.Compacts = num(d, "count")
		u.fresh()
		u.dimLine("[context compacted]")
		return
	case "agent.restart":
		u.bar.Stalls = num(d, "stalls")
		u.fresh()
		u.dimLine("[" + str(d, "note") + "]")
		return
	case "agent.thinking":
		if u.think.IsZero() {
			u.fresh()
			u.think = time.Now()
			if u.tty {
				u.tick()
			}
		}
		return
	case "agent.reasoning":
		u.endThink()
		return
	case "agent.user", "agent.decision", "agent.assistant", "agent.sub_start", "agent.sub_end":
		return
	}
	u.endThink()
	switch ev {
	case "agent.delta":
		t := str(d, "text")
		u.mdWrite(t)
		if t != "" {
			u.midLine = !strings.HasSuffix(t, "\n")
		}
	case "agent.tool_call":
		u.mdFlush()
		u.fresh()
		id := str(d, "id")
		name := str(d, "name")
		sum := argSummary(d["args"])
		pref := subPrefix(d)
		if pref == "" {
			if sl := argSlot(d); sl != "" {
				pref = sl + " › "
			}
		}
		if u.calls == nil {
			u.calls = map[string]toolCall{}
		}
		start := time.Now()
		u.calls[id] = toolCall{name: name, sum: sum, pref: pref, start: start}
		u.lastCall = id
		if u.tty {
			if u.spin != nil {
				u.park()
			}
			u.spin = &spinRow{id: id, name: name, sum: sum, pref: pref, start: start}
			u.drawSpin()
		} else {
			u.dimLine(pref + fmt.Sprintf("> %s %s", name, sum))
		}
	case "agent.tool_result":
		u.mdFlush()
		u.fresh()
		id := str(d, "id")
		ok, _ := d["ok"].(bool)
		ms := int64(num(d, "ms"))
		name := str(d, "name")
		sum := str(d, "summary")
		tc := u.calls[id]
		delete(u.calls, id)
		if name == "" {
			name = tc.name
		}
		disp := sum
		if disp == "" {
			disp = tc.sum
		}
		mark := "✓"
		if !ok {
			mark = "✗"
		}
		if u.tty {
			if ok {
				mark = greenS + mark + reset
			} else {
				mark = redS + mark + reset
			}
		}
		line := mark + " " + tc.pref + name + " " + disp + "  " + fmtDuration(ms)
		if u.tty && u.lastCall == id && u.spin != nil {
			// the spinner row becomes the final line
			io.WriteString(u.out, clear+line+"\n")
			u.spin = nil
		} else {
			u.w(line + "\n")
		}
		if !u.tty {
			break // a non-tty result line is all there is
		}
		for _, h := range fold(headOf(d), num(d, "lines")) {
			u.w(dim + "  " + h + reset + "\n")
		}
		if ds := str(d, "diff"); ds != "" {
			u.w(colorDiff(ds, true) + "\n")
		}
	case "agent.approval":
		u.mdFlush()
		u.fresh()
		aid := str(d, "id")
		if ds := str(d, "diff"); ds != "" {
			if u.adiff == nil {
				u.adiff = map[string]string{}
			}
			u.adiff[aid] = ds
		}
		u.pending = append(u.pending, proto.PendingInfo{ID: aid, Class: str(d, "class"),
			Tool: str(d, "tool"), Summary: str(d, "summary")})
		if len(u.pending) == 1 {
			u.ask()
		}
	case "agent.error":
		u.mdFlush()
		u.fresh()
		u.w("error: " + str(d, "error") + "\n")
	case "agent.turn_end":
		u.mdFlush()
		u.fresh()
		if u.spin != nil {
			u.park()
		}
		if r := str(d, "reason"); r == "cancelled" || r == "max_steps" || r == "budget" || r == "loop" {
			u.dimLine("[" + r + "]")
		}
		if u.tIn+u.tOut > 0 {
			u.dimLine(usageLine(u.tIn, u.tCached, u.tOut) + "  |  session " + usageLine(u.sIn, u.sCached, u.sOut) +
				fmt.Sprintf("  |  elided %d, compacted %d", u.bar.Elides, u.bar.Compacts))
		}
		u.tIn, u.tCached, u.tOut = 0, 0, 0
	}
}

func (u *ui) ask() {
	p := u.pending[0]
	if !u.tty {
		u.w(fmt.Sprintf("allow %s: %s ? [y/n/a(lways)] ", p.Class, oneLine(p.Summary, 100)))
		return
	}
	// an inline box: the class, the summary and the diff when there is one
	var b strings.Builder
	b.WriteString(dim + "╭─" + reset + " approve " + p.Class + "\n")
	b.WriteString(dim + "│" + reset + " " + oneLine(p.Summary, 100) + "\n")
	for _, ln := range strings.Split(strings.TrimRight(u.adiff[p.ID], "\n"), "\n") {
		if ln == "" {
			continue
		}
		b.WriteString(dim + "│" + reset + " " + colorDiffLine(ln, true) + "\n")
	}
	b.WriteString(dim + "╰─" + reset + " [y]es [n]o [a]lways\n")
	u.w(b.String())
}

// isAnswer reports whether a line is an approval answer (y/n/a forms).
func isAnswer(line string) bool {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes", "n", "no", "a", "always":
		return true
	}
	return false
}

// answer resolves the first pending approval from a typed line; ok is false
// when the line is not a valid answer.
func (u *ui) answer(line string) (id, decision string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		decision = "approve"
	case "n", "no":
		decision = "deny"
	case "a", "always":
		decision = "always"
	default:
		return "", "", false
	}
	id = u.pending[0].ID
	u.pending = u.pending[1:]
	delete(u.adiff, id)
	if len(u.pending) > 0 {
		u.ask()
	}
	return id, decision, true
}

// agentCommand normalizes aliases (/exit, /quit, /help, :commands) to the
// canonical :command; unknown is true for an unrecognized single-word command.
func agentCommand(l string) (cmd string, unknown bool) {
	switch l {
	case "/exit", "/quit":
		return ":q", false
	case "/help", ":commands":
		return ":help", false
	case ":q", ":kill", ":help", ":compact", ":r":
		return l, false
	}
	if len(l) > 1 && (l[0] == ':' || l[0] == '/') && !strings.ContainsAny(l[1:], " \t/\n") {
		return "", true
	}
	return "", false
}

const agentUsage = `usage: junocode [-C DIR] [-policy FILE] [ID]   chat with an agent session (new in DIR, or resume ID)
commands: :r last reasoning   :compact summarize history   :q leave (the session keeps running)   :kill end the session   Esc cancel the turn   Ctrl-C clear the line   Ctrl-D leave   Ctrl-O last output`

func isTTY(fd int) bool {
	var t syscall.Termios
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return e == 0
}

func runAgent(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	dir := fs.String("C", "", "workspace directory")
	policy := fs.String("policy", "", "policy file (absolute path)")
	fs.Parse(args)
	if fs.NArg() > 1 {
		return fmt.Errorf(agentUsage)
	}
	c, err := connect()
	if err != nil {
		return err
	}
	cwd := *dir
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	cwd, _ = filepath.Abs(cwd)
	var id string
	if fs.NArg() == 1 {
		if id, err = resolve(c, fs.Arg(0)); err != nil {
			return err
		}
	} else {
		r, _, err := c.Call(proto.Request{Op: "session.create", Kind: "agent", Cwd: cwd, Policy: *policy})
		if err != nil {
			return err
		}
		id = r.Session.ID
		go takeSnapshot(id, cwd)
	}
	events := make(chan proto.Reply, 64)
	var ec *proto.Client
	var streamGen atomic.Int32
	// startStream subscribes to a session's events; a resumed session
	// starts a new stream and the stale one exits without closing events.
	startStream := func(sid string) error {
		nc, err := connect()
		if err != nil {
			return err
		}
		if _, _, err := nc.Call(proto.Request{Op: "events", Session: sid}); err != nil {
			nc.Close()
			return err
		}
		old := ec
		ec = nc
		myGen := streamGen.Add(1)
		go func() {
			for {
				var r proto.Reply
				if _, err := nc.Read(&r); err != nil {
					if streamGen.Load() == myGen {
						close(events)
					}
					return
				}
				events <- r
			}
		}()
		if old != nil {
			old.Close()
		}
		return nil
	}
	defer func() {
		if ec != nil {
			ec.Close()
		}
	}()
	if err := startStream(id); err != nil {
		return err
	}
	u := &ui{out: os.Stdout, tty: isTTY(1)}
	// non-tty stdin keeps the line-based loop; a terminal gets the line
	// editor (raw mode, history, completion) on the one shared prompt
	lines := make(chan string, 16)
	inCh := make(chan []byte, 64)
	var ed *lineedit.Editor
	if isTTY(0) {
		restore, rerr := lineedit.MakeRaw(0)
		if rerr != nil {
			return fmt.Errorf("standard input is not a terminal")
		}
		lineedit.RestoreOnSignals(restore)
		defer restore()
		// bracketed paste: a pasted block is one message, not one per line
		io.WriteString(os.Stdout, "\x1b[?2004h")
		defer io.WriteString(os.Stdout, "\x1b[?2004l")
		hist := lineedit.LoadHistory(cwd)
		comp := &completer{
			cwd:    func() string { return cwd },
			skills: func() []string { return u.skills },
		}
		ed = lineedit.New(lineedit.Config{
			Out:      os.Stdout,
			Prompt:   func() string { return "> " },
			Complete: comp.complete,
			History:  hist,
		})
		go func() {
			defer close(inCh)
			buf := make([]byte, 4096)
			for {
				n, err := os.Stdin.Read(buf)
				if n > 0 {
					inCh <- append([]byte{}, buf[:n]...)
				}
				if err != nil {
					return
				}
			}
		}()
	} else {
		// non-tty stdin: one message per block of lines, ended by a
		// blank line or by the end of the input
		go readMessages(os.Stdin, lines)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT)
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	call := func(req proto.Request) (proto.Reply, error) {
		req.Session = id
		r, _, err := c.Call(req)
		return r, err
	}
	busy := false
	if r, _, err := c.Call(proto.Request{Op: "session.list"}); err == nil {
		for _, s := range r.Sessions {
			if s.ID == id {
				busy = s.Busy
				u.pending = append(u.pending, s.Pending...)
			}
		}
	}
	refresh := func() {
		if !u.tty {
			return
		}
		if r, _, err := c.Call(proto.Request{Op: "session.list"}); err == nil {
			for _, s := range r.Sessions {
				if s.ID == id {
					u.bar.Model, u.bar.Window, u.bar.Cells, u.bar.MaxCells = s.Model, s.CtxWin, s.Cells, s.MaxCells
					u.bar.Elides, u.bar.Compacts, u.bar.Stalls = s.Elides, s.Compacts, s.Stalls
					u.bar.Dir = s.Cwd
					u.bar.Branch = gitBranch(s.Cwd)
					u.project, u.skills = s.Project, s.Skills
				}
			}
		}
		u.bar.Approve = ""
		if len(u.pending) > 0 {
			u.bar.Approve = u.pending[0].Class
		}
		u.drawBar()
	}
	defer u.endBar()
	refresh()
	pal := &palette{}
	undoPending := false
	prompt := func() {
		if pal.open {
			_, cols := termSize()
			pal.Draw(os.Stdout, cols)
			return
		}
		if ed != nil {
			if !busy {
				ed.Redraw()
			}
			return
		}
		if !busy && len(u.pending) == 0 {
			u.w("> ")
		}
	}
	// resume switches this prompt to another agent session.
	resume := func(newID string) bool {
		if err := startStream(newID); err != nil {
			u.dimLine(err.Error())
			return false
		}
		id = newID
		busy = false
		u.pending = nil
		u.think = time.Time{}
		u.adiff = nil
		u.calls = nil
		u.lastCall = ""
		if u.spin != nil {
			u.park()
		}
		u.md = md{}
		u.bar = barInfo{}
		refresh()
		u.dimLine("agent session " + id + "  (:help for commands)")
		return true
	}
	// buildCommands is what '/' offers: the commands agentCommand
	// knows, the session's skills, and the session tools.
	buildCommands := func() []item {
		submit := func(line string) {
			select {
			case lines <- line:
			default:
			}
		}
		items := []item{
			{":q", "leave (the session keeps running)", func() { submit(":q") }},
			{":kill", "end the session", func() { submit(":kill") }},
			{":help", "show commands", func() { submit(":help") }},
			{":compact", "summarize history", func() { submit(":compact") }},
			{":r", "last reasoning", func() { submit(":r") }},
			{"/sessions", "list and resume agent sessions", func() {
				list, err := sessionItems(c, "agent", func(sid, dir string) {
					pal.Close(os.Stdout)
					resume(sid)
				})
				if err != nil {
					u.dimLine(err.Error())
					return
				}
				pal.reset(list)
				_, cols := termSize()
				pal.Draw(os.Stdout, cols)
			}},
			{"/diff", "workspace changes this session", func() {
				ed.Suspend()
				u.w(workspaceDiff(id, cwd) + "\n")
			}},
			{"/undo", "restore the session snapshot", func() {
				if m := undoRefusal(busy); m != "" {
					u.dimLine(m)
					return
				}
				undoBox(u.out)
				undoPending = true
			}},
		}
		for _, sk := range u.skills {
			name := sk
			desc := ""
			if i := strings.Index(sk, ":"); i >= 0 {
				name, desc = strings.TrimSpace(sk[:i]), strings.TrimSpace(sk[i+1:])
			}
			items = append(items, item{"/" + name, desc, func() {
				ed.SetLine("use the " + name + " skill: ")
				ed.Redraw()
			}})
		}
		return items
	}
	u.dimLine("agent session " + id + "  (:help for commands)")
	if len(u.pending) > 0 {
		u.ask()
	}
	u.dimLine("type :help for commands")
	prompt()
	for {
		select {
		case <-tick.C:
			u.tick()
		case <-winch:
			u.drawBar()
		case <-sig:
			if busy {
				u.fresh()
				call(proto.Request{Op: "agent.cancel"})
			} else {
				if ed != nil {
					ed.Suspend()
				}
				u.w("\n")
				prompt()
			}
		case r, ok := <-events:
			if !ok {
				return fmt.Errorf("daemon connection lost")
			}
			if r.ID2 != id {
				continue
			}
			var d map[string]any
			json.Unmarshal(r.Data, &d)
			if ed != nil {
				ed.Suspend()
			}
			if pal.open {
				pal.Erase(os.Stdout)
			}
			if r.Event == "agent.turn_end" {
				busy = false
			}
			u.handle(r.Event, d)
			if r.Event == "session.exited" {
				u.dimLine("[session ended]")
				return nil
			}
			if r.Event == "agent.turn_end" || r.Event == "agent.approval" || r.Event == "agent.compact" {
				refresh()
			}
			prompt()
		case b, ok := <-inCh:
			if !ok {
				u.dimLine("[left session " + id + "]")
				return nil
			}
			if ed == nil {
				continue
			}
			if len(u.pending) > 0 {
				// an approval is answered by one keypress: y, n, a, and a
				// lone Esc denies it
				keys := b
				if len(keys) == 1 && keys[0] == 0x1b {
					keys = []byte("n")
				}
				for _, ch := range keys {
					if aid, dec, ok := u.answer(string(ch)); ok {
						if _, err := call(proto.Request{Op: "agent.approve", Approval: aid, Decision: dec}); err != nil {
							u.w("error: " + err.Error() + "\n")
						}
						refresh()
						break
					}
				}
				continue
			}
			if undoPending {
				for _, ch := range b {
					if ch != 'y' && ch != 'Y' && ch != 'n' && ch != 'N' {
						continue
					}
					undoPending = false
					if ch == 'n' || ch == 'N' {
						u.dimLine("not restored")
					} else if err := restoreSnapshot(id, cwd); err != nil {
						u.dimLine(err.Error())
					} else {
						u.dimLine("restored the session snapshot")
					}
					prompt()
					break
				}
				continue
			}
			if pal.open {
				done, chosen := pal.Key(b)
				if done {
					q := pal.q
					pal.Close(os.Stdout)
					if chosen != nil {
						chosen.Run()
					} else {
						ed.SetLine("/" + q)
					}
				}
				prompt()
				continue
			}
			for _, ev := range ed.Feed(b) {
				switch ev.Kind {
				case lineedit.EventSubmit:
					// the line loop below answers approvals and runs the
					// ':' commands and agent.send
					select {
					case lines <- ev.Line:
					default:
					}
				case lineedit.EventEsc:
					if busy {
						u.fresh()
						call(proto.Request{Op: "agent.cancel"})
					}
				case lineedit.EventQuit:
					u.dimLine("[left session " + id + "]")
					return nil
				case lineedit.EventSlash:
					ed.Suspend()
					pal.reset(buildCommands())
					_, cols := termSize()
					pal.Draw(os.Stdout, cols)
				case lineedit.EventInterrupt:
					// Ctrl-C already cleared the line
				case lineedit.EventExpand:
					// Ctrl-O: the full output of the last tool call
					ed.Suspend()
					orr, err := call(proto.Request{Op: "agent.tool_output"})
					if err != nil {
						u.dimLine(err.Error())
					} else {
						var m map[string]any
						json.Unmarshal(orr.Data, &m)
						if out := str(m, "out"); out != "" {
							u.fresh()
							u.w(dim + strings.TrimRight(out, "\n") + reset + "\n")
						}
					}
					prompt()
				}
			}
		case l, ok := <-lines:
			if !ok {
				fmt.Fprintf(os.Stderr, "\n[left session %s]\n", id)
				return nil
			}
			if len(u.pending) > 0 {
				aid, dec, ok := u.answer(l)
				if !ok {
					u.w("answer y, n or a: ")
					prompt()
					continue
				}
				if _, err := call(proto.Request{Op: "agent.approve", Approval: aid, Decision: dec}); err != nil {
					u.w("error: " + err.Error() + "\n")
				}
				refresh()
				continue
			}
			l = strings.TrimSpace(l)
			cmd, unknown := agentCommand(l)
			if unknown {
				u.w("unknown command " + l + "\n" + agentUsage + "\n")
				prompt()
				continue
			}
			if cmd != "" {
				l = cmd
			}
			switch {
			case isAnswer(l):
				u.w("no approval is pending; not sent\n")
				prompt()
			case l == "":
				prompt()
			case l == ":q":
				fmt.Fprintf(os.Stderr, "[left session %s]\n", id)
				return nil
			case l == ":kill":
				_, err := call(proto.Request{Op: "session.kill"})
				return err
			case l == ":help":
				if r, _, err := c.Call(proto.Request{Op: "session.list"}); err == nil {
					for _, s := range r.Sessions {
						if s.ID == id {
							u.project, u.skills = s.Project, s.Skills
						}
					}
				}
				u.w(agentUsage + "\n" + u.extras())
				prompt()
			case l == ":compact":
				if busy {
					u.w("a turn is running; wait or press Esc\n")
				} else if _, err := call(proto.Request{Op: "agent.compact"}); err != nil {
					u.w("error: " + err.Error() + "\n")
					prompt()
				} else {
					busy = true
				}
			case l == ":r":
				u.w(lastReasoning(call) + "\n")
				prompt()
			case strings.HasPrefix(l, "/model "):
				if name := strings.TrimSpace(strings.TrimPrefix(l, "/model ")); name != "" {
					if _, err := call(proto.Request{Op: "session.set_model", Model: name}); err != nil {
						u.w("error: " + err.Error() + "\n")
					}
				}
				prompt()
			case busy:
				u.w("a turn is running; wait or press Esc\n")
			default:
				expanded, err := expandAt(l, cwd)
				if err != nil {
					u.dimLine(err.Error())
					prompt()
					continue
				}
				if _, err := call(proto.Request{Op: "agent.send", Text: expanded}); err != nil {
					u.w("error: " + err.Error() + "\n")
					prompt()
				} else {
					busy = true
				}
			}
		}
	}
}

// readMessages reads piped stdin into out: a message is every line up to
// a blank line or the end of the input, so a multi-line prompt becomes
// one message instead of one per line. It closes out.
func readMessages(r io.Reader, out chan<- string) {
	defer close(out)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var buf []string
	flush := func() {
		if len(buf) > 0 {
			out <- strings.Join(buf, "\n")
			buf = nil
		}
	}
	for sc.Scan() {
		if l := sc.Text(); l == "" {
			flush()
		} else {
			buf = append(buf, l)
		}
	}
	flush()
}

// lastReasoning fetches the most recent reasoning text from the transcript.
func lastReasoning(call func(proto.Request) (proto.Reply, error)) string {
	r, err := call(proto.Request{Op: "agent.transcript", Since: 0})
	if err != nil {
		return "error: " + err.Error()
	}
	for i := len(r.Records) - 1; i >= 0; i-- {
		var m map[string]any
		if json.Unmarshal(r.Records[i], &m) == nil && m["kind"] == "reasoning" {
			if t := str(m, "text"); t != "" {
				return t
			}
		}
	}
	return "no reasoning recorded (show-reasoning off, or none yet)"
}

// extras describes the project instructions and skills for :help.
func (u *ui) extras() string {
	out := "project instructions: none\n"
	if u.project != "" {
		out = "project instructions: " + u.project + "\n"
	}
	if len(u.skills) > 0 {
		out += "skills:\n"
		for _, k := range u.skills {
			out += "  " + k + "\n"
		}
	}
	return out
}
