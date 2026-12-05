// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// Status is computed from the transcript, as
// cmd/junocode/wait.go tails it. The daemon is only ever dialled to learn
// that it answers: status and list never start or restart one.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

// Status is one session's state as the tools report it.
type Status struct {
	Session  string       `json:"session"`
	State    string       `json:"state"` // running, idle, approval, dead
	TurnEnd  string       `json:"turn_end,omitempty"`
	Steps    int          `json:"steps,omitempty"`
	MaxSteps int          `json:"max_steps,omitempty"`
	Calls    int          `json:"calls,omitempty"`
	Writes   int          `json:"writes,omitempty"`
	Reads    int          `json:"reads,omitempty"`
	Minutes  *float64     `json:"minutes_to_first_write,omitempty"`
	Spent    int          `json:"tokens,omitempty"`
	Cost     float64      `json:"cost,omitempty"`
	Tokens   *tokenTotals `json:"tokens_detail,omitempty"`
	Pending  *pendingApr  `json:"pending_approval,omitempty"`
	Files    []string     `json:"files_written,omitempty"`
	Model    string       `json:"model,omitempty"`
}

// tokenTotals is the last usage record's session totals.
type tokenTotals struct {
	Prompt        int `json:"prompt"`
	Completion    int `json:"completion"`
	Cached        int `json:"cached,omitempty"`
	CacheCreation int `json:"cache_creation,omitempty"`
	Reasoning     int `json:"reasoning,omitempty"`
}

// pendingApr is the approval waiting for an answer.
type pendingApr struct {
	ID      string `json:"id"`
	Class   string `json:"class"`
	Summary string `json:"summary,omitempty"`
}

// rec is one transcript record: the fields the status folds (wait.go's rec
// plus the usage fields).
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
	// usage records
	Spent           int     `json:"spent"`
	Cost            float64 `json:"cost"`
	TotalPrompt     int     `json:"total_prompt"`
	TotalCompletion int     `json:"total_completion"`
	TotalCached     int     `json:"total_cached"`
	CacheCreation   int     `json:"cache_creation"`
	ReasoningTok    int     `json:"reasoning"`
}

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

// writeNames and readNames are the tool names counted as writes.
var (
	writeNames = map[string]bool{"write": true, "edit": true, "write_file": true, "edit_file": true, "apply_patch": true}
	readNames  = map[string]bool{"read": true, "read_file": true}
	readArgs   = []string{"grep", "sed -n", "cat ", "head", "ls"}
)

// statusState folds transcript records into the current status. It is the
// waitState folding, kept for the whole session instead of one turn.
type statusState struct {
	first  int64 // ts of the first record
	lastTS int64
	active bool
	start  int64 // ts of the turn's user record
	writes int
	calls  int
	reads  int
	firstW int64 // ts of the first write
	ends   int
	reason string
	steps  int
	spent  int
	cost   float64
	tok    *tokenTotals
	pend   map[string]*pendingApr
	files  map[string]bool
}

func newStatusState() *statusState {
	return &statusState{pend: map[string]*pendingApr{}, files: map[string]bool{}}
}

