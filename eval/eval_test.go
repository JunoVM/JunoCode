// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package eval is a small live tool-use eval: the real agent loop and real
// cells against a real model. JUNOCODE_LIVE=1 (make eval); otherwise skipped.
package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/daemon"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

type task struct {
	name   string
	files  map[string]string
	prompt string
	check  func(dir string) error
}

func read(dir, f string) string {
	b, _ := os.ReadFile(filepath.Join(dir, f))
	return string(b)
}

const (
	test1 = "#!/bin/sh\n[ \"$(sh sum.sh 4)\" = 10 ] || { echo FAIL; exit 1; }\necho OK\n"
	test6 = "#!/bin/sh\n. ./lib.sh\n[ \"$(greet bob)\" = \"hi bob\" ] || { echo FAIL; exit 1; }\necho PASS\n"
)

var tasks = []task{
	{
		name:   "fix-off-by-one",
		files:  map[string]string{"sum.sh": "#!/bin/sh\n# prints the sum of 1..N\nn=$1\ns=0\ni=1\nwhile [ \"$i\" -lt \"$n\" ]; do\n  s=$((s + i))\n  i=$((i + 1))\ndone\necho $s\n", "test.sh": test1},
		prompt: "sum.sh should print the sum of 1..N but `sh test.sh` fails. Fix the bug in sum.sh (do not edit test.sh) so it passes.",
		check: func(d string) error {
			if read(d, "test.sh") != test1 {
				return fmt.Errorf("test.sh modified")
			}
			return runSh(d, "test.sh", "OK")
		},
	},
	{
		name: "rename-func",
		files: map[string]string{
			"a.go":    "package main\n\nfunc computeTotal(x int) int { return x * 2 }\n",
			"b.go":    "package main\n\nfunc useB() int { return computeTotal(3) }\n",
			"main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(computeTotal(1), useB()) }\n",
		},
		prompt: "Rename the Go function computeTotal to calcSum everywhere in this directory (definition and all calls, 3 files).",
		check: func(d string) error {
			for _, f := range []string{"a.go", "b.go", "main.go"} {
				if strings.Contains(read(d, f), "computeTotal") {
					return fmt.Errorf("%s still has computeTotal", f)
				}
			}
			if !strings.Contains(read(d, "a.go"), "func calcSum(") || !strings.Contains(read(d, "b.go"), "calcSum(3)") || !strings.Contains(read(d, "main.go"), "calcSum(1)") {
				return fmt.Errorf("rename incomplete")
			}
			return nil
		},
	},
	{
		name: "find-definition",
		files: map[string]string{
			"src/one.txt":   "nothing here\n",
			"src/two.txt":   "uses frobnicate_widget() in a call\n",
			"src/deep/x.go": "package x\n\nfunc other() {}\n",
			"src/deep/y.go": "package x\n\nfunc frobnicate_widget() {}\n",
		},
		prompt: "Find which file defines the function frobnicate_widget (not merely calls it) and write its path relative to this directory into answer.txt.",
		check: func(d string) error {
			if s := strings.TrimSpace(read(d, "answer.txt")); strings.TrimPrefix(s, "./") != "src/deep/y.go" {
				return fmt.Errorf("answer %q", s)
			}
			return nil
		},
	},
	{
		name:   "edit-config",
		files:  map[string]string{"app.conf": "name = demo\nport = 8080\nmode = fast\n"},
		prompt: "Add the line `timeout = 30` to app.conf, right after the port line. Keep every other line unchanged.",
		check: func(d string) error {
			if read(d, "app.conf") != "name = demo\nport = 8080\ntimeout = 30\nmode = fast\n" {
				return fmt.Errorf("app.conf is %q", read(d, "app.conf"))
			}
			return nil
		},
	},
	{
		name:   "create-from-spec",
		files:  map[string]string{"SPEC.txt": "Create hello.sh: a POSIX shell script that prints \"hello, NAME\" where NAME is its first argument, or \"world\" without arguments.\n"},
		prompt: "Follow SPEC.txt.",
		check: func(d string) error {
			if err := runOut(d, "sh hello.sh", "hello, world"); err != nil {
				return err
			}
			return runOut(d, "sh hello.sh bob", "hello, bob")
		},
	},
	{
		name: "fix-failing-test",
		files: map[string]string{
			"test.sh": "#!/bin/sh\n. ./lib.sh\n[ \"$(greet bob)\" = \"hi bob\" ] || { echo FAIL; exit 1; }\necho PASS\n",
			"lib.sh":  "greet() { echo \"hello $1\"; }\n",
		},
		prompt: "`sh test.sh` fails. Make it pass without editing test.sh.",
		check: func(d string) error {
			if read(d, "test.sh") != test6 {
				return fmt.Errorf("test.sh modified")
			}
			return runSh(d, "test.sh", "PASS")
		},
	},
}

func runSh(d, script, want string) error { return runOut(d, "sh "+script, want) }

func runOut(d, cmd, want string) error {
	c := execSh(d, cmd)
	if !strings.Contains(c, want) {
		return fmt.Errorf("`%s` gave %q", cmd, strings.TrimSpace(c))
	}
	return nil
}

type result struct {
	Task      string   `json:"task"`
	Success   bool     `json:"success"`
	Why       string   `json:"why,omitempty"`
	Steps     int      `json:"steps"`
	ToolCalls int      `json:"tool_calls"`
	Invalid   int      `json:"invalid_calls"`
	InvalidBy []string `json:"invalid_detail,omitempty"`
	Failed    int      `json:"failed_calls"`
	Seconds   float64  `json:"seconds"`
	Tokens    string   `json:"tokens"`
	Final     string   `json:"final,omitempty"`
	Reason    string   `json:"turn_end"`
}

