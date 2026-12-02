// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// Finding and running the juno CLI. Every call goes through exec.CommandContext:
// no shell, so a cell name or an option is never a word of one.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Cell names are juno's: letters, digits, dot, underscore and dash, one to 64
// of them. Anything else is refused before a word reaches a command line.
var cellName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// checkName refuses anything that is not a cell name.
func checkName(name string) error {
	if !cellName.MatchString(name) {
		return fmt.Errorf("bad cell name %q: want 1 to 64 of letters, digits, '.', '_' and '-'", name)
	}
	return nil
}

// junoBin is the juno to run: $JUNO_BIN, else "juno" next to this binary, else
// PATH.
func junoBin() string {
	if b := os.Getenv("JUNO_BIN"); b != "" {
		return b
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "juno")
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return "juno"
}

// juno runs one subcommand and returns its stdout. A non-zero exit comes back
// as an error carrying juno's stderr, and so does a juno that cannot start.
func juno(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, junoBin(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	what := "juno"
	if len(args) > 0 {
		what = "juno " + args[0]
	}
	if ee, ok := err.(*exec.ExitError); ok {
		msg := stderr.String()
		if i := strings.Index(msg, "\nusage:"); i >= 0 {
			msg = msg[:i] // the error line, not the whole usage text
		}
		msg = strings.TrimSpace(msg)
		if m := jsonErr(stdout.Bytes()); m != "" {
			msg = m // with --json juno reports the error on stdout
		}
		return nil, fmt.Errorf("%s: exit %d: %s", what, ee.ExitCode(), msg)
	}
	return nil, fmt.Errorf("%s: %v", what, err)
}

// junoJSON runs one subcommand with --json and parses its stdout.
func junoJSON(ctx context.Context, args ...string) (any, error) {
	out, err := juno(ctx, args...)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("juno %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return v, nil
}

// jsonErr is the message of a --json error reply, {"ok":false,"err":{...}}.
func jsonErr(out []byte) string {
	var r struct {
		OK  bool `json:"ok"`
		Err struct {
			Code string `json:"code"`
			Msg  string `json:"msg"`
		} `json:"err"`
	}
	if json.Unmarshal(out, &r) != nil || r.OK || r.Err.Msg == "" {
		return ""
	}
	return r.Err.Code + ": " + r.Err.Msg
}
