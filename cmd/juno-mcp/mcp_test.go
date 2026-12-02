// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// The eight tools against a fake juno: a shell script in a temp dir that
// appends its argv to a file and answers like the CLI. The real binary is
// never run: a cell cannot start inside this one.

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/mcpserver"
)

// fakeJuno writes the script the tools will run: it records its argv, and
// prints what the CLI would. JUNO_FAIL makes it fail like the CLI does.
func fakeJuno(t *testing.T) (argvFile string) {
	t.Helper()
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	script := filepath.Join(dir, "juno")
	body := `#!/bin/sh
printf '%s\n' "$*" >> "$JUNO_ARGV"
if [ -n "$JUNO_FAIL" ]; then
	echo "juno: cell 'c1' is not running" >&2
	exit 3
fi
case "$1" in
exec)
	i=0; while [ $i -lt 10000 ]; do printf '0123456789'; i=$((i+1)); done
	exit 0
	;;
logs)
	i=1; while [ $i -le 300 ]; do echo "line $i"; i=$((i+1)); done
	exit 0
	;;
status)
	echo "cell c1: running"
	exit 0
	;;
esac
printf '%s\n' '{"name":"x","pid":1,"supervisor":2}'
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNO_ARGV", argvFile)
	t.Setenv("JUNO_BIN", script)
	t.Setenv("PATH", "/nonexistent") // the PATH fallback must not find a juno
	return argvFile
}

// lastArgv is what the fake juno was asked to do.
func lastArgv(t *testing.T, argvFile string) string {
	t.Helper()
	b, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	return lines[len(lines)-1]
}

// call starts the server over a pipe and makes one tools/call; the answer's
// first text content and its isError flag come back.
func call(t *testing.T, tool string, args map[string]any) (string, bool) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := newServer(inR, outW)
	done := make(chan struct{})
	go func() { s.Run(); close(done) }()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("server did not stop")
		}
		outW.Close()
		outR.Close()
	})

	w := bufio.NewWriter(inW)
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(string(req) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	for sc.Scan() {
		var r map[string]any
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if v, ok := r["id"].(float64); !ok || int(v) != 1 {
			continue
		}
		if e, ok := r["error"].(map[string]any); ok {
			t.Fatalf("%s: JSON-RPC error %v", tool, e)
		}
		res, _ := r["result"].(map[string]any)
		if res == nil {
			t.Fatalf("%s: no result: %v", tool, r)
		}
		content, _ := res["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("%s: no content: %v", tool, res)
		}
		first, _ := content[0].(map[string]any)
		text, _ := first["text"].(string)
		isErr, _ := res["isError"].(bool)
		return text, isErr
	}
	t.Fatalf("no answer to %s", tool)
	return "", false
}

// plain undoes the JSON encoding of a text result, so a test can read the
// lines or the words a tool returned.
func plain(t *testing.T, text string) string {
	t.Helper()
	var s string
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		t.Fatalf("text result %q is not a JSON string: %v", text, err)
	}
	return s
}

// listNames asks the server for tools/list over the wire.
func listNames(t *testing.T) []string {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := newServer(inR, outW)
	done := make(chan struct{})
	go func() { s.Run(); close(done) }()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("server did not stop")
		}
		outW.Close()
		outR.Close()
	})
	w := bufio.NewWriter(inW)
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(string(req) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	for sc.Scan() {
		var r map[string]any
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if v, ok := r["id"].(float64); !ok || int(v) != 1 {
			continue
		}
		tools := r["result"].(map[string]any)["tools"].([]any)
		var names []string
		for _, tm := range tools {
			names = append(names, tm.(map[string]any)["name"].(string))
		}
		return names
	}
	t.Fatal("no answer to tools/list")
	return nil
}

// tools/list carries exactly the eight tools.
func TestToolList(t *testing.T) {
	want := []string{"juno_exec", "juno_list", "juno_logs", "juno_rm", "juno_run",
		"juno_snapshot", "juno_status", "juno_stop"}
	got := listNames(t)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tools/list %v, want %v", got, want)
	}
}

// A default run reaches juno as the plain command line, and its JSON comes
// back parsed.
func TestRunDefault(t *testing.T) {
	argvFile := fakeJuno(t)
	text, isErr := call(t, "juno_run", map[string]any{"name": "c1", "command": []string{"echo", "hi"}})
	if isErr {
		t.Fatalf("run refused: %s", text)
	}
	if got, want := lastArgv(t, argvFile), "run -d --name c1 --preset agent --mem-fallback rlimit --json -- echo hi"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	if v["pid"] != float64(1) || v["name"] != "x" {
		t.Errorf("parsed: %v", v)
	}
}

// qemu without boot is a dry run: --dry-run, no -d, no cell to detach.
func TestRunQemuDryRun(t *testing.T) {
	argvFile := fakeJuno(t)
	text, isErr := call(t, "juno_run", map[string]any{
		"name": "c1", "backend": "qemu", "command": []string{"echo", "hi"}})
	if isErr {
		t.Fatalf("dry run refused: %s", text)
	}
	argv := lastArgv(t, argvFile)
	if !strings.Contains(argv, "--dry-run") {
		t.Errorf("argv %q lacks --dry-run", argv)
	}
	for _, f := range strings.Fields(argv) {
		if f == "-d" {
			t.Errorf("argv %q has -d, a dry run starts nothing", argv)
		}
	}
	if want := "run --backend qemu --preset agent --dry-run -- echo hi"; argv != want {
		t.Errorf("argv %q, want %q", argv, want)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	if v["dry_run"] != true {
		t.Errorf("answer: %v", v)
	}
}

// preset none passes no --preset; workspace and options are their own words.
func TestRunPresetNoneAndOptions(t *testing.T) {
	argvFile := fakeJuno(t)
	ws := t.TempDir()
	_, isErr := call(t, "juno_run", map[string]any{
		"name": "c1", "preset": "none", "workspace": ws,
		"options": []string{"--mask", "/srv"}, "command": []string{"make"}})
	if isErr {
		t.Fatal("run refused")
	}
	argv := lastArgv(t, argvFile)
	if strings.Contains(argv, "--preset") {
		t.Errorf("argv %q has --preset for preset none", argv)
	}
	for _, want := range []string{"--workspace " + ws, "--mask /srv", "--name c1"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q lacks %q", argv, want)
		}
	}
	if strings.Contains(argv, "--backend") {
		t.Errorf("argv %q passes --backend for the default ns backend", argv)
	}
}

// A name that is not a cell name is refused before anything runs, and so is
// a preset juno has never heard of.
func TestBadArguments(t *testing.T) {
	argvFile := fakeJuno(t)
	for _, tc := range []struct {
		what string
		args map[string]any
		want string
	}{
		{"path escape", map[string]any{"name": "../escape", "command": []string{"id"}}, "cell name"},
		{"empty name", map[string]any{"name": "", "command": []string{"id"}}, "cell name"},
		{"long name", map[string]any{"name": strings.Repeat("a", 65), "command": []string{"id"}}, "cell name"},
		{"bad preset", map[string]any{"name": "c1", "preset": "daemon", "command": []string{"id"}}, "preset"},
		{"bad backend", map[string]any{"name": "c1", "backend": "vm", "command": []string{"id"}}, "backend"},
		{"relative workspace", map[string]any{"name": "c1", "workspace": "sub/dir", "command": []string{"id"}}, "absolute"},
		{"no command", map[string]any{"name": "c1"}, "command"},
	} {
		text, isErr := call(t, "juno_run", tc.args)
		if !isErr {
			t.Errorf("%s: accepted: %s", tc.what, text)
			continue
		}
		if !strings.Contains(text, tc.want) {
			t.Errorf("%s: %q, want the word %q", tc.what, text, tc.want)
		}
	}
	if _, err := os.Stat(argvFile); err == nil {
		t.Error("a refused run still reached juno")
	}
}

// A failing juno is a tool error carrying its stderr.
func TestJunoFailure(t *testing.T) {
	fakeJuno(t)
	t.Setenv("JUNO_FAIL", "1")
	text, isErr := call(t, "juno_status", map[string]any{"name": "c1"})
	if !isErr {
		t.Fatalf("a failed juno accepted: %s", text)
	}
	if !strings.Contains(text, "not running") || !strings.Contains(text, "exit 3") {
		t.Errorf("error %q lacks juno's stderr and its exit status", text)
	}
}

// juno_exec reports the exit status of the command, and cuts a 100000-byte
// stream to the cap, saying that it did.
func TestExecTruncates(t *testing.T) {
	fakeJuno(t)
	text, isErr := call(t, "juno_exec", map[string]any{
		"name": "c1", "command": []string{"seq", "1", "100000"}})
	if isErr {
		t.Fatalf("exec refused: %s", text)
	}
	var v struct {
		Exit      int    `json:"exit"`
		Stdout    string `json:"stdout"`
		Stderr    string `json:"stderr"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	if v.Exit != 0 {
		t.Errorf("exit %d", v.Exit)
	}
	if len(v.Stdout) != 65536 {
		t.Errorf("stdout is %d bytes, want the 65536 cap", len(v.Stdout))
	}
	if !v.Truncated {
		t.Error("truncated not set on a cut stream")
	}
}

