// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

type tool struct {
	name, desc, schema string
	// prepare validates the arguments and returns the approval class ("" for
	// none), a one-line description for the approval prompt, and the action.
	prepare func(ctx context.Context, id string, raw json.RawMessage) (class, summary string, run func(context.Context) (string, error), err error)
}

const (
	defTimeout   = 120
	maxTimeout   = 1800
	defMaxOutput = 32 << 10
	maxMaxOutput = 256 << 10
	maxReadBytes = 64 << 10
	maxFileBytes = 4 << 20
)

func parse(raw json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return fmt.Errorf("trailing data")
	}
	return nil
}

type runArgs struct {
	Argv      []string `json:"argv"`
	Command   string   `json:"command"`
	Timeout   int      `json:"timeout"`
	MaxOutput int      `json:"max_output"`
	Network   bool     `json:"network"`
}

// base validates the argv/command pair, applies the defaults and builds the
// command line with no timeout wrapper.
func (r *runArgs) base() ([]string, string, error) {
	if (len(r.Argv) == 0) == (r.Command == "") {
		return nil, "", fmt.Errorf("give exactly one of argv and command")
	}
	if r.Timeout < 0 || r.Timeout > maxTimeout {
		return nil, "", fmt.Errorf("timeout must be 1..%d seconds", maxTimeout)
	}
	if r.MaxOutput < 0 || r.MaxOutput > maxMaxOutput {
		return nil, "", fmt.Errorf("max_output must be 1..%d bytes", maxMaxOutput)
	}
	if r.Timeout == 0 {
		r.Timeout = defTimeout
	}
	if r.MaxOutput == 0 {
		r.MaxOutput = defMaxOutput
	}
	argv, desc := r.Argv, strings.Join(r.Argv, " ")
	if r.Command != "" {
		argv, desc = []string{"sh", "-c", r.Command}, r.Command
	}
	return argv, desc, nil
}

// cmdline is base wrapped in timeout(1).
func (r *runArgs) cmdline() ([]string, string, error) {
	argv, desc, err := r.base()
	if err != nil {
		return nil, "", err
	}
	return append([]string{"timeout", "--kill-after=2", strconv.Itoa(r.Timeout)}, argv...), desc, nil
}

func report(out string, code int, timeout int) string {
	if code == 124 {
		return fmt.Sprintf("exit: timed out after %ds\n%s", timeout, out)
	}
	return fmt.Sprintf("exit: %d\n%s", code, out)
}

func (a *Agent) runIn(ctx context.Context, argv []string, max, timeout int, exec func(context.Context, []string, *os.File) (int, error)) (string, error) {
	// the daemon-side deadline backs timeout(1) up
	ctx, cancel := context.WithTimeout(ctx, timeDur(timeout+10))
	defer cancel()
	out, code, err := capture(max, func(w *os.File) (int, error) { return exec(ctx, argv, w) })
	if err != nil {
		return out, err
	}
	return report(out, code, timeout), nil
}

