// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"fmt"
	"os"
	"testing"
)

// TestMain keeps every test away from the user's real instances: the runs
// directory and the XDG data home point into a fresh temporary directory, so
// no test can read, start or remove anything under ~/.local/share.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "junocode-mcp-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("JUNOCODE_RUNS", dir+"/runs")
	os.Setenv("XDG_DATA_HOME", dir+"/data")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
