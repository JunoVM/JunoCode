// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProjectInstructions(t *testing.T) {
	ws := t.TempDir()
	if n, _ := loadProjectInstructions(ws); n != "" {
		t.Fatal("found none expected")
	}
	put(t, filepath.Join(ws, "AGENTS.md"), "agents")
	if n, s := loadProjectInstructions(ws); n != "AGENTS.md" || s != "agents" {
		t.Fatal(n, s)
	}
	put(t, filepath.Join(ws, "JUNOCODE.md"), "juno")
	if n, s := loadProjectInstructions(ws); n != "JUNOCODE.md" || s != "juno" {
		t.Fatal(n, s)
	}
	put(t, filepath.Join(ws, "JUNOCODE.md"), strings.Repeat("x", maxProjectBytes+10))
	_, s := loadProjectInstructions(ws)
	if !strings.HasSuffix(s, "[truncated at 32 KiB]") || len(s) > maxProjectBytes+40 {
		t.Fatal("not capped", len(s))
	}
	p := buildPrompt("base", "JUNOCODE.md", "juno", nil)
	if !strings.Contains(p, "# Project instructions") || !strings.Contains(p, "juno") {
		t.Fatal(p)
	}
}

func TestSkillsPrecedenceAndTool(t *testing.T) {
	ws, cfg := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	put(t, filepath.Join(cfg, "junocode", "secrets"), "SECRET")
	put(t, filepath.Join(cfg, "junocode", "skills", "a.md"), "\n# user a\nbody")
	put(t, filepath.Join(cfg, "junocode", "skills", "b.md"), "user b")
	put(t, filepath.Join(ws, ".junocode", "skills", "a.md"), "ws a\nbody")
	put(t, filepath.Join(ws, ".junocode", "skills", "big.md"), strings.Repeat("y", maxSkillBytes+5))
	put(t, filepath.Join(ws, ".junocode", "skills", "note.txt"), "no")
	a := New(Config{Workspace: ws})
	got := map[string]string{}
	for _, s := range a.Skills() {
		got[s.Name] = s.Desc
	}
	if len(got) != 3 || got["a"] != "ws a" || got["b"] != "user b" || got["big"] == "" {
		t.Fatal(got)
	}
	if !strings.Contains(a.msgs[0].Content, "- a: ws a") || strings.Contains(a.msgs[0].Content, "body") {
		t.Fatal(a.msgs[0].Content)
	}
	_, _, run, err := a.tools["skill"].prepare(context.Background(), "t1", []byte(`{"name":"a"}`))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := run(context.Background()); err != nil || s != "ws a\nbody" {
		t.Fatal(s, err)
	}
	_, _, run, _ = a.tools["skill"].prepare(context.Background(), "t1", []byte(`{"name":"big"}`))
	if s, _ := run(context.Background()); !strings.HasSuffix(s, "[truncated at 64 KiB]") || len(s) > maxSkillBytes+40 {
		t.Fatal("not capped")
	}
	_, _, run, _ = a.tools["skill"].prepare(context.Background(), "t1", []byte(`{"name":"zzz"}`))
	if _, err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "a, b, big") {
		t.Fatal(err)
	}
}

func TestSkillsNoSymlinkEscape(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	os.WriteFile(filepath.Join(outside, "key.md"), []byte("SECRET"), 0o600)
	os.MkdirAll(filepath.Join(ws, ".junocode"), 0o755)
	os.Symlink(outside, filepath.Join(ws, ".junocode", "skills"))
	if s := loadSkills(ws); len(s) != 0 {
		t.Fatalf("dir symlink followed: %v", s)
	}
	os.Remove(filepath.Join(ws, ".junocode", "skills"))
	os.MkdirAll(filepath.Join(ws, ".junocode", "skills"), 0o755)
	os.Symlink(filepath.Join(outside, "key.md"), filepath.Join(ws, ".junocode", "skills", "k.md"))
	os.Symlink(filepath.Join(outside, "key.md"), filepath.Join(ws, "JUNOCODE.md"))
	if s := loadSkills(ws); len(s) != 0 {
		t.Fatalf("file symlink followed: %v", s)
	}
	if n, txt := loadProjectInstructions(ws); n != "" || txt != "" {
		t.Fatalf("project symlink followed: %q", txt)
	}
}