func (a *Agent) toolset() []*tool {
	obj := func(props, req string) string {
		return `{"type":"object","additionalProperties":false,"properties":{` + props + `},"required":[` + req + `]}`
	}
	return []*tool{
		{
			name: "bash",
			desc: "Run a shell command (sh -c) in the sandbox, in the workspace directory. Use it for builds, tests, " +
				"running programs and tools such as make, go, gcc, git status/diff. Do not use it to read or search files: " +
				"read, grep and glob do that. Output is stdout and stderr combined and capped (max_output, default 32 KiB); " +
				"when output is cut, run a narrower command rather than the same one again. The exit status is reported. " +
				"timeout is in milliseconds (default 120000); a command that runs past it is killed. background=true runs it " +
				"in the background: the call returns a job id at once (no timeout then, unless you pass one) and the jobs tool " +
				"lists it, reads its output and stops it — start a long build or a server that way instead of waiting on it. " +
				"Never sleep or wait for long: anything over 10 seconds of sleeping is a mistake. Chain dependent steps with && and quote paths " +
				"with spaces. description is a few words saying what the command does. The sandbox has no network; " +
				"network=true asks the user to run it in a networked cell instead (only for fetching dependencies or similar).",
			schema: obj(`"command":{"type":"string"},"description":{"type":"string"},`+
				`"argv":{"type":"array","items":{"type":"string"}},`+
				`"timeout":{"type":"integer","description":"milliseconds, default 120000"},`+
				`"max_output":{"type":"integer","description":"bytes kept, default 32768"},"network":{"type":"boolean"},`+
				`"background":{"type":"boolean","description":"run detached and return a job id; the jobs tool follows it"}`, ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var b struct {
					Argv        []string `json:"argv"`
					Command     string   `json:"command"`
					Description string   `json:"description"`
					Timeout     int      `json:"timeout"`
					MaxOutput   int      `json:"max_output"`
					Network     bool     `json:"network"`
					Background  bool     `json:"background"`
				}
				if err := parse(raw, &b); err != nil {
					return "", "", nil, err
				}
				if b.Timeout < 0 {
					return "", "", nil, fmt.Errorf("timeout must be positive milliseconds")
				}
				r := runArgs{Argv: b.Argv, Command: b.Command, Timeout: (b.Timeout + 999) / 1000, MaxOutput: b.MaxOutput, Network: b.Network}
				var argv []string
				var desc string
				var err error
				if b.Background && b.Timeout == 0 {
					// a background job runs until it ends or is killed
					argv, desc, err = r.base()
				} else {
					argv, desc, err = r.cmdline()
				}
				if err != nil {
					return "", "", nil, err
				}
				class, ex := "run", a.cfg.SB.Exec
				if r.Network {
					class, ex, desc = "network", a.cfg.SB.ExecNet, "[network] "+desc
				}
				if b.Background {
					jobTimeout := 0
					if b.Timeout > 0 {
						jobTimeout = r.Timeout
					}
					return class, desc, func(ctx context.Context) (string, error) {
						return a.startJob(ctx, desc, argv, r.MaxOutput, jobTimeout, ex)
					}, nil
				}
				return class, desc, func(ctx context.Context) (string, error) {
					return a.runIn(ctx, argv, r.MaxOutput, r.Timeout, ex)
				}, nil
			},
		},
		{
			name:   "read",
			desc:   "Read a text file of the workspace, with line numbers. offset is the first line (1-based), limit the number of lines; read a large file in parts instead of all at once. Read a file before editing it. Use grep to find where to look first.",
			schema: obj(`"filePath":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"}`, `"filePath"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Path          string `json:"filePath"`
					Offset, Limit int
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "", "", func(ctx context.Context) (string, error) { return a.readFile(ctx, r.Path, r.Offset, r.Limit) }, nil
			},
		},
		a.viewImageTool(),
		{
			name:   "write",
			desc:   "Create a new file of the workspace, or replace one entirely; parent directories are created. For changes to an existing file use edit instead, which keeps the rest of the file intact.",
			schema: obj(`"filePath":{"type":"string"},"content":{"type":"string"}`, `"filePath","content"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Path    string `json:"filePath"`
					Content string `json:"content"`
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if len(r.Content) > maxFileBytes {
					return "", "", nil, fmt.Errorf("content larger than %d bytes", maxFileBytes)
				}
				// preview the change for the approval and the record
				if full, perr := a.wsPath(r.Path); perr == nil {
					var old []byte
					b, rerr := previewFile(full)
					added := errors.Is(rerr, os.ErrNotExist)
					if rerr == nil {
						old = b
					}
					if d := unified(r.Path, old, []byte(r.Content), added); (rerr == nil || added) && d != "" {
						a.diffs[id] = capDiffLines(d)
					}
				}
				return "write", fmt.Sprintf("write %s (%d bytes)", r.Path, len(r.Content)), func(ctx context.Context) (string, error) {
					return a.writeFile(ctx, r.Path, r.Content)
				}, nil
			},
		},
		{
			name: "edit",
			desc: "Change an existing file of the workspace: replace oldString with newString. oldString must match the file exactly, including indentation and whitespace, and occur exactly once; include a few surrounding lines to make it unique, or set replaceAll to change every occurrence. Read the file first. Several edits to one file are several calls, in order.",
			schema: obj(`"filePath":{"type":"string"},"oldString":{"type":"string"},"newString":{"type":"string"},`+
				`"replaceAll":{"type":"boolean"}`, `"filePath","oldString","newString"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Path       string `json:"filePath"`
					Old        string `json:"oldString"`
					New        string `json:"newString"`
					ReplaceAll bool   `json:"replaceAll"`
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				// preview the change for the approval and the record
				if full, perr := a.wsPath(r.Path); perr == nil {
					if cur, rerr := previewFile(full); rerr == nil {
						n := strings.Count(string(cur), r.Old)
						if n > 0 && (r.ReplaceAll || n == 1) {
							nw := strings.ReplaceAll(string(cur), r.Old, r.New)
							if d := unified(r.Path, cur, []byte(nw), false); d != "" {
								a.diffs[id] = capDiffLines(d)
							}
						}
					}
				}
				return "write", "edit " + r.Path, func(ctx context.Context) (string, error) {
					return a.edit(ctx, r.Path, r.Old, r.New, r.ReplaceAll)
				}, nil
			},
		},
		{
			name:   "grep",
			desc:   "Search file contents under a workspace path with a regular expression; returns matching files and lines. include limits files by name glob (e.g. *.go). Use it to find definitions, callers and error messages before reading files.",
			schema: obj(`"pattern":{"type":"string"},"path":{"type":"string"},"include":{"type":"string"}`, `"pattern"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Pattern, Path, Include string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if r.Pattern == "" {
					return "", "", nil, fmt.Errorf("empty pattern")
				}
				return "", "", func(ctx context.Context) (string, error) {
					p, err := a.wsPath(r.Path)
					if err != nil {
						return "", err
					}
					argv := []string{"timeout", "--kill-after=2", "30", "grep", "-rnIHE", "--exclude-dir=.git"}
					if r.Include != "" {
						argv = append(argv, "--include="+r.Include)
					}
					argv = append(argv, "-e", r.Pattern, "--", p)
					out, code, err := capture(defMaxOutput, func(o *os.File) (int, error) { return a.cfg.SB.Exec(ctx, argv, o) })
					if err != nil {
						return "", err
					}
					switch code {
					case 0:
						return out, nil
					case 1:
						return "no matches", nil
					}
					return "", fmt.Errorf("grep exit %d: %s", code, strings.TrimSpace(out))
				}, nil
			},
		},
		{
			name:   "glob",
			desc:   "Find files of the workspace by name with a glob pattern (** crosses directories), for example src/**/*.go or **/Makefile. Paths are relative to path. Use it instead of ls or find.",
			schema: obj(`"pattern":{"type":"string"},"path":{"type":"string"}`, `"pattern"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Pattern, Path string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if r.Pattern == "" {
					return "", "", nil, fmt.Errorf("empty pattern")
				}
				return "", "", func(ctx context.Context) (string, error) {
					ents, err := a.findEntries(ctx, r.Path, 1<<20)
					if err != nil {
						return "", err
					}
					var hit []string
					for _, e := range ents {
						if !e.dir && globMatch(r.Pattern, e.rel) {
							hit = append(hit, e.rel)
						}
					}
					if len(hit) == 0 {
						return "no matches", nil
					}
					sort.Strings(hit)
					more := ""
					if len(hit) > 200 {
						hit, more = hit[:200], "\n[more matches not shown]"
					}
					return strings.Join(hit, "\n") + more, nil
				}, nil
			},
		},
		{
			name:   "skill",
			desc:   "Load a skill (instructions listed in the system prompt) by name and return its text.",
			schema: obj(`"name":{"type":"string"}`, `"name"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Name string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "", "", func(ctx context.Context) (string, error) { return a.skillText(r.Name) }, nil
			},
		},
		{
			name:   "list",
			desc:   "List the files and directories under a workspace path (a few levels deep; directories end in /). ignore is a list of globs to skip.",
			schema: obj(`"path":{"type":"string"},"ignore":{"type":"array","items":{"type":"string"}}`, ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Path   string
					Ignore []string
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "", "", func(ctx context.Context) (string, error) {
					ents, err := a.findEntries(ctx, r.Path, 3)
					if err != nil {
						return "", err
					}
					var out []string
				next:
					for _, e := range ents {
						for _, g := range r.Ignore {
							if globMatch(g, e.rel) || globMatch(g, path.Base(e.rel)) {
								continue next
							}
						}
						if e.dir {
							out = append(out, e.rel+"/")
						} else {
							out = append(out, e.rel)
						}
					}
					if len(out) == 0 {
						return "empty", nil
					}
					sort.Strings(out)
					more := ""
					if len(out) > 1000 {
						out, more = out[:1000], "\n[more entries not shown]"
					}
					return strings.Join(out, "\n") + more, nil
				}, nil
			},
		},
		{
			name: "spawn_cell",
			desc: "One-shot cell_exec on a fresh slot that is reset afterwards: same policy, workspace copy-on-write (your real workspace is never touched), no network, own /tmp. " +
				"Use it for work you do not trust to touch your workspace. Slots are limited.",
			schema: obj(`"argv":{"type":"array","items":{"type":"string"}},"command":{"type":"string"},`+
				`"timeout":{"type":"integer"},"max_output":{"type":"integer"}`, ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r runArgs
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if r.Network {
					return "", "", nil, fmt.Errorf("child cells have no network")
				}
				argv, desc, err := r.cmdline()
				if err != nil {
					return "", "", nil, err
				}
				if a.cfg.Pool == nil && a.cfg.Spawner == nil {
					return "", "", nil, fmt.Errorf("child cells are not available")
				}
				return "spawn", "spawn cell: " + desc, func(ctx context.Context) (string, error) {
					if a.cfg.Pool == nil {
						return a.runIn(ctx, argv, r.MaxOutput, r.Timeout, a.cfg.Spawner.Spawn)
					}
					return a.slotExec(ctx, "", true, &r, argv, true)
				}, nil
			},
		},
		{
			name: "cell_exec",
			desc: "Run a command in a slot: a long-lived child cell whose workspace is a private copy-on-write view of yours (edits stay in the slot, the real workspace is unchanged), own /tmp, no network. " +
				"The slot keeps its state between calls. Omit slot to use a free one; slots are s1..sN and limited. timeout is in seconds.",
			schema: obj(`"slot":{"type":"string"},"argv":{"type":"array","items":{"type":"string"}},"command":{"type":"string"},`+
				`"timeout":{"type":"integer"},"max_output":{"type":"integer"}`, ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					runArgs
					Slot string `json:"slot"`
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if r.Network {
					return "", "", nil, fmt.Errorf("child cells have no network")
				}
				argv, desc, err := r.cmdline()
				if err != nil {
					return "", "", nil, err
				}
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				return "spawn", "cell " + r.Slot + ": " + desc, func(ctx context.Context) (string, error) {
					return a.slotExec(ctx, r.Slot, false, &r.runArgs, argv, false)
				}, nil
			},
		},
		{
			name:   "pool_prepare",
			desc:   "Run the configured pool-base command in the real workspace (class run) so slots created afterwards start from its fresh result, e.g. a prebuilt build dir. Call it before any slot exists; reset the slots first otherwise.",
			schema: obj("", ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				if a.cfg.PoolBase == "" {
					return "", "", nil, fmt.Errorf("pool-base is not configured")
				}
				return "run", "prepare pool: " + a.cfg.PoolBase, a.poolPrepare, nil
			},
		},
		{
			name:   "cell_list",
			desc:   "List the slots: state, disk used by its layer, last exit status.",
			schema: obj("", ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				return "", "cell list", a.cellList, nil
			},
		},
		{
			name:   "cell_stop",
			desc:   "Stop a slot's processes. Its layer is kept (see cell_list) but the slot cannot run commands until cell_reset.",
			schema: obj(`"slot":{"type":"string"}`, `"slot"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Slot string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				return "", "cell stop " + r.Slot, func(ctx context.Context) (string, error) { return a.cellDrop(ctx, r.Slot, false) }, nil
			},
		},
		{
			name:   "cell_reset",
			desc:   "Remove a slot and drop all its changes; it is created again, clean, on next use and frees quota.",
			schema: obj(`"slot":{"type":"string"}`, `"slot"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Slot string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				return "", "cell reset " + r.Slot, func(ctx context.Context) (string, error) { return a.cellDrop(ctx, r.Slot, true) }, nil
			},
		},
		{
			name:   "cell_diff",
			desc:   "Unified diff of a slot's changes against your current workspace (text files; binary files, deletions and new files are marked). Capped at 256 KiB.",
			schema: obj(`"slot":{"type":"string"}`, `"slot"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Slot string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				return "", "cell diff " + r.Slot, func(ctx context.Context) (string, error) { return a.cellDiff(ctx, r.Slot) }, nil
			},
		},
		{
			name: "cell_merge",
			desc: "Apply a slot's changes (all, or only the listed paths) to your real workspace. A file is applied only if your workspace copy was not modified since the slot was created; otherwise it is reported as a conflict and skipped. " +
				"A full merge with no conflict resets the slot.",
			schema: obj(`"slot":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}}`, `"slot"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Slot  string
					Paths []string
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if a.cfg.Pool == nil {
					return "", "", nil, fmt.Errorf("cell slots are not available")
				}
				// preview what the merge would apply
				if d, derr := a.cellDiff(ctx, r.Slot); derr == nil && d != "" {
					a.diffs[id] = capDiffLines(d)
				}
				what := "all changes"
				if len(r.Paths) > 0 {
					what = strings.Join(r.Paths, ", ")
				}
				return "write", "merge " + r.Slot + " into the workspace: " + what, func(ctx context.Context) (string, error) {
					return a.cellMerge(ctx, r.Slot, r.Paths)
				}, nil
			},
		},
		{
			name:   "snapshot",
			desc:   "Save a checkpoint of the whole workspace before a risky change. Returns the tag.",
			schema: obj(`"tag":{"type":"string"}`, ""),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Tag string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "", "", func(context.Context) (string, error) {
					tag := r.Tag
					if tag == "" {
						a.mu.Lock()
						a.nCP++
						tag = fmt.Sprintf("cp%d", a.nCP)
						a.mu.Unlock()
					}
					if err := a.Checkpoint(tag); err != nil {
						return "", err
					}
					return "checkpoint " + tag + " saved", nil
				}, nil
			},
		},
		{
			name:   "restore",
			desc:   "Put the workspace back to a checkpoint made with snapshot. Everything changed since is lost.",
			schema: obj(`"tag":{"type":"string"}`, `"tag"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Tag string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "write", "restore checkpoint " + r.Tag, func(context.Context) (string, error) {
					if err := a.Restore(r.Tag); err != nil {
						return "", err
					}
					return "workspace restored to " + r.Tag, nil
				}, nil
			},
		},
		a.spawnAgentTool(),
		a.webTool(),
		a.webSearchTool(),
		a.crawlTool(),
		a.jobsTool(),
	}
}

// readBytes returns up to maxFileBytes of a workspace (or slot) file.
func (a *Agent) readBytes(ctx context.Context, p string) ([]byte, error) {
	var b []byte
	if a.parent != nil {
		var err error
		if b, err = a.slotRead(ctx, p); err != nil {
			return nil, err
		}
	} else {
		w, err := openWorkspace(a.cfg.Workspace)
		if err != nil {
			return nil, err
		}
		defer w.close()
		f, err := w.open(p, os.O_RDONLY|0x800 /* O_NONBLOCK: a fifo must not hang */, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", p)
		}
		if b, err = io.ReadAll(io.LimitReader(f, maxFileBytes)); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (a *Agent) readFile(ctx context.Context, p string, offset, limit int) (string, error) {
	b, err := a.readBytes(ctx, p)
	if err != nil {
		return "", err
	}
	if offset < 1 {
		offset = 1
	}
	if limit < 1 {
		limit = 2000
	}
	if bytes.IndexByte(b[:min(len(b), 8192)], 0) >= 0 {
		return "", fmt.Errorf("%s looks binary", p)
	}
	lines := strings.SplitAfter(string(b), "\n")
	if offset > len(lines) {
		return "", fmt.Errorf("offset %d is past the end (%d lines)", offset, len(lines))
	}
	lines = lines[offset-1:]
	more := ""
	if len(lines) > limit {
		lines, more = lines[:limit], fmt.Sprintf("\n[more lines follow: next offset %d]", offset+limit)
	}
	out := strings.Join(lines, "")
	if len(out) > maxReadBytes {
		out = out[:maxReadBytes]
		more = "\n[truncated at 64 KiB; use offset and limit]"
	}
	return out + more, nil
}

func (a *Agent) writeFile(ctx context.Context, p, content string) (string, error) {
	if a.parent != nil {
		if err := a.slotWrite(ctx, p, []byte(content)); err != nil {
			return "", err
		}
	} else {
		w, err := openWorkspace(a.cfg.Workspace)
		if err != nil {
			return "", err
		}
		defer w.close()
		f, err := w.create(p)
		if err != nil {
			return "", err
		}
		defer f.Close()
		if _, err := f.WriteString(content); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("wrote %s (%d bytes)", p, len(content)), nil
}

func (a *Agent) edit(ctx context.Context, p, old, repl string, all bool) (string, error) {
	if old == "" {
		return "", fmt.Errorf("oldString must not be empty")
	}
	var b []byte
	var w *workspace
	if a.parent != nil {
		var err error
		if b, err = a.slotRead(ctx, p); err != nil {
			return "", err
		}
	} else {
		var err error
		if w, err = openWorkspace(a.cfg.Workspace); err != nil {
			return "", err
		}
		defer w.close()
		f, err := w.open(p, os.O_RDONLY, 0)
		if err != nil {
			return "", err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			f.Close()
			return "", fmt.Errorf("%s is not a regular file", p)
		}
		b, err = io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		f.Close()
		if err != nil {
			return "", err
		}
		if len(b) > maxFileBytes {
			return "", fmt.Errorf("%s is larger than %d bytes", p, maxFileBytes)
		}
	}
	s := string(b)
	n := strings.Count(s, old)
	switch {
	case n == 0:
		return "", fmt.Errorf("oldString not found in %s", p)
	case n > 1 && !all:
		return "", fmt.Errorf("oldString matches %d times in %s; add context to make it unique or set replace_all", n, p)
	}
	line := strings.Count(s[:strings.Index(s, old)], "\n") + 1
	out := strings.ReplaceAll(s, old, repl)
	if a.parent != nil {
		if err := a.slotWrite(ctx, p, []byte(out)); err != nil {
			return "", err
		}
	} else {
		o, err := w.open(p, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return "", err
		}
		defer o.Close()
		if _, err := o.WriteString(out); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("edited %s: %d replacement(s), first at line %d", p, n, line), nil
}

// capDiffLines keeps a stored diff short: the first 60 lines, then a count
// of what was left out.
// capDiffLines keeps a preview diff to 60 lines of at most 300 bytes each.
func capDiffLines(d string) string {
	lines := strings.Split(strings.TrimRight(d, "\n"), "\n")
	more := ""
	if len(lines) > 60 {
		lines, more = lines[:60], fmt.Sprintf("\n… %d more lines", len(lines)-60)
	}
	for i, l := range lines {
		if len(l) > 300 {
			lines[i] = capBytes(l, 300) + "…"
		}
	}
	return strings.Join(lines, "\n") + more
}

// previewFile reads a host file for a preview, refusing one over the tools'
// own size limit instead of loading it whole.
func previewFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFileBytes {
		return nil, fmt.Errorf("%s is over %d bytes", p, maxFileBytes)
	}
	return b, nil
}

// wsPath resolves p (default ".") inside the workspace to an absolute path.
func (a *Agent) wsPath(p string) (string, error) {
	if p == "" {
		p = "."
	}
	if a.parent != nil {
		return a.slotRel(p)
	}
	w, err := openWorkspace(a.cfg.Workspace)
	if err != nil {
		return "", err
	}
	defer w.close()
	return w.abs(p)
}

type entry struct {
	rel string
	dir bool
}

// findEntries lists what lies under p (to depth levels) by running find in
// the sandbox; .git is skipped. Paths are relative to p.
func (a *Agent) findEntries(ctx context.Context, p string, depth int) ([]entry, error) {
	abs, err := a.wsPath(p)
	if err != nil {
		return nil, err
	}
	argv := []string{"timeout", "--kill-after=2", "30", "find", abs, "-maxdepth", strconv.Itoa(depth),
		"-name", ".git", "-prune", "-o", "-mindepth", "1", "-printf", "%y %P\\n"}
	out, code, err := capture(8<<20, func(o *os.File) (int, error) { return a.cfg.SB.Exec(ctx, argv, o) })
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("find exit %d: %s", code, strings.TrimSpace(out))
	}
	var ents []entry
	for _, l := range strings.Split(out, "\n") {
		if len(l) > 2 && l[1] == ' ' {
			ents = append(ents, entry{rel: l[2:], dir: l[0] == 'd'})
		}
	}
	return ents, nil
}

// globMatch matches name against a glob where ** crosses directories and
// * and ? stay inside one path element.
func globMatch(pat, name string) bool {
	return globParts(strings.Split(pat, "/"), strings.Split(name, "/"))
}

func globParts(p, n []string) bool {
	for len(p) > 0 {
		if p[0] == "**" {
			for len(p) > 1 && p[1] == "**" {
				p = p[1:]
			}
			if len(p) == 1 {
				return true
			}
			for i := 0; i <= len(n); i++ {
				if globParts(p[1:], n[i:]) {
					return true
				}
			}
			return false
		}
		if len(n) == 0 {
			return false
		}
		if ok, err := path.Match(p[0], n[0]); err != nil || !ok {
			return false
		}
		p, n = p[1:], n[1:]
	}
	return len(n) == 0
}
