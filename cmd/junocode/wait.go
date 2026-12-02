// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// wait blocks until a session's current turn ends or an approval waits.
// It never starts, restarts or shuts down a daemon and never sends input:
// the socket is only dialled (passively, as the client's connectPassive)
// and the events come from the session transcript.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

// wait exit codes.
const (
	waitTurn     = 0
	waitApproval = 2
	waitDead     = 3
	waitTimeout  = 4
)

const waitUsage = `usage: junocode wait --root DIR SESSION [--timeout 4h]
block until the session's current turn ends or an approval is pending;
DIR is a state root (config/ run/ data/ state/ cache/, as junocode-mcp)
prints one line: turn_end reason=R steps=N/MAX writes=W age=Nm (0),
approval class=C summary=S (2), dead daemon not answering (3), timeout (4)`

// runWait is the wait subcommand; it returns the process exit code.
func runWait(args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", "", "state root holding config/ run/ data/ state/ cache/")
	timeout := fs.Duration("timeout", 4*time.Hour, "give up after this long")
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
	if *root == "" || len(pos) != 1 || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, waitUsage)
		return 1
	}
	line, code, err := waitLine(*root, pos[0], *timeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "junocode wait:", err)
		return 1
	}
	fmt.Println(line)
	return code
}

// rootDirs maps a state root onto the XDG dirs junocode-mcp exports.
func rootDirs(root string) store.Dirs {
	return store.Dirs{
		Runtime: filepath.Join(root, "run", "junocode"),
		Data:    filepath.Join(root, "data", "junocode"),
		Config:  filepath.Join(root, "config", "junocode"),
	}
}

// waitLine returns the one output line and the exit code for a wait.
func waitLine(root, session string, timeout time.Duration) (string, int, error) {
	dirs := rootDirs(root)
	id, err := resolveSession(dirs, session)
	if err != nil {
		return "", 0, err
	}
	max := loadMaxSteps(dirs)
	t := &tailer{path: filepath.Join(dirs.Session(id), "transcript.jsonl")}
	s := &waitState{}
	t.poll(s)
	if line, code, done := s.result(max); done {
		return line, code, nil
	}
	// nothing to report yet: the daemon must answer while we wait
	dead := make(chan struct{})
	stop := watchDaemon(dirs.Socket(), dead)
	defer stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	tm := time.NewTimer(timeout)
	defer tm.Stop()
	for {
		select {
		case <-dead:
			return "dead daemon not answering", waitDead, nil
		case <-tm.C:
			return "timeout", waitTimeout, nil
		case <-tick.C:
			t.poll(s)
			if line, code, done := s.result(max); done {
				return line, code, nil
			}
		}
	}
}

// resolveSession accepts a full id or an unambiguous prefix; an unknown
// name is kept (the session may be created while we wait).
func resolveSession(dirs store.Dirs, s string) (string, error) {
	if s == "" || len(s) > 64 || s == "." || s == ".." || strings.ContainsAny(s, "/\x00") {
		return "", fmt.Errorf("bad session %q", s)
	}
	if store.ValidID(s) {
		return s, nil
	}
	hit, n := "", 0
	ents, _ := os.ReadDir(dirs.Sessions())
	for _, e := range ents {
		if e.IsDir() && store.ValidID(e.Name()) && strings.HasPrefix(e.Name(), s) {
			hit, n = e.Name(), n+1
		}
	}
	if n == 1 {
		return hit, nil
	}
	if n > 1 {
		return "", fmt.Errorf("session %q: %d matches", s, n)
	}
	return s, nil
}

// loadMaxSteps is the config's max-steps, the agent default when absent.
func loadMaxSteps(dirs store.Dirs) int {
	cfg, err := store.LoadConfig(filepath.Join(dirs.Config, "config"))
	if err != nil || cfg.MaxSteps <= 0 {
		return 100
	}
	return cfg.MaxSteps
}

// watchDaemon dials the socket once and reports on dead when the daemon
// stops answering. It only ever dials: no op is sent, nothing is started.
func watchDaemon(sock string, dead chan<- struct{}) func() {
	c, err := proto.Dial(sock)
	if err != nil {
		close(dead)
		return func() {}
	}
	go func() {
		var r proto.Reply
		for {
			if _, err := c.Read(&r); err != nil {
				close(dead)
				return
			}
		}
	}()
	return func() { c.Close() }
}

