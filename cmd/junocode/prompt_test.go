// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpandAtPlain(t *testing.T) {
	got, err := expandAt("just a line", "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	if got != "just a line" {
		t.Fatalf("got %q", got)
	}
	// prose mentions are left alone
	got, err = expandAt("ping @you later", "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	if got != "ping @you later" {
		t.Fatalf("got %q", got)
	}
}

func TestExpandAtAttaches(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("AAA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("BBB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := expandAt("review @a.txt and @sub/b.txt", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "review @a.txt and @sub/b.txt\n\n") {
		t.Fatalf("text not kept: %q", got)
	}
	if !strings.Contains(got, "[a.txt]\nAAA") {
		t.Fatalf("missing a.txt block: %q", got)
	}
	if !strings.Contains(got, "[sub/b.txt]\nBBB") {
		t.Fatalf("missing b.txt block: %q", got)
	}
	// an absolute path works too
	got, err = expandAt("see @"+filepath.Join(dir, "a.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "[") || !strings.Contains(got, "AAA") {
		t.Fatalf("absolute attach failed: %q", got)
	}
}

func TestExpandAtMissing(t *testing.T) {
	dir := t.TempDir()
	if _, err := expandAt("look @no/such/file.txt", dir); err == nil {
		t.Fatal("want an error for a missing path")
	} else if !strings.Contains(err.Error(), "no/such/file.txt") {
		t.Fatalf("error = %v", err)
	}
	// a bare word that is not a file is prose, not an attachment
	if _, err := expandAt("hi @bob", dir); err != nil {
		t.Fatalf("prose mention errored: %v", err)
	}
}

func TestExpandAtCapsContent(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 0; i < attachLines+100; i++ {
		b.WriteString("line\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := expandAt("@big.txt", dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(got, "line\n"); n > attachLines {
		t.Fatalf("attached %d lines, cap is %d", n, attachLines)
	}
	// a wide file is cut at attachBytes
	if err := os.WriteFile(filepath.Join(dir, "wide.txt"), []byte(strings.Repeat("x", attachBytes+4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = expandAt("@wide.txt", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > attachBytes+128 {
		t.Fatalf("attached %d bytes, cap is %d", len(got), attachBytes)
	}
}

func TestCompleterCommands(t *testing.T) {
	c := &completer{
		cwd:    func() string { return t.TempDir() },
		skills: func() []string { return nil },
	}
	got := c.complete(":co", 3)
	want := []string{":compact"}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("colon completion = %v", got)
	}
	got = c.complete("/he", 3)
	if len(got) != 1 || got[0] != "/help" {
		t.Fatalf("slash completion = %v", got)
	}
	// ":quit" is offered alongside ":q"
	got = c.complete(":q", 2)
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, ":q") || !strings.Contains(joined, ":quit") {
		t.Fatalf("alias completion = %v", got)
	}
}

func TestCompleterPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &completer{
		cwd:    func() string { return dir },
		skills: func() []string { return nil },
	}
	// a relative directory prefix
	got := c.complete("src/ma", 6)
	if len(got) != 1 || got[0] != "src/main.go" {
		t.Fatalf("relative completion = %v", got)
	}
	// a bare token lists cwd entries, directories with a slash, hidden
	// files only when asked for
	got = c.complete("Mak", 3)
	if len(got) != 1 || got[0] != "Makefile" {
		t.Fatalf("cwd completion = %v", got)
	}
	got = c.complete("s", 1)
	if len(got) != 1 || got[0] != "src/" {
		t.Fatalf("dir completion = %v", got)
	}
	got = c.complete(".h", 2)
	if len(got) != 1 || got[0] != ".hidden" {
		t.Fatalf("hidden completion = %v", got)
	}
	// an absolute token
	got = c.complete(filepath.Join(dir, "Mak"), len(filepath.Join(dir, "Mak")))
	if len(got) != 1 || got[0] != filepath.Join(dir, "Makefile") {
		t.Fatalf("absolute completion = %v", got)
	}
}

func TestCompleterSkills(t *testing.T) {
	dir := t.TempDir()
	c := &completer{
		cwd: func() string { return dir },
		skills: func() []string {
			return []string{"review: read and review code", "release: cut a release"}
		},
	}
	got := c.complete("rel", 3)
	if len(got) != 1 || got[0] != "release" {
		t.Fatalf("skill completion = %v", got)
	}
	got = c.complete("re", 2)
	if len(got) != 2 {
		t.Fatalf("skill completion = %v", got)
	}
}
