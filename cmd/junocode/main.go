// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Command junocode is the terminal client: the agent chat comes first
// (no args, -C DIR, SESSION), the smart shell is behind `junocode shell`.
// The daemon is junocoded; the bin/juno-shell compatibility symlink
// (kept for one release) opens the smart shell, which only changes argv[0].
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/JunoVM/junocode/internal/lineedit"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/shell"
	"github.com/JunoVM/junocode/internal/store"
)

const usage = `usage: junocode [-C DIR] [SESSION]     agent chat in DIR (default: here), or resume SESSION
       junocode shell [-C DIR] [-policy FILE]   smart shell session in DIR, attached
       junocode attach ID                 attach to a session
       junocode list                      list sessions
       junocode kill [-purge] ID          end a session (-purge: forget a finished one)
       junocode wait --root DIR SESSION [--timeout 4h]   block until the turn ends or an approval waits
       junocode tail [-f] [-n N] NAME|ROOT [SESSION]  print transcript entries, one line each (-f: follow until the session ends)
       junocode index [--rebuild] [DIR]   build or refresh the recall index of DIR
       junocode recall [-k N] QUERY       search that index from here
       junocode integrate opencode [--project DIR] [--bin DIR] [--remove] [--dry-run]   install the opencode integration
keys:  Ctrl-] d  detach     Ctrl-] ?  toggle chat mode     Ctrl-] Ctrl-]  send Ctrl-]
       Esc cancel the ask   Ctrl-C clear the line   Ctrl-D leave   Ctrl-O last output
       Tab complete   ?QUESTION asks the model (its recent output becomes context)
commands: :q leave   :kill end the session   :help this help   :compact short history   :r last reasoning`

// shellBanner greets the smart shell: how to talk to it.
const shellBanner = "?question asks the agent · Ctrl-] ? opens it · exit leaves"

func main() {
	prog := filepath.Base(os.Args[0])
	args := os.Args[1:]
	// wait and tail are read-only and report their own exit code
	switch cmd, rest := dispatch(prog, args); cmd {
	case "wait":
		os.Exit(runWait(rest))
	case "tail":
		os.Exit(runTail(rest))
	case "integrate":
		os.Exit(runIntegrate(rest))
	}
	if err := runAs(prog, args); err != nil {
		fmt.Fprintln(os.Stderr, prog+":", err)
		os.Exit(1)
	}
}

// dispatch maps an invocation to its subcommand and the rest of its
// args. The program name picks the default: junocode chats with an
// agent, the juno-shell symlink opens the smart shell.
func dispatch(prog string, args []string) (string, []string) {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		return "help", nil
	}
	cmd := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "":
		if prog == "juno-shell" {
			return "shell", args // no args or flags: the smart shell, as before
		}
		return "agent", args
	case "new": // pre-rename spelling of shell
		return "shell", args
	case "agent", "shell", "attach", "list", "kill", "wait", "tail", "index", "recall", "integrate", "help":
		return cmd, args
	default:
		return "agent", append([]string{cmd}, args...) // junocode SESSION
	}
}

// runAs runs one invocation; prog is argv[0]'s base name.
func runAs(prog string, args []string) error {
	cmd, args := dispatch(prog, args)
	switch cmd {
	case "agent":
		return runAgent(args)
	case "shell":
		return runShell(args)
	case "attach":
		if len(args) != 1 {
			return fmt.Errorf(usage)
		}
		c, err := connect()
		if err != nil {
			return err
		}
		id, err := resolve(c, args[0])
		if err != nil {
			return err
		}
		defer fmt.Fprintf(os.Stderr, "[detached from %s]\n", id)
		return attach(c, id)
	case "list":
		c, err := connectPassive()
		if errors.Is(err, errNoDaemon) {
			fmt.Println("no daemon running")
			return nil
		}
		if err != nil {
			return err
		}
		r, _, err := c.Call(proto.Request{Op: "session.list"})
		if err != nil {
			return err
		}
		for _, s := range r.Sessions {
			fmt.Println(listLine(s))
		}
		return nil
	case "kill":
		fs := flag.NewFlagSet("kill", flag.ExitOnError)
		purge := fs.Bool("purge", false, "forget a finished session")
		fs.Parse(args)
		if fs.NArg() != 1 {
			return fmt.Errorf(usage)
		}
		c, err := connect()
		if err != nil {
			return err
		}
		id, err := resolve(c, fs.Arg(0))
		if err != nil {
			return err
		}
		_, _, err = c.Call(proto.Request{Op: "session.kill", Session: id, Purge: *purge})
		return err
	case "index":
		return runIndex(args)
	case "recall":
		return runRecall(args)
	case "help":
		fmt.Println(usage)
		return nil
	}
	return fmt.Errorf(usage)
}

