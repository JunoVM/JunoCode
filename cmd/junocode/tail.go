// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// tail prints a session's transcript: the last N records as one compact
// line each, and with -f the records appended after it started. It reads
// only, like wait: no socket is dialled, no daemon is started or restarted
// and nothing is ever sent.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/JunoVM/junocode/internal/store"
)

const tailUsage = `usage: junocode tail [-f] [-n N] NAME|ROOT [SESSION]
print the last N (default 20) transcript entries of SESSION, one line each;
NAME is an instance under $JUNOCODE_RUNS (default ~/.local/share/junocode-runs),
ROOT a state root as junocode-mcp lays it, SESSION an id or an
unambiguous prefix (default: the instance's newest session).
-f keeps printing new entries until the session ends (its exit record) or the
run is interrupted (Ctrl-C). Reads only: never starts a daemon.`

// instanceNameRe is the instance name cmd/junocode-mcp accepts.
var instanceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// runsDir is where named instances live (the MCP server's runsDir).
func runsDir() string {
	if d := os.Getenv("JUNOCODE_RUNS"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "junocode-runs")
	}
	return filepath.Join(os.Getenv("HOME"), ".local/share/junocode-runs")
}

// instanceRoot maps a bare instance name (under runsDir) or a path onto
// the state root, the way the MCP tools resolve their `name` argument.
func instanceRoot(name string) (string, error) {
	if strings.ContainsRune(name, '/') || name == "." || name == ".." ||
		strings.HasPrefix(name, "~") {
		return filepath.Abs(name)
	}
	if !instanceNameRe.MatchString(name) {
		return "", fmt.Errorf("bad instance name %q", name)
	}
	return filepath.Join(runsDir(), name), nil
}

// newestSession is the instance's newest session id, "" when it has none.
// The session records order it; without them the directories do (mtime).
func newestSession(d store.Dirs) string {
	if ms := d.LoadMetas(); len(ms) > 0 {
		return ms[len(ms)-1].ID
	}
	ents, _ := os.ReadDir(d.Sessions())
	hit, when := "", time.Time{}
	for _, e := range ents {
		if !e.IsDir() || !store.ValidID(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if hit == "" || fi.ModTime().After(when) {
			hit, when = e.Name(), fi.ModTime()
		}
	}
	return hit
}

// eventLine is one transcript record as one compact line: the time, the
// kind and what the kind carries. It reuses what wait.go and agent.go
// already format: rec, flat, oneLine, argSummary, usageLine, fmtDuration
// and subLabel.
func eventLine(r rec) string {
	head := r.Kind
	if r.TS > 0 {
		head = time.UnixMilli(r.TS).Format("15:04:05") + " " + r.Kind
	}
	body := ""
	switch r.Kind {
	case "user", "assistant", "sub_start", "sub_end", "reasoning", "model", "created", "resumed":
		body = oneLine(r.Text, 120)
	case "tool_call":
		body = r.Name + " " + argSummary(r.Args)
	case "tool_result":
		mark := "✓"
		if !r.OK {
			mark = "✗"
		}
		body = mark + " " + r.Name + " " + oneLine(r.Summary, 120) + " " + fmtDuration(r.MS)
	case "approval":
		body = r.Class + " " + flat(r.Summary)
	case "decision":
		body = r.Decision + " by=" + r.By
	case "turn_end":
		body = fmt.Sprintf("reason=%s steps=%d", r.Reason, r.Steps)
	case "error":
		body = oneLine(r.Error, 160)
	case "usage":
		body = usageLine(r.Prompt, r.Cached, r.Completion)
		if r.TotalPrompt > 0 {
			body += " | session " + usageLine(r.TotalPrompt, r.TotalCached, r.TotalCompletion)
		}
	default:
		body = oneLine(r.Text, 120)
	}
	if p := subLabel(r.Sub); p != "" && body != "" {
		body = p + body
	}
	if body == "" {
		return head
	}
	return head + " " + body
}

// printTail writes the last n complete entries of the transcript to w and
// returns the offset a follow starts at. A trailing record still being
// written is left for the follow to print once its newline arrives.
func printTail(w io.Writer, path string, n int) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var lines []string
	var off int64
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		lines = append(lines, string(b[:i]))
		b = b[i+1:]
		off += int64(i + 1)
	}
	start := 0
	if len(lines) > n {
		start = len(lines) - n
	}
	for _, ln := range lines[start:] {
		var r rec
		if json.Unmarshal([]byte(ln), &r) == nil && r.Kind != "" {
			fmt.Fprintln(w, eventLine(r))
		}
	}
	return off, nil
}

// follow prints the records appended to the transcript until stop closes
// or the session ends (its exit record, unless that is only an idle stop).
// It polls the file alone: no daemon, no socket, nothing sent.
func follow(t *tailer, w io.Writer, stop <-chan struct{}) {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		ended := false
		t.pollTo(func(r rec) {
			fmt.Fprintln(w, eventLine(r))
			if r.Kind == "exit" && r.State != "idle" {
				ended = true
			}
		}, nil)
		if ended {
			return
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// runTail is the tail subcommand; it returns the process exit code.
func runTail(args []string) int {
	fs := flag.NewFlagSet("tail", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	following := fs.Bool("f", false, "keep printing new entries until the session ends")
	n := fs.Int("n", 20, "entries to print")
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
	if *n < 0 || len(pos) < 1 || len(pos) > 2 {
		fmt.Fprintln(os.Stderr, tailUsage)
		return 1
	}
	root, err := instanceRoot(pos[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "junocode tail:", err)
		return 1
	}
	d := rootDirs(root)
	id := ""
	if len(pos) == 2 {
		if id, err = resolveSession(d, pos[1]); err != nil {
			fmt.Fprintln(os.Stderr, "junocode tail:", err)
			return 1
		}
	} else if id = newestSession(d); id == "" {
		fmt.Fprintln(os.Stderr, "junocode tail: no session under "+root)
		return 1
	}
	path := filepath.Join(d.Session(id), "transcript.jsonl")
	off, err := printTail(os.Stdout, path, *n)
	switch {
	case err == nil:
	case *following && errors.Is(err, os.ErrNotExist):
		off = 0 // the session is not written yet: follow prints it from the top
	default:
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("no session %q under %s", id, root)
		}
		fmt.Fprintln(os.Stderr, "junocode tail:", err)
		return 1
	}
	if !*following {
		return 0
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	defer close(done)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-sig:
			close(stop)
		case <-done:
		}
	}()
	follow(&tailer{path: path, off: off}, os.Stdout, stop)
	return 0
}