// rec is one transcript record. The wait folding uses the first fields;
// the rest are what tail.go prints.
type rec struct {
	TS      int64           `json:"ts"`
	Kind    string          `json:"kind"`
	ID      string          `json:"id"`
	Class   string          `json:"class"`
	Summary string          `json:"summary"`
	Reason  string          `json:"reason"`
	Steps   int             `json:"steps"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
	// tail fields
	Text     string `json:"text"`
	Error    string `json:"error"`
	Decision string `json:"decision"`
	By       string `json:"by"`
	State    string `json:"state"`
	Sub      string `json:"sub"`
	OK       bool   `json:"ok"`
	MS       int64  `json:"ms"`
	// usage records
	Prompt          int `json:"prompt"`
	Completion      int `json:"completion"`
	Cached          int `json:"cached"`
	TotalPrompt     int `json:"total_prompt"`
	TotalCompletion int `json:"total_completion"`
	TotalCached     int `json:"total_cached"`
}

type turnEnd struct {
	Reason string
	Steps  int
	TS     int64
	Start  int64 // ts of the turn's user record
	Writes int
}

type appr struct {
	ID      string
	Class   string
	Summary string
}

// waitState folds transcript records into the current turn's outcome.
type waitState struct {
	first  int64
	active bool
	start  int64
	writes int
	end    *turnEnd
	pend   []appr
}

func (s *waitState) feed(r rec) {
	if s.first == 0 {
		s.first = r.TS
	}
	switch r.Kind {
	case "user":
		s.active, s.start, s.writes = true, r.TS, 0
		s.pend = nil
	case "turn_end":
		start := s.start
		if start == 0 {
			start = s.first
		}
		s.active = false
		s.end = &turnEnd{Reason: r.Reason, Steps: r.Steps, TS: r.TS, Start: start, Writes: s.writes}
		s.pend = nil
	case "tool_call":
		if s.active && isWriteCall(r.Name, r.Args) {
			s.writes++
		}
	case "approval":
		s.pend = append(s.pend, appr{ID: r.ID, Class: r.Class, Summary: r.Summary})
	case "decision":
		for i, a := range s.pend {
			if a.ID != "" && a.ID == r.ID {
				s.pend = append(s.pend[:i], s.pend[i+1:]...)
				break
			}
		}
	}
}

// result is the outcome once there is one; done is false while the turn
// still runs (keep tailing).
func (s *waitState) result(max int) (string, int, bool) {
	if n := len(s.pend); n > 0 {
		a := s.pend[n-1]
		return fmt.Sprintf("approval class=%s summary=%s", a.Class, flat(a.Summary)), waitApproval, true
	}
	if s.active || s.end == nil {
		return "", 0, false
	}
	age := (s.end.TS - s.end.Start) / 60000 // ts is ms
	if age < 0 {
		age = 0
	}
	return fmt.Sprintf("turn_end reason=%s steps=%d/%d writes=%d age=%dm",
		s.end.Reason, s.end.Steps, max, s.end.Writes, age), waitTurn, true
}

// isWriteCall reports whether a tool call changed a file (the write names
// and the shell redirections counted as writes).
func isWriteCall(name string, args json.RawMessage) bool {
	switch name {
	case "write", "edit", "write_file", "edit_file", "apply_patch":
		return true
	}
	a := string(args)
	return strings.Contains(a, "cat >") || (strings.Contains(a, "<<") && strings.Contains(a, ">"))
}

func flat(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// tailer feeds a transcript to a waitState as it grows.
type tailer struct {
	path string
	off  int64
	buf  []byte
}

func (t *tailer) poll(s *waitState) {
	t.pollTo(s.feed, func() { *s = waitState{} })
}

// pollTo feeds every record appended since the last poll to f. A file that
// shrank was replaced: reset (when set) clears the sink first and the file
// is then read again from the top.
func (t *tailer) pollTo(f func(rec), reset func()) {
	file, err := os.Open(t.path)
	if err != nil {
		return // not created yet
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	if st.Size() < t.off { // replaced: scan from the top
		*t = tailer{path: t.path}
		if reset != nil {
			reset()
		}
	}
	if st.Size() == t.off {
		return
	}
	if _, err := file.Seek(t.off, io.SeekStart); err != nil {
		return
	}
	b, err := io.ReadAll(file)
	if err != nil {
		return
	}
	t.off += int64(len(b))
	t.buf = append(t.buf, b...)
	i := 0
	for i < len(t.buf) {
		j := bytes.IndexByte(t.buf[i:], '\n')
		if j < 0 {
			break
		}
		line := t.buf[i : i+j]
		i += j + 1
		var r rec
		if json.Unmarshal(line, &r) == nil && r.Kind != "" {
			f(r)
		}
	}
	t.buf = t.buf[i:]
}
