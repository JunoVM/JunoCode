// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

const (
	maxTodos        = 50
	maxOutlineLines = 600
	// loopWarn identical call+result pairs in a row get a warning appended;
	// loopStop end the turn with reason "loop".
	loopWarn = 3
	loopStop = 6
	// maxEmpty empty replies in a turn are nudged before it ends "empty"
	maxEmpty = 2
)

const emptyNudge = "[your last reply was empty, probably cut by the output limit while thinking; " +
	"think less, then act with a tool call or give your answer]"

type todoItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// navTools are the planning and code-navigation tools.
func (a *Agent) navTools() []*tool {
	obj := func(props, req string) string {
		return `{"type":"object","additionalProperties":false,"properties":{` + props + `},"required":[` + req + `]}`
	}
	return []*tool{
		{
			name: "todo",
			desc: "Keep a short plan for a multi-step task. Pass the whole list each time; it replaces the previous one. " +
				"status is pending, in_progress or done; keep exactly one item in_progress while working. Use it for tasks " +
				"with three or more steps, update it as items finish, and skip it for trivial requests. The list is kept " +
				"across context compaction.",
			schema: obj(`"todos":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{`+
				`"content":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","done"]}},`+
				`"required":["content","status"]}}`, `"todos"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ Todos []todoItem }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if len(r.Todos) > maxTodos {
					return "", "", nil, fmt.Errorf("at most %d items", maxTodos)
				}
				for _, t := range r.Todos {
					switch t.Status {
					case "pending", "in_progress", "done":
					default:
						return "", "", nil, fmt.Errorf("bad status %q", t.Status)
					}
				}
				return "", "", func(context.Context) (string, error) {
					a.mu.Lock()
					a.todos = r.Todos
					a.mu.Unlock()
					return a.todoText(), nil
				}, nil
			},
		},
		{
			name: "outline",
			desc: "List the top-level declarations of a source file with their line numbers: functions, types, structs, " +
				"enums, macros, classes (Go, C, C++, headers, Python, shell, JavaScript/TypeScript, Rust). Use it on a " +
				"large file before reading it, then read only the part you need with offset and limit.",
			schema: obj(`"filePath":{"type":"string"}`, `"filePath"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Path string `json:"filePath"`
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "", "", func(ctx context.Context) (string, error) { return a.outline(ctx, r.Path) }, nil
			},
		},
	}
}

func (a *Agent) todoText() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.todos) == 0 {
		return "todo list is empty"
	}
	mark := map[string]string{"pending": "[ ]", "in_progress": "[>]", "done": "[x]"}
	var b strings.Builder
	for _, t := range a.todos {
		fmt.Fprintf(&b, "%s %s\n", mark[t.Status], t.Content)
	}
	return strings.TrimRight(b.String(), "\n")
}

var outlineRules = map[string]*regexp.Regexp{
	"go": regexp.MustCompile(`^(func |type |var \(|const \(|var [A-Za-z_]|const [A-Za-z_])`),
	// C and C++: a definition or prototype starts at column 0 with a type or
	// name and has a "(" (not a statement keyword), or is a struct/enum/
	// union/typedef/#define/class/namespace.
	"c":  regexp.MustCompile(`^(#define |typedef |struct [A-Za-z_]\w*\s*\{|enum [A-Za-z_]\w*\s*\{|union [A-Za-z_]\w*\s*\{|class |namespace |template\s*<|[A-Za-z_][\w \*&:<>,]*\b[A-Za-z_~][\w:]*\s*\(|[A-Za-z_][\w:]*\()`),
	"py": regexp.MustCompile(`^\s*(def |async def |class )`),
	"sh": regexp.MustCompile(`^\s*([A-Za-z_][\w-]*\s*\(\)\s*\{?|function [A-Za-z_])`),
	"js": regexp.MustCompile(`^(export |function |async function |class |const [A-Za-z_$][\w$]*\s*=\s*(async\s*)?(\(|function)|interface |type [A-Z])`),
	"rs": regexp.MustCompile(`^\s*(pub(\([a-z]+\))? )?(fn |struct |enum |trait |impl|mod |type |macro_rules!)`),
}

var cNotDecl = regexp.MustCompile(`^(if|for|while|switch|return|else|do|case|goto)\b`)

func outlineKind(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".go":
		return "go"
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx":
		return "c"
	case ".py":
		return "py"
	case ".sh", ".bash":
		return "sh"
	case ".js", ".mjs", ".ts", ".tsx", ".jsx":
		return "js"
	case ".rs":
		return "rs"
	}
	return ""
}

func (a *Agent) outline(ctx context.Context, p string) (string, error) {
	kind := outlineKind(p)
	if kind == "" {
		return "", fmt.Errorf("outline does not know %s files; use grep", path.Ext(p))
	}
	b, err := a.readBytes(ctx, p)
	if err != nil {
		return "", err
	}
	re := outlineRules[kind]
	var out []string
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		if !re.MatchString(l) {
			continue
		}
		if kind == "c" && (cNotDecl.MatchString(l) || strings.HasSuffix(strings.TrimSpace(l), ";") && strings.Contains(l, "=")) {
			continue
		}
		l = strings.TrimRight(l, " \t{")
		if len(l) > 160 {
			l = l[:160] + "..."
		}
		out = append(out, fmt.Sprintf("%6d  %s", i+1, l))
	}
	if len(out) == 0 {
		return fmt.Sprintf("no declarations found (%d lines)", len(lines)), nil
	}
	more := ""
	if len(out) > maxOutlineLines {
		out, more = out[:maxOutlineLines], "\n[more declarations not shown; use grep]"
	}
	return fmt.Sprintf("%s: %d lines\n", p, len(lines)) + strings.Join(out, "\n") + more, nil
}

// loopKey identifies a tool call together with its result, so a poll whose
// output changes is never counted as a repeat.
func loopKey(name string, args json.RawMessage, result string) [32]byte {
	return sha256.Sum256([]byte(name + "\x00" + compact(string(args)) + "\x00" + result))
}
