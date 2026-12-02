// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/daemon"
	"github.com/JunoVM/junocode/internal/store"
)

// captureStdout returns what fn writes to standard output.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	fn()
	os.Stdout = old
	w.Close()
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// `junocode list` shows the cells of each session next to it, as the
// daemon got them from a fake juno.
func TestListShowsCellNames(t *testing.T) {
	d, err := os.MkdirTemp("/tmp", "jp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	t.Setenv("XDG_RUNTIME_DIR", d)
	t.Setenv("XDG_DATA_HOME", d)
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("JUNOCODE_NO_AUTOSTART", "")
	juno := filepath.Join(d, "juno")
	script := `#!/bin/sh
case "$1" in
ps) printf '{"ok":true,"cells":[{"name":"jc-deadbeef","state":"running"},{"name":"jc-deadbeef-n1","state":"running"},{"name":"jc-llm","state":"running"}]}' ;;
*) printf '{"ok":true}\n' ;;
esac
`
	if err := os.WriteFile(juno, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	dirs, err := store.DefaultDirs()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []store.Meta{
		{ID: "deadbeef", Kind: "shell", Cwd: "/src", Cell: "jc-deadbeef", State: "exited", Created: 1},
		{ID: "00000000", Kind: "shell", Cwd: "/srv", Cell: "jc-00000000", State: "exited", Created: 2},
	} {
		if err := dirs.SaveMeta(m); err != nil {
			t.Fatal(err)
		}
	}
	cfg := store.DefaultConfig()
	cfg.JunoBin = juno
	srv, err := daemon.New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	defer srv.Close()

	out := captureStdout(t, func() {
		if err := run([]string{"list"}); err != nil {
			t.Error(err)
		}
	})
	var with, without string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "deadbeef"):
			with = line
		case strings.HasPrefix(line, "00000000"):
			without = line
		}
	}
	if !strings.Contains(with, "jc-deadbeef jc-deadbeef-n1") {
		t.Errorf("cells missing from %q", with)
	}
	if strings.Contains(with, "jc-llm") {
		t.Errorf("a route cell in %q", with)
	}
	if strings.Contains(without, "jc-") || strings.HasSuffix(without, " ") {
		t.Errorf("cell column on a session with none: %q", without)
	}
}