// feed folds one transcript record.
func (s *statusState) feed(r rec) {
	if r.TS > s.lastTS {
		s.lastTS = r.TS
	}
	if s.first == 0 {
		s.first = r.TS
	}
	switch r.Kind {
	case "user":
		s.active, s.start, s.writes = true, r.TS, 0
		s.pend = map[string]*pendingApr{}
	case "turn_end":
		if s.start == 0 {
			s.start = s.first
		}
		s.active = false
		s.ends++
		s.reason, s.steps = r.Reason, r.Steps
		s.pend = map[string]*pendingApr{}
	case "tool_call":
		if !s.active {
			break
		}
		s.calls++
		a := argText(r.Args)
		switch {
		case writeNames[r.Name] || strings.Contains(a, "cat >") || (strings.Contains(a, "<<") && strings.Contains(a, ">")):
			s.writes++
			if s.firstW == 0 {
				s.firstW = r.TS
			}
			var p struct {
				FilePath string `json:"filePath"`
				Path     string `json:"path"`
			}
			json.Unmarshal(r.Args, &p)
			if f := p.FilePath; f != "" {
				s.files[f] = true
			} else if f := p.Path; f != "" {
				s.files[f] = true
			}
		case readNames[r.Name] || containsAny(a, readArgs):
			s.reads++
		}
	case "approval":
		s.pend[r.ID] = &pendingApr{ID: r.ID, Class: r.Class, Summary: flat(r.Summary)}
	case "decision":
		delete(s.pend, r.ID)
	case "usage":
		s.spent = r.Spent
		if r.Cost > 0 {
			s.cost = r.Cost
		}
		s.tok = &tokenTotals{Prompt: r.TotalPrompt, Completion: r.TotalCompletion,
			Cached: r.TotalCached, CacheCreation: r.CacheCreation, Reasoning: r.ReasoningTok}
	}
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// argText is a call's arguments as plain text: json.Marshal escapes <, >
// and &, which would hide the shell redirections counted as writes.
func argText(args json.RawMessage) string {
	var v any
	if json.Unmarshal(args, &v) != nil {
		return string(args)
	}
	if m, ok := v.(map[string]any); ok {
		if s, ok := m["command"].(string); ok {
			return s
		}
		if s, ok := m["filePath"].(string); ok {
			return s
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// complete fills the derived fields; alive says whether the daemon answers.
func (s *statusState) complete(id string, alive bool, max int) *Status {
	st := &Status{Session: id, Calls: s.calls, Writes: s.writes, Reads: s.reads,
		Spent: s.spent, Cost: s.cost, Tokens: s.tok, MaxSteps: max}
	if s.reason != "" {
		st.TurnEnd = s.reason
		st.Steps = s.steps
	}
	if s.firstW > 0 && s.first > 0 {
		m := float64(s.firstW-s.first) / 60000.0
		st.Minutes = &m
	}
	if n := len(s.pend); n > 0 {
		// the last approval recorded is the one waiting
		ids := make([]string, 0, n)
		for k := range s.pend {
			ids = append(ids, k)
		}
		sort.Strings(ids)
		st.Pending = s.pend[ids[len(ids)-1]]
		st.State = "approval"
	} else if !alive && (s.active || s.ends == 0) {
		st.State = "dead" // mid-turn and nobody answers
	} else if s.active {
		st.State = "running"
	} else {
		st.State = "idle"
	}
	fs := make([]string, 0, len(s.files))
	for f := range s.files {
		fs = append(fs, f)
	}
	sort.Strings(fs)
	st.Files = fs
	return st
}

// daemonAlive dials the socket once: true when something answers the hello.
// It never sends an op, so it cannot start or restart anything.
func daemonAlive(d store.Dirs) bool {
	c, err := proto.Dial(d.Socket())
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// loadMaxSteps is the config's max-steps, the agent default when absent.
func loadMaxSteps(d store.Dirs) int {
	cfg, err := store.LoadConfig(filepath.Join(d.Config, "config"))
	if err != nil || cfg.MaxSteps <= 0 {
		return 100
	}
	return cfg.MaxSteps
}

// sessionStatus computes one session's status from its transcript.
func sessionStatus(d store.Dirs, id string, alive bool) (*Status, error) {
	b, err := os.ReadFile(filepath.Join(d.Session(id), "transcript.jsonl"))
	if err != nil {
		return nil, err
	}
	s := newStatusState()
	for _, line := range strings.Split(string(b), "\n") {
		var r rec
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind != "" {
			s.feed(r)
		}
	}
	return s.complete(id, alive, loadMaxSteps(d)), nil
}

// sessRow is one session of an instance.
type sessRow struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Busy  bool   `json:"busy,omitempty"`
	Model string `json:"model,omitempty"`
}

// instanceRow is one instance of junocode_list.
type instanceRow struct {
	Name      string    `json:"name"`
	Workspace string    `json:"workspace,omitempty"`
	Sessions  []sessRow `json:"sessions"`
}

// instanceRows lists every known instance with its sessions' state,
// read-only: the daemon is dialled, never started.
func instanceRows() ([]instanceRow, error) {
	ents, err := os.ReadDir(runsDir())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var out []instanceRow
	for _, e := range sortedNames(ents) {
		root, err := instancePath(e)
		if err != nil {
			continue
		}
		in, err := loadInstance(root)
		if err != nil {
			continue // not an instance root
		}
		out = append(out, instanceRow{Name: in.Name, Workspace: in.Workspace,
			Sessions: sessionsOf(root, in)})
	}
	// state roots spawned by path live outside the runs dir
	for _, root := range pathRoots() {
		if !looksLikeRoot(root) {
			continue
		}
		row := instanceRow{Name: root}
		in, _ := loadInstance(root)
		if in != nil {
			row.Workspace = in.Workspace
		}
		row.Sessions = sessionsOf(root, in)
		out = append(out, row)
	}
	return out, nil
}

// rootsFile records the state roots junocode_spawn was given by path, one
// absolute path per line.
func rootsFile() string {
	st := os.Getenv("XDG_STATE_HOME")
	if st == "" {
		st = filepath.Join(os.Getenv("HOME"), ".local", "state")
	}
	return filepath.Join(st, "junocode", "mcp-roots")
}

// pathRoots is the recorded path roots, in the order they were first spawned.
func pathRoots() []string {
	b, err := os.ReadFile(rootsFile())
	if err != nil {
		return nil
	}
	var out []string
	for _, ln := range strings.Split(string(b), "\n") {
		if ln = strings.TrimSpace(ln); filepath.IsAbs(ln) {
			out = append(out, ln)
		}
	}
	return out
}

// recordPathRoot adds root to the recorded path roots once.
func recordPathRoot(root string) error {
	for _, r := range pathRoots() {
		if r == root {
			return nil
		}
	}
	f := rootsFile()
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return err
	}
	fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(fh, root)
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	return err
}

// sessionsOf lists an instance's sessions, newest last, from the store and
// the daemon when it answers (a dead daemon keeps the store's state).
func sessionsOf(root string, in *Instance) []sessRow {
	d := dirs(root)
	alive := daemonAlive(d)
	var out []sessRow
	seen := map[string]bool{}
	if c, err := proto.Dial(d.Socket()); err == nil {
		if r, _, err := c.Call(proto.Request{Op: "session.list"}); err == nil {
			for _, s := range r.Sessions {
				seen[s.ID] = true
				row := sessRow{ID: s.ID, Busy: s.Busy, Model: s.Model,
					State: daemonRowState(d, s.ID, alive, s.State, s.Busy, len(s.Pending) > 0)}
				out = append(out, row)
			}
		}
		c.Close()
	}
	var ids []string
	if in != nil {
		ids = in.Sessions
	}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		row := sessRow{ID: id, State: "idle"}
		if st, err := sessionStatus(d, id, alive); err == nil {
			row.State = st.State
		} else if !alive {
			row.State = "dead"
		}
		out = append(out, row)
	}
	return out
}

// daemonRowState is a daemon-listed session's state: the transcript decides,
// as for junocode_status (the daemon's busy flag lags the turn end); the
// daemon's view is the fallback when no transcript is readable.
func daemonRowState(d store.Dirs, id string, alive bool, state string, busy, pending bool) string {
	if pending {
		return "approval"
	}
	if st, err := sessionStatus(d, id, alive); err == nil {
		return st.State
	}
	if busy {
		return "running"
	}
	return state
}

// sortedNames lists the subdirectory names, sorted.
func sortedNames(ents []os.DirEntry) []string {
	var n []string
	for _, e := range ents {
		if e.IsDir() {
			n = append(n, e.Name())
		}
	}
	sort.Strings(n)
	return n
}

// sortedProfiles lists the host config's named profiles, sorted by name.
func sortedProfiles(c store.Config) []store.Profile {
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]store.Profile, 0, len(names))
	for _, n := range names {
		out = append(out, *c.Profiles[n])
	}
	return out
}

// latestSession is the instance's newest session id, "" when it has none.
func latestSession(d store.Dirs, in *Instance) string {
	if in != nil && len(in.Sessions) > 0 {
		return in.Sessions[len(in.Sessions)-1]
	}
	m := d.LoadMetas()
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1].ID
}