// run is runAs as junocode (tests).
func run(args []string) error { return runAs("junocode", args) }

// runShell starts a session and attaches: the smart shell by default,
// an agent session with -kind agent (the old `new` flags).
func runShell(args []string) error {
	fs := flag.NewFlagSet("shell", flag.ExitOnError)
	kind := fs.String("kind", "shell", "session kind: agent or shell")
	dir := fs.String("C", "", "start directory")
	cwdFlag := fs.String("cwd", "", "start directory (same as -C)")
	policy := fs.String("policy", "", "policy file (absolute path)")
	fs.Parse(args)
	if *kind != "shell" && *kind != "agent" {
		return fmt.Errorf("kind must be agent or shell")
	}
	cwd := *dir
	if cwd == "" {
		cwd = *cwdFlag
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	cwd, _ = filepath.Abs(cwd)
	c, err := connect()
	if err != nil {
		return err
	}
	rows, cols := winsize(0)
	env := map[string]string{"TERM": os.Getenv("TERM"), "COLORTERM": os.Getenv("COLORTERM"), "LANG": os.Getenv("LANG")}
	r, _, err := c.Call(proto.Request{Op: "session.create", Kind: *kind, Cwd: cwd, Policy: *policy,
		Env: env, Rows: rows, Cols: cols})
	if err != nil {
		return err
	}
	id := r.Session.ID
	go takeSnapshot(id, cwd)
	defer fmt.Fprintf(os.Stderr, "[detached from %s]\n", id)
	if *kind == "agent" {
		c.Close()
		return runAgent([]string{id})
	}
	return attach(c, id)
}

// listLine is one row of `junocode list`: id, state, prompt, directory
// and the session's cells.
func listLine(s proto.Info) string {
	line := fmt.Sprintf("%s  %-8s  %-8s  %s", s.ID, s.State, s.Prompt, s.Dir)
	if s.LastActive > 0 {
		line += "  " + ago(s.LastActive)
	}
	if len(s.CellNames) > 0 {
		line += "  " + strings.Join(s.CellNames, " ")
	}
	return line
}

// ago renders a unix time as an age such as "5m ago".
func ago(unix int64) string {
	d := time.Since(time.Unix(unix, 0)).Round(time.Second)
	if d < 0 {
		d = 0
	}
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds ago", int(d.Seconds()))
}

func resolve(c *proto.Client, prefix string) (string, error) {
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil {
		return "", err
	}
	var hit []string
	for _, s := range r.Sessions {
		if strings.HasPrefix(s.ID, prefix) {
			hit = append(hit, s.ID)
		}
	}
	if len(hit) != 1 {
		return "", fmt.Errorf("session %q: %d matches", prefix, len(hit))
	}
	return hit[0], nil
}

// findDaemonBin locates the junocoded binary.
func findDaemonBin() string {
	bin := os.Getenv("JUNOCODE_BIN")
	if bin == "" {
		if exe, e := os.Executable(); e == nil {
			bin = filepath.Join(filepath.Dir(exe), "junocoded")
		}
		if _, e := os.Stat(bin); e != nil {
			bin, _ = exec.LookPath("junocoded")
		}
	}
	return bin
}

var errNoDaemon = errors.New("no daemon running")

// connectPassive only dials: no build check, no shutdown, no autostart. For
// read-only commands.
func connectPassive() (*proto.Client, error) {
	dirs, err := store.DefaultDirs()
	if err != nil {
		return nil, err
	}
	c, err := proto.Dial(dirs.Socket())
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil, errNoDaemon
	}
	return c, err
}