func TestLive(t *testing.T) {
	if os.Getenv("JUNOCODE_LIVE") != "1" {
		t.Skip("set JUNOCODE_LIVE=1 (make eval)")
	}
	if os.Getenv("JUNO_BIN") == "" {
		t.Fatal("JUNO_BIN is not set")
	}
	realDirs, err := store.DefaultDirs()
	if err != nil {
		t.Fatal(err)
	}
	secrets := realDirs.Secrets(store.DefaultConfig())
	if _, err := os.Stat(filepath.Join(secrets, "opencode")); err != nil {
		t.Fatalf("no opencode secret in %s", secrets)
	}
	base, _ := os.MkdirTemp("/tmp", "jce")
	defer os.RemoveAll(base)
	for k, v := range map[string]string{"XDG_RUNTIME_DIR": "xr", "XDG_DATA_HOME": "xd", "XDG_CONFIG_HOME": "xc",
		"JUNO_RUNTIME_DIR": "jr", "JUNO_DATA_DIR": "jd", "TMPDIR": "tmp"} {
		p := filepath.Join(base, v)
		os.MkdirAll(p, 0o700)
		t.Setenv(k, p)
	}
	dirs, _ := store.DefaultDirs()
	os.MkdirAll(dirs.Data, 0o700)
	cfg := store.DefaultConfig()
	cfg.MemFallback = "rlimit"
	cfg.Provider = "openai"
	cfg.BaseURL = "https://opencode.ai/zen/go/v1"
	cfg.Model = "mimo-v2.6-flash"
	cfg.LLMSecret = "opencode"
	cfg.SecretsDir = secrets
	cfg.SessionHeader = "x-opencode-session"
	cfg.MaxSteps = 25
	srv, err := daemon.New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	defer srv.Close()
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}

	var results []result
	for _, tk := range tasks {
		work := filepath.Join(base, "w-"+tk.name)
		for f, body := range tk.files {
			os.MkdirAll(filepath.Dir(filepath.Join(work, f)), 0o700)
			os.WriteFile(filepath.Join(work, f), []byte(body), 0o600)
		}
		results = append(results, runTask(t, c, tk, work))
	}

	fmt.Printf("\n%-18s %-4s %5s %5s %5s %6s %7s  %s\n", "task", "ok", "steps", "calls", "bad", "failed", "secs", "tokens")
	for _, r := range results {
		ok := "FAIL"
		if r.Success {
			ok = "ok"
		}
		fmt.Printf("%-18s %-4s %5d %5d %5d %6d %7.1f  %s", r.Task, ok, r.Steps, r.ToolCalls, r.Invalid, r.Failed, r.Seconds, r.Tokens)
		if r.Why != "" {
			fmt.Printf("  [%s]", r.Why)
		}
		fmt.Println()
	}
	out, _ := json.MarshalIndent(results, "", "  ")
	os.WriteFile("results.json", out, 0o644)
}

func runTask(t *testing.T, c *proto.Client, tk task, work string) result {
	r := result{Task: tk.name, Tokens: "n/a"}
	rep, _, err := c.Call(proto.Request{Op: "session.create", Kind: "agent", Cwd: work,
		Approve: map[string]string{"run": "allow", "spawn": "allow", "write": "allow-workspace"}})
	if err != nil {
		r.Why = "create: " + err.Error()
		return r
	}
	id := rep.Session.ID
	defer c.Call(proto.Request{Op: "session.kill", Session: id, Purge: true})
	start := time.Now()
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: tk.prompt}); err != nil {
		r.Why = "send: " + err.Error()
		return r
	}
	done := false
	for end := time.Now().Add(6 * time.Minute); time.Now().Before(end) && !done; time.Sleep(200 * time.Millisecond) {
		lr, _, err := c.Call(proto.Request{Op: "session.list"})
		if err == nil {
			for _, s := range lr.Sessions {
				if s.ID == id {
					for _, p := range s.Pending { // network is never granted
						c.Call(proto.Request{Op: "agent.approve", Session: id, Approval: p.ID, Decision: "deny"})
					}
				}
			}
		}
		tr, _, err := c.Call(proto.Request{Op: "agent.transcript", Session: id})
		if err != nil {
			continue
		}
		for _, raw := range tr.Records {
			var m map[string]any
			json.Unmarshal(raw, &m)
			if m["kind"] == "turn_end" {
				done = true
			}
		}
	}
	r.Seconds = time.Since(start).Seconds()
	tr, _, _ := c.Call(proto.Request{Op: "agent.transcript", Session: id})
	for _, raw := range tr.Records {
		var m map[string]any
		json.Unmarshal(raw, &m)
		switch m["kind"] {
		case "tool_call":
			r.ToolCalls++
		case "tool_result":
			if m["ok"] != true {
				r.Failed++
				s, _ := m["summary"].(string)
				if strings.Contains(s, "unknown tool") || strings.Contains(s, "bad arguments") {
					r.Invalid++
					n, _ := m["name"].(string)
					r.InvalidBy = append(r.InvalidBy, n+": "+s)
				}
			}
		case "turn_end":
			if v, ok := m["steps"].(float64); ok {
				r.Steps = int(v)
			}
			r.Reason, _ = m["reason"].(string)
			r.Final, _ = m["text"].(string)
		case "error":
			r.Final += fmt.Sprint(m)
		case "usage":
			r.Tokens = fmt.Sprint(m)
		}
	}
	if !done {
		r.Why = "timeout"
		return r
	}
	if err := tk.check(work); err != nil {
		r.Why = err.Error() + " | " + r.Reason + " " + trunc(r.Final)
		return r
	}
	r.Success = true
	return r
}

func trunc(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}
