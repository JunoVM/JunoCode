// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The argument dispatch: the agent chat first, the smart shell behind
// `shell`, and the pre-rename spellings still accepted.
func TestDispatch(t *testing.T) {
	for _, tc := range []struct {
		prog string
		args []string
		cmd  string
		rest []string
	}{
		{"junocode", nil, "agent", nil},
		{"junocode", []string{"-C", "dir"}, "agent", []string{"-C", "dir"}},
		{"junocode", []string{"deadbeef"}, "agent", []string{"deadbeef"}},
		{"junocode", []string{"-C", "dir", "deadbeef"}, "agent", []string{"-C", "dir", "deadbeef"}},
		{"junocode", []string{"agent", "-C", "dir"}, "agent", []string{"-C", "dir"}},
		{"junocode", []string{"shell"}, "shell", nil},
		{"junocode", []string{"shell", "-C", "dir"}, "shell", []string{"-C", "dir"}},
		{"junocode", []string{"new", "-kind", "agent"}, "shell", []string{"-kind", "agent"}},
		{"junocode", []string{"attach", "ab"}, "attach", []string{"ab"}},
		{"junocode", []string{"list"}, "list", nil},
		{"junocode", []string{"kill", "-purge", "ab"}, "kill", []string{"-purge", "ab"}},
		{"junocode", []string{"wait", "--root", "r", "ab"}, "wait", []string{"--root", "r", "ab"}},
		{"junocode", []string{"help"}, "help", nil},
		{"junocode", []string{"-h"}, "help", nil},
		// the compatibility symlink: its name opens the smart shell
		{"juno-shell", nil, "shell", nil},
		{"juno-shell", []string{"-C", "dir"}, "shell", []string{"-C", "dir"}},
		{"juno-shell", []string{"agent"}, "agent", nil},
		{"juno-shell", []string{"list"}, "list", nil},
		{"juno-shell", []string{"attach", "ab"}, "attach", []string{"ab"}},
	} {
		cmd, rest := dispatch(tc.prog, tc.args)
		if cmd != tc.cmd || !slices.Equal(rest, tc.rest) {
			t.Errorf("dispatch(%q, %q) = %q, %q; want %q, %q",
				tc.prog, tc.args, cmd, rest, tc.cmd, tc.rest)
		}
	}
}

// make build keeps bin/juno-shell as a symlink to junocode, so old habits
// (juno-shell with no args) keep opening the smart shell.
func TestJunoShellSymlink(t *testing.T) {
	if cmd, _ := dispatch("juno-shell", nil); cmd != "shell" {
		t.Fatalf("juno-shell with no args dispatches to %q, want shell", cmd)
	}
	p := filepath.Join("..", "..", "bin", "juno-shell")
	fi, err := os.Lstat(p)
	if err != nil {
		t.Skip("bin/ not built")
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("bin/juno-shell is not a symlink (run make build)")
	}
	if tgt, err := os.Readlink(p); err != nil || tgt != "junocode" {
		t.Fatalf("bin/juno-shell -> %q, %v; want junocode", tgt, err)
	}
}

// The smart shell banner says how to talk to it.
func TestShellBanner(t *testing.T) {
	for _, want := range []string{"?question asks the agent", "Ctrl-] ? opens it", "exit leaves"} {
		if !strings.Contains(shellBanner, want) {
			t.Errorf("banner %q lacks %q", shellBanner, want)
		}
	}
}