// logs keeps the last lines asked for.
func TestLogsTail(t *testing.T) {
	fakeJuno(t)
	text, isErr := call(t, "juno_logs", map[string]any{"name": "c1"})
	if isErr {
		t.Fatalf("logs refused: %s", text)
	}
	lines := strings.Split(plain(t, text), "\n")
	if len(lines) != 200 {
		t.Errorf("default kept %d lines, want 200", len(lines))
	}
	if lines[len(lines)-1] != "line 300" {
		t.Errorf("last line %q", lines[len(lines)-1])
	}

	text, isErr = call(t, "juno_logs", map[string]any{"name": "c1", "lines": 3})
	if isErr {
		t.Fatalf("logs refused: %s", text)
	}
	if lines := strings.Split(plain(t, text), "\n"); len(lines) != 3 || lines[0] != "line 298" {
		t.Errorf("lines=3 kept %v", lines)
	}
}

// stop and rm pass their own words through.
func TestStopAndRm(t *testing.T) {
	argvFile := fakeJuno(t)
	if text, isErr := call(t, "juno_stop", map[string]any{"name": "c1", "time_s": 10}); isErr {
		t.Errorf("stop refused: %s", text)
	}
	if got, want := lastArgv(t, argvFile), "stop c1 --time 10"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	if text, isErr := call(t, "juno_stop", map[string]any{"name": "c1"}); isErr {
		t.Errorf("stop refused: %s", text)
	}
	if got, want := lastArgv(t, argvFile), "stop c1"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	if text, isErr := call(t, "juno_rm", map[string]any{"name": "c1", "force": true}); isErr {
		t.Errorf("rm refused: %s", text)
	}
	if got, want := lastArgv(t, argvFile), "rm -f c1"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
}