// connect dials the daemon, starting it when nobody answers. A daemon from
// another build is asked to exit when it has no running sessions.
func connect() (*proto.Client, error) {
	dirs, err := store.DefaultDirs()
	if err != nil {
		return nil, err
	}
	bin := findDaemonBin()
	c, err := proto.Dial(dirs.Socket())
	if err == nil && bin != "" && os.Getenv("JUNOCODE_NO_AUTOSTART") == "" {
		if want := proto.ExeBuild(bin); want != "" && c.Build != "" && c.Build != want {
			if _, _, e := c.Call(proto.Request{Op: "daemon.shutdown"}); e != nil {
				fmt.Fprintln(os.Stderr, "junocode: daemon is from another build and has running sessions; keeping it")
				return c, nil
			}
			fmt.Fprintln(os.Stderr, "junocode: daemon is from another build; restarting it")
			c.Close()
			for i := 0; i < 100; i++ {
				if _, e := os.Stat(dirs.Socket()); e != nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			c, err = nil, os.ErrNotExist
		}
	}
	if err == nil || os.Getenv("JUNOCODE_NO_AUTOSTART") != "" {
		return c, err
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		os.Remove(dirs.Socket()) // stale socket, nobody listens
	}
	if bin == "" {
		return nil, fmt.Errorf("daemon not running and junocoded not found: %w", err)
	}
	d := exec.Command(bin, "-autostart")
	d.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var errb bytes.Buffer
	d.Stderr = &errb
	if err := d.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { d.Wait(); close(exited) }()
	for i := 0; i < 50; i++ {
		select {
		case <-exited:
			// another shell may have won the race to start it
			if c, e := proto.Dial(dirs.Socket()); e == nil {
				return c, nil
			}
			return nil, fmt.Errorf("daemon did not come up: %s", strings.TrimSpace(errb.String()))
		case <-time.After(100 * time.Millisecond):
		}
		if c, err := proto.Dial(dirs.Socket()); err == nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("daemon did not come up: %s", strings.TrimSpace(errb.String()))
}

func winsize(fd int) (int, int) {
	var ws struct{ row, col, xpixel, ypixel uint16 }
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	return int(ws.row), int(ws.col)
}

// attach runs the prompt on a session's pty: lines the user types are run
// in the cell, `?` lines go to the agent, and while a command or a
// full-screen program owns the terminal the keys pass through untouched.
func attach(c *proto.Client, id string) error {
	rows, cols := winsize(0)
	restore, err := lineedit.MakeRaw(0)
	if err != nil {
		return fmt.Errorf("standard input is not a terminal")
	}
	lineedit.RestoreOnSignals(restore)
	defer restore()

	r, files, err := c.Call(proto.Request{Op: "session.attach", Session: id, Rows: rows, Cols: cols})
	if err != nil {
		return err
	}
	if len(files) != 1 {
		return fmt.Errorf("no pty fd")
	}
	var info proto.Info
	if r.Session != nil {
		info = *r.Session
	}
	data, err := net.FileConn(files[0])
	files[0].Close()
	if err != nil {
		return fmt.Errorf("net.FileConn: %w", err)
	}
	defer data.Close()

	if info.Kind == "shell" { // the smart shell greets how to talk to it
		fmt.Fprintln(os.Stdout, shellBanner)
	}

	// answers to the control requests (session.chat, session.detach)
	go func() {
		for {
			var x proto.Reply
			if _, err := c.Read(&x); err != nil {
				return
			}
		}
	}()

	// tell the daemon about terminal resizes
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			row, col := winsize(0)
			c2, err := connect()
			if err == nil {
				c2.Call(proto.Request{Op: "session.resize", Session: id, Rows: row, Cols: col})
				c2.Close()
			}
		}
	}()

	// ---- front-end state: only the main loop below touches it ----
	tr := shell.NewTracker(2000)
	workspace := info.Dir
	if workspace == "" {
		workspace, _ = os.Getwd()
	}
	hist := lineedit.LoadHistory(workspace)
	comp := &completer{
		cwd: func() string {
			if wd := tr.State().Cwd; wd != "" {
				return wd
			}
			return workspace
		},
		skills: func() []string { return nil }, // shell sessions load no skills
	}
	ed := lineedit.New(lineedit.Config{
		Out:      os.Stdout,
		Prompt:   func() string { return "> " },
		Complete: comp.complete,
		History:  hist,
	})

	type inMsg struct {
		acts []shell.Action
		b    []byte
	}
	type askMsg struct {
		kind    int // askDelta, askDone, askErr
		text    string
		command string
		err     error
	}
	const (
		askDelta = iota
		askDone
		askErr
	)
	inCh := make(chan inMsg, 64)
	outCh := make(chan []byte, 64)
	askCh := make(chan askMsg, 16)
	detached := make(chan struct{})
	var detachOnce sync.Once
	closeDetached := func() { detachOnce.Do(func() { close(detached) }) }
	over := make(chan struct{})

	// stdin: the Ctrl-] prefix filter runs here, the main loop routes
	go func() {
		var kf shell.KeyFilter
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				rest, acts := kf.Filter(buf[:n])
				m := inMsg{acts: acts, b: append([]byte{}, rest...)}
				select {
				case inCh <- m:
				case <-detached:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// the cell's output: handed to the main loop, which draws it. A
	// session switch starts a new reader; the stale one exits silently.
	var readerGen atomic.Int64
	startReader := func(nc net.Conn, gen int64) {
		go func() {
			buf := make([]byte, 32<<10)
			for {
				n, err := nc.Read(buf)
				if n > 0 {
					chunk := append([]byte{}, buf[:n]...)
					select {
					case outCh <- chunk:
					case <-detached:
						return
					}
				}
				if err != nil {
					if readerGen.Load() == gen {
						close(over)
					}
					return
				}
			}
		}()
	}
	startReader(data, readerGen.Add(1))

	// one ask runs at a time on its own connection (a streaming op is the
	// last one of its connection)
	var (
		askC        *proto.Client
		askRunning  bool
		askCancel   bool
		askSawDelta bool
	)
	startAsk := func(text string) {
		ac, err := connect()
		if err != nil {
			fmt.Fprint(os.Stderr, "\x1b[2m"+err.Error()+"\x1b[0m\n")
			ed.Redraw()
			return
		}
		askC = ac
		askRunning, askCancel, askSawDelta = true, false, false
		go func() {
			rid, err := ac.Send(proto.Request{Op: "ask", Session: id, Text: text})
			if err != nil {
				askCh <- askMsg{kind: askErr, err: err}
				return
			}
			for {
				var rr proto.Reply
				if _, err := ac.Read(&rr); err != nil {
					askCh <- askMsg{kind: askErr, err: err}
					return
				}
				if rr.ID != 0 && rr.ID != rid {
					continue
				}
				if rr.Err != nil {
					askCh <- askMsg{kind: askErr, err: rr.Err}
					return
				}
				switch rr.Event {
				case "ask.delta":
					askCh <- askMsg{kind: askDelta, text: rr.Text}
				case "ask.done":
					askCh <- askMsg{kind: askDone, text: rr.Text, command: rr.Command}
					return
				}
			}
		}()
	}

	var (
		busy   = info.Busy
		chatOn bool
	)
	// recent keeps the last output of submitted commands, capped, as the
	// context `?` lines are answered with (the daemon's ask op carries its
	// own copy; this one feeds Ctrl-O).
	var (
		recent []string
		capBuf bytes.Buffer
	)
	const (
		recentLines = 200
		recentBytes = 64 << 10
	)
	flushRecent := func() {
		lines := strings.Split(strings.TrimRight(capBuf.String(), "\r\n"), "\n")
		if len(lines) > recentLines {
			lines = lines[len(lines)-recentLines:]
		}
		for len(lines) > 1 && len(strings.Join(lines, "\n")) > recentBytes {
			lines = lines[1:]
		}
		recent = lines
		capBuf.Reset()
	}

	editMode := func() bool {
		st := tr.State()
		return !busy && !askRunning && st.Prompt == shell.PromptInput && !st.Alt
	}
	leave := func() error {
		c.Send(proto.Request{Op: "session.detach", Session: id})
		data.Close()
		closeDetached()
		return nil
	}

	// switchTo attaches this prompt to another session (the palette's
	// /sessions).
	switchTo := func(newID string) error {
		r2, files2, err := c.Call(proto.Request{Op: "session.attach", Session: newID, Rows: rows, Cols: cols})
		if err != nil {
			return err
		}
		if len(files2) != 1 {
			return fmt.Errorf("no pty fd")
		}
		nc, err := net.FileConn(files2[0])
		files2[0].Close()
		if err != nil {
			return fmt.Errorf("net.FileConn: %w", err)
		}
		if askRunning {
			askCancel = true
			askRunning = false
			askC.Close()
		}
		gen := readerGen.Add(1)
		old := data
		data = nc
		old.Close()
		startReader(nc, gen)
		tr = shell.NewTracker(2000)
		id = newID
		var info proto.Info
		if r2.Session != nil {
			info = *r2.Session
		}
		busy = info.Busy
		chatOn = false
		recent = nil
		capBuf.Reset()
		workspace = info.Dir
		if workspace == "" {
			workspace, _ = os.Getwd()
		}
		hist = lineedit.LoadHistory(workspace)
		ed = lineedit.New(lineedit.Config{
			Out:      os.Stdout,
			Prompt:   func() string { return "> " },
			Complete: comp.complete,
			History:  hist,
		})
		return nil
	}

	pal := newPalette(os.Stdout, nil)
	undoPending := false
	// buildCommands is what '/' offers at an empty prompt.
	buildCommands := func() []paletteItem {
		return []paletteItem{
			{"/sessions", "list and resume sessions", func() {
				list, err := sessionItems(c, "shell", func(sid, _ string) {
					pal.close()
					if err := switchTo(sid); err != nil {
						fmt.Fprint(os.Stderr, "\x1b[2m"+err.Error()+"\x1b[0m\n")
						return
					}
					fmt.Fprint(os.Stderr, "\x1b[2m[switched to "+sid+"]\x1b[0m\n")
				})
				if err != nil {
					fmt.Fprint(os.Stderr, "\x1b[2m"+err.Error()+"\x1b[0m\n")
					return
				}
				pal.replace(list)
			}},
			{"/diff", "workspace changes this session", func() {
				os.Stdout.Write([]byte(workspaceDiff(id, workspace) + "\n"))
			}},
			{"/undo", "restore the session snapshot", func() {
				if r := undoRefusal(busy); r != "" {
					fmt.Fprint(os.Stderr, "\x1b[2m"+r+"\x1b[0m\n")
					return
				}
				undoBox(os.Stdout)
				undoPending = true
			}},
		}
	}

	// handle one editor event; returns non-nil to leave the session
	handle := func(ev lineedit.Event) error {
		switch ev.Kind {
		case lineedit.EventSubmit:
			line := ev.Line
			if line == "" {
				ed.Redraw()
				return nil
			}
			if askRunning {
				fmt.Fprint(os.Stderr, "\x1b[2man answer is in flight (Esc cancels)\x1b[0m\n")
				ed.SetLine(line)
				ed.Redraw()
				return nil
			}
			if chatOn || strings.HasPrefix(line, "?") {
				text := strings.TrimLeft(strings.TrimPrefix(line, "?"), " ")
				expanded, err := expandAt(text, comp.cwd())
				if err != nil {
					fmt.Fprint(os.Stderr, "\x1b[2m"+err.Error()+"\x1b[0m\n")
					ed.SetLine(line)
					ed.Redraw()
					return nil
				}
				startAsk(expanded)
				return nil
			}
			// a plain line runs in the cell: hand it to bash as one or
			// more lines (a multi-line input arrives as PS2 continuations)
			busy = true
			capBuf.Reset()
			var b strings.Builder
			for _, seg := range strings.Split(line, "\n") {
				b.WriteString(seg)
				b.WriteString("\r")
			}
			data.Write([]byte(b.String()))
		case lineedit.EventEsc:
			if askRunning {
				askCancel = true
				askRunning = false
				askC.Close()
				fmt.Fprint(os.Stderr, "\x1b[2m[ask cancelled]\x1b[0m\n")
				ed.Redraw()
			}
		case lineedit.EventQuit:
			return leave()
		case lineedit.EventSlash:
			ed.Suspend()
			pal.replace(buildCommands())
		case lineedit.EventInterrupt:
			// Ctrl-C already cleared the line
		case lineedit.EventExpand:
			if len(recent) > 0 {
				ed.Suspend()
				os.Stdout.Write([]byte("\n" + strings.Join(recent, "\n") + "\n"))
				if editMode() {
					ed.Redraw()
				}
			}
		}
		return nil
	}

	for {
		select {
		case m := <-inCh:
			for _, a := range m.acts {
				switch a {
				case shell.ActDetach:
					return leave()
				case shell.ActChat:
					chatOn = !chatOn
					if c2, err := connect(); err == nil {
						c2.Call(proto.Request{Op: "session.chat", Session: id})
						c2.Close()
					}
				}
			}
			if len(m.b) == 0 {
				continue
			}
			if undoPending {
				for _, ch := range m.b {
					if ch != 'y' && ch != 'Y' && ch != 'n' && ch != 'N' {
						continue
					}
					undoPending = false
					if ch == 'n' || ch == 'N' {
						fmt.Fprint(os.Stderr, "\x1b[2mnot restored\x1b[0m\n")
					} else if err := restoreSnapshot(id, workspace); err != nil {
						fmt.Fprint(os.Stderr, "\x1b[2m"+err.Error()+"\x1b[0m\n")
					} else {
						fmt.Fprint(os.Stderr, "\x1b[2mrestored the session snapshot\x1b[0m\n")
					}
					if editMode() {
						ed.Redraw()
					}
					break
				}
				continue
			}
			if pal.open {
				switch pal.feed(m.b) {
				case palEnter:
					if it, ok := pal.chosen(); ok {
						pal.close()
						it.Run()
					}
					if !pal.open && editMode() {
						ed.Redraw()
					}
				case palCancel:
					q := pal.q
					pal.close()
					ed.SetLine("/" + q)
					if editMode() {
						ed.Redraw()
					}
				case palNone:
				}
				continue
			}
			if editMode() {
				for _, ev := range ed.Feed(m.b) {
					if err := handle(ev); err != nil {
						return err
					}
				}
			} else {
				data.Write(m.b)
			}
		case chunk := <-outCh:
			if pal.open {
				pal.erase()
			}
			ed.Suspend()
			os.Stdout.Write(chunk)
			if busy {
				capBuf.Write(chunk)
			}
			marks := tr.Feed(chunk)
			for _, mk := range marks {
				if mk.Kind == 'D' && busy {
					busy = false
					flushRecent()
				}
			}
			if pal.open {
				pal.draw()
			} else if editMode() {
				ed.Redraw()
			}
		case am := <-askCh:
			switch am.kind {
			case askDelta:
				if !askRunning {
					continue
				}
				askSawDelta = true
				ed.Suspend()
				os.Stdout.Write([]byte(am.text))
			case askDone:
				if !askRunning {
					continue
				}
				ed.Suspend()
				if !askSawDelta {
					os.Stdout.Write([]byte(am.text))
				}
				os.Stdout.Write([]byte("\n"))
				askRunning, askSawDelta = false, false
				askC = nil
				if am.command != "" {
					ed.SetLine(am.command)
				}
				ed.Redraw()
			case askErr:
				if askCancel {
					askCancel = false
					continue
				}
				askRunning, askSawDelta = false, false
				askC = nil
				fmt.Fprint(os.Stderr, "\x1b[2m"+am.err.Error()+"\x1b[0m\n")
				ed.Redraw()
			}
		case <-over:
			// the cell's pty is gone
			closeDetached()
			return nil
		}
	}
}
