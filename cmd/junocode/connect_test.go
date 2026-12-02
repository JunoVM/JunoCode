// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/daemon"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

func TestConnectShowsDaemonStderr(t *testing.T) {
	d := t.TempDir()
	bin := filepath.Join(d, "fakejunocode")
	os.WriteFile(bin, []byte("#!/bin/sh\necho 'config: unknown key \"run\"' >&2\nexit 1\n"), 0o755)
	t.Setenv("JUNOCODE_BIN", bin)
	t.Setenv("XDG_RUNTIME_DIR", d)
	t.Setenv("XDG_DATA_HOME", d)
	t.Setenv("JUNOCODE_NO_AUTOSTART", "")
	_, err := connect()
	if err == nil || !strings.Contains(err.Error(), `unknown key "run"`) {
		t.Fatalf("err = %v", err)
	}
}

func passiveEnv(t *testing.T) (string, string) {
	d, _ := os.MkdirTemp("/tmp", "jp")
	t.Cleanup(func() { os.RemoveAll(d) })
	marker := filepath.Join(d, "started")
	bin := filepath.Join(d, "fakejunocode")
	os.WriteFile(bin, []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755)
	t.Setenv("JUNOCODE_BIN", bin)
	t.Setenv("JUNOCODE_NO_AUTOSTART", "")
	t.Setenv("XDG_RUNTIME_DIR", d)
	t.Setenv("XDG_DATA_HOME", d)
	return d, marker
}

func TestListNoDaemonStartsNone(t *testing.T) {
	_, marker := passiveEnv(t)
	if err := run([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("list started a daemon")
	}
}

func TestListLeavesDaemonAlone(t *testing.T) {
	_, marker := passiveEnv(t)
	dirs, _ := store.DefaultDirs()
	cfg := store.DefaultConfig()
	cfg.MemFallback = "rlimit"
	srv, err := daemon.New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	defer srv.Close()
	before, err := os.Stat(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(dirs.Socket())
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("socket changed: %v", err)
	}
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatalf("daemon gone: %v", err)
	}
	c.Close()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("list started a daemon")
	}
}