// snapshot answers with the parsed JSON of the CLI.
func TestSnapshot(t *testing.T) {
	argvFile := fakeJuno(t)
	text, isErr := call(t, "juno_snapshot", map[string]any{"name": "c1", "tag": "before"})
	if isErr {
		t.Fatalf("snapshot refused: %s", text)
	}
	if got, want := lastArgv(t, argvFile), "snapshot c1 before --json"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	if v["name"] != "x" {
		t.Errorf("parsed: %v", v)
	}
}

// status and list hand the CLI's own words back.
func TestStatusAndList(t *testing.T) {
	argvFile := fakeJuno(t)
	text, isErr := call(t, "juno_status", map[string]any{"name": "c1"})
	if isErr {
		t.Fatalf("status refused: %s", text)
	}
	if got := plain(t, text); got != "cell c1: running" {
		t.Errorf("status %q", got)
	}
	if got, want := lastArgv(t, argvFile), "status c1"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}

	text, isErr = call(t, "juno_list", map[string]any{})
	if isErr {
		t.Fatalf("list refused: %s", text)
	}
	if got, want := lastArgv(t, argvFile), "ps --json"; got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("list is not JSON: %v\n%s", err, text)
	}
}

// The server announces itself as juno.
func TestServerInfo(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := newServer(inR, outW)
	done := make(chan struct{})
	go func() { s.Run(); close(done) }()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("server did not stop")
		}
		outW.Close()
		outR.Close()
	})
	w := bufio.NewWriter(inW)
	sc := bufio.NewScanner(outR)
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(string(req) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	for sc.Scan() {
		var r map[string]any
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		res, _ := r["result"].(map[string]any)
		if res == nil {
			continue
		}
		info := res["serverInfo"].(map[string]any)
		if info["name"] != serverName || info["version"] != serverVersion {
			t.Errorf("serverInfo %v", info)
		}
		if res["protocolVersion"] != mcpserver.ProtoVersion {
			t.Errorf("protocolVersion %v", res["protocolVersion"])
		}
		return
	}
	t.Fatal("no answer to initialize")
}

// toolRun and toolExec are called directly too: the error text is the tool's.
func TestExecRejectsBadTimeout(t *testing.T) {
	fakeJuno(t)
	if _, err := toolExec([]byte(`{"name":"c1","command":["true"],"timeout_s":5000}`)); err == nil {
		t.Error("a timeout over 1800 accepted")
	} else if !strings.Contains(err.Error(), "1800") {
		t.Errorf("error %q", err)
	}
	if _, err := toolExec([]byte(`{"name":"../nope","command":["true"]}`)); err == nil {
		t.Error("a bad cell name accepted")
	}
}
