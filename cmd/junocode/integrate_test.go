// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// integEnv points XDG_CONFIG_HOME at a fresh dir and returns it plus a
// fresh bin dir holding an executable junocode-mcp.
func integEnv(t *testing.T) (xdg, bin string) {
	t.Helper()
	xdg = t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	bin = t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "junocode-mcp"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return xdg, bin
}

// integRun runs the subcommand and returns its exit code and stdout.
func integRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	code := 0
	out := captureStdout(t, func() { code = runIntegrate(args) })
	return code, out
}

// integInstalled counts the command files junocode installed under dir.
func integInstalled(t *testing.T, dir string) int {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "junocode-") && strings.HasSuffix(e.Name(), ".md") {
			n++
		}
	}
	return n
}

// A fresh install writes the seven command files, the guidance file and
// a config that resolves every placeholder.
func TestIntegrateFreshInstall(t *testing.T) {
	xdg, bin := integEnv(t)
	target := filepath.Join(xdg, "opencode")
	if code, out := integRun(t, "opencode", "--bin", bin); code != 0 {
		t.Fatalf("exit %d, want 0; %s", code, out)
	}
	if n := integInstalled(t, filepath.Join(target, "command")); n != 7 {
		t.Errorf("%d command files, want 7", n)
	}
	if _, err := os.Stat(filepath.Join(target, "junocode", "junocode.md")); err != nil {
		t.Errorf("junocode.md: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(target, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("opencode.json: %v", err)
	}
	for _, want := range []string{
		filepath.Join(bin, "junocode-mcp"),
		filepath.Join(target, "junocode", "junocode.md"),
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("opencode.json lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "JUNOCODE_") {
		t.Errorf("placeholder left in opencode.json:\n%s", b)
	}
}

// An existing config keeps everything: our entry joins the other server,
// the original is backed up once, and a second install adds no duplicate.
func TestIntegrateExistingConfig(t *testing.T) {
	xdg, bin := integEnv(t)
	target := filepath.Join(xdg, "opencode")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(target, "opencode.json")
	orig := `{"theme":"x","mcp":{"other":{"type":"local","command":["y"]}}}`
	if err := os.WriteFile(cfgPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := integRun(t, "opencode", "--bin", bin); code != 0 {
		t.Fatalf("install: exit %d, want 0; %s", code, out)
	}
	read := func() map[string]any {
		t.Helper()
		b, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("opencode.json: %v", err)
		}
		return m
	}
	check := func(m map[string]any) {
		t.Helper()
		if m["theme"] != "x" {
			t.Errorf("theme = %v, want x", m["theme"])
		}
		mcp, _ := m["mcp"].(map[string]any)
		if _, ok := mcp["other"]; !ok {
			t.Errorf("mcp.other dropped: %v", mcp)
		}
		ours, _ := mcp["junocode"].(map[string]any)
		if ours == nil {
			t.Fatalf("mcp.junocode missing: %v", m)
		}
		cmd, _ := ours["command"].([]any)
		if len(cmd) != 1 || cmd[0] != filepath.Join(bin, "junocode-mcp") {
			t.Errorf("command = %v, want %s/junocode-mcp", cmd, bin)
		}
		instr, _ := m["instructions"].([]any)
		want := filepath.Join(target, "junocode", "junocode.md")
		if len(instr) != 1 || instr[0] != want {
			t.Errorf("instructions = %v, want [%s]", instr, want)
		}
	}
	check(read())
	bak, err := os.ReadFile(cfgPath + ".junocode-bak")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if string(bak) != orig {
		t.Errorf("backup = %q, want %q", bak, orig)
	}
	if code, out := integRun(t, "opencode", "--bin", bin); code != 0 {
		t.Fatalf("second install: exit %d, want 0; %s", code, out)
	}
	check(read()) // still exactly one instructions entry
}

// A .jsonc config is printed, never edited; the command files still land.
func TestIntegrateJSONCLeftAlone(t *testing.T) {
	xdg, bin := integEnv(t)
	target := filepath.Join(xdg, "opencode")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	jsonc := filepath.Join(target, "opencode.jsonc")
	orig := "// opencode config with comments\n{\n  \"theme\": \"x\"\n}\n"
	if err := os.WriteFile(jsonc, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := integRun(t, "opencode", "--bin", bin)
	if code != 0 {
		t.Fatalf("exit %d, want 0; %s", code, out)
	}
	if !strings.Contains(out, jsonc) || !strings.Contains(out, "add these entries by hand") {
		t.Errorf("output lacks the by-hand entries: %s", out)
	}
	b, err := os.ReadFile(jsonc)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != orig {
		t.Errorf("opencode.jsonc changed:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(target, "opencode.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("opencode.json created: %v", err)
	}
	if n := integInstalled(t, filepath.Join(target, "command")); n != 7 {
		t.Errorf("%d command files, want 7", n)
	}
}

// --project puts the files under DIR/.opencode and the config in DIR.
func TestIntegrateProject(t *testing.T) {
	xdg, bin := integEnv(t)
	dir := t.TempDir()
	code, out := integRun(t, "opencode", "--bin", bin, "--project", dir)
	if code != 0 {
		t.Fatalf("exit %d, want 0; %s", code, out)
	}
	target := filepath.Join(dir, ".opencode")
	if n := integInstalled(t, filepath.Join(target, "command")); n != 7 {
		t.Errorf("%d command files under %s, want 7", n, target)
	}
	if _, err := os.Stat(filepath.Join(target, "junocode", "junocode.md")); err != nil {
		t.Errorf("junocode.md: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("opencode.json: %v", err)
	}
	if !strings.Contains(string(b), filepath.Join(target, "junocode", "junocode.md")) {
		t.Errorf("config lacks the project instructions path:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(xdg, "opencode")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user config dir created anyway: %v", err)
	}
}

// --remove takes the install back out: our entries and our files go,
// everything else and the backup stay.
func TestIntegrateRemove(t *testing.T) {
	xdg, bin := integEnv(t)
	target := filepath.Join(xdg, "opencode")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(target, "opencode.json")
	orig := `{"theme":"x","mcp":{"other":{"type":"local","command":["y"]}}}`
	if err := os.WriteFile(cfgPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := integRun(t, "opencode", "--bin", bin); code != 0 {
		t.Fatalf("install: exit %d, want 0; %s", code, out)
	}
	if code, out := integRun(t, "opencode", "--bin", bin, "--remove"); code != 0 {
		t.Fatalf("remove: exit %d, want 0; %s", code, out)
	}
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("opencode.json: %v", err)
	}
	if m["theme"] != "x" {
		t.Errorf("theme = %v, want x", m["theme"])
	}
	mcp, _ := m["mcp"].(map[string]any)
	if _, ok := mcp["other"]; !ok {
		t.Errorf("mcp.other dropped: %v", mcp)
	}
	if _, ok := mcp["junocode"]; ok {
		t.Errorf("mcp.junocode still there: %v", mcp)
	}
	if _, ok := m["instructions"]; ok {
		t.Errorf("instructions still there: %v", m["instructions"])
	}
	if n := integInstalled(t, filepath.Join(target, "command")); n != 0 {
		t.Errorf("%d command files left, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(target, "junocode")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("share dir left: %v", err)
	}
	bak, err := os.ReadFile(cfgPath + ".junocode-bak")
	if err != nil || string(bak) != orig {
		t.Errorf("backup = %q, %v; want the original", bak, err)
	}
}

// --dry-run prints the actions and touches nothing.
func TestIntegrateDryRun(t *testing.T) {
	xdg, bin := integEnv(t)
	target := filepath.Join(xdg, "opencode")
	code, out := integRun(t, "opencode", "--bin", bin, "--dry-run")
	if code != 0 {
		t.Fatalf("exit %d, want 0; %s", code, out)
	}
	if !strings.Contains(out, "write "+filepath.Join(target, "command")) {
		t.Errorf("no write lines printed:\n%s", out)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists after --dry-run: %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(xdg, "opencode.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config written: %v", err)
	}
}

// The installed command files are exactly the plugin's, renamed.
func TestIntegrateCommandFilesMatchPlugin(t *testing.T) {
	got := map[string]bool{}
	ents, err := os.ReadDir(filepath.Join("..", "..", "integrations", "opencode", "command"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		name := strings.TrimPrefix(e.Name(), "junocode-")
		if name == e.Name() {
			t.Errorf("%s lacks the junocode- prefix", e.Name())
			continue
		}
		got[name] = true
	}
	want := map[string]bool{}
	ents, err = os.ReadDir(filepath.Join("..", "..", "plugin", "commands"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		want[e.Name()] = true
	}
	for name := range want {
		if !got[name] {
			t.Errorf("integrations/opencode/command has no junocode-%s", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("plugin/commands has no %s", name)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d installed files, %d plugin commands", len(got), len(want))
	}
}

// Only opencode is a tool, and the exit codes are 1 error, 2 usage.
func TestIntegrateUsage(t *testing.T) {
	if code, _ := integRun(t, "claude"); code != 2 {
		t.Errorf("unknown tool: exit %d, want 2", code)
	}
	if code, _ := integRun(t); code != 2 {
		t.Errorf("no tool: exit %d, want 2", code)
	}
	xdg, _ := integEnv(t)
	if code, _ := integRun(t, "opencode"); code != 1 {
		t.Errorf("no junocode-mcp: exit %d, want 1", code)
	}
	if _, err := os.Stat(filepath.Join(xdg, "opencode")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("target created: %v", err)
	}
}

// juno-mcp next to junocode-mcp adds mcp.juno; --remove takes it out
// again, but a juno entry the user pointed elsewhere stays.
func TestIntegrateJunoServer(t *testing.T) {
	xdg, bin := integEnv(t)
	if err := os.WriteFile(filepath.Join(bin, "juno-mcp"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(xdg, "opencode", "opencode.json")
	if code, out := integRun(t, "opencode", "--bin", bin); code != 0 {
		t.Fatalf("install: exit %d; %s", code, out)
	}
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	mcp, _ := m["mcp"].(map[string]any)
	juno, _ := mcp["juno"].(map[string]any)
	cmd, _ := juno["command"].([]any)
	if len(cmd) != 1 || cmd[0] != filepath.Join(bin, "juno-mcp") {
		t.Fatalf("mcp.juno = %v", mcp["juno"])
	}
	if code, out := integRun(t, "opencode", "--bin", bin, "--remove"); code != 0 {
		t.Fatalf("remove: exit %d; %s", code, out)
	}
	if b, _ = os.ReadFile(cfgPath); strings.Contains(string(b), "juno-mcp") {
		t.Errorf("juno entry left:\n%s", b)
	}
	other := `{"mcp":{"juno":{"type":"local","command":["/opt/x/juno-server"]}}}`
	if err := os.WriteFile(cfgPath, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := integRun(t, "opencode", "--bin", bin, "--remove"); code != 0 {
		t.Fatalf("remove: exit %d; %s", code, out)
	}
	if b, _ = os.ReadFile(cfgPath); !strings.Contains(string(b), "juno-server") {
		t.Errorf("foreign juno entry removed:\n%s", b)
	}
}

// --remove on a config the install created deletes it once only the schema
// is left.
func TestIntegrateRemoveOwnConfig(t *testing.T) {
	xdg, bin := integEnv(t)
	cfgPath := filepath.Join(xdg, "opencode", "opencode.json")
	if code, out := integRun(t, "opencode", "--bin", bin); code != 0 {
		t.Fatalf("install: exit %d; %s", code, out)
	}
	if code, out := integRun(t, "opencode", "--bin", bin, "--remove"); code != 0 {
		t.Fatalf("remove: exit %d; %s", code, out)
	}
	if _, err := os.Stat(cfgPath); !errors.Is(err, os.ErrNotExist) {
		b, _ := os.ReadFile(cfgPath)
		t.Errorf("opencode.json left (%v):\n%s", err, b)
	}
}
