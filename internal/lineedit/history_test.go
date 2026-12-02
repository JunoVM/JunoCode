// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package lineedit

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestHistoryPersistsPerWorkspace(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)

	h := LoadHistory("/work/alpha")
	h.Add("make test")
	h.Add("go build")

	// the file lives under the state dir, one workspace per file
	files, err := filepath.Glob(filepath.Join(state, "junocode", "history", "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history files = %v (%v)", files, err)
	}
	// a different workspace gets a different file
	other := LoadHistory("/work/beta")
	other.Add("ls")
	files2, _ := filepath.Glob(filepath.Join(state, "junocode", "history", "*.jsonl"))
	if len(files2) != 2 {
		t.Fatalf("want two history files, got %v", files2)
	}

	// a fresh load returns the entries
	re := LoadHistory("/work/alpha")
	got := re.Entries()
	if len(got) != 2 || got[0] != "make test" || got[1] != "go build" {
		t.Fatalf("reloaded entries = %v", got)
	}
}

func TestHistoryAddSkips(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	h := LoadHistory("/w")
	h.Add("")
	h.Add(strings.Repeat("x", historyEntryMax+1))
	h.Add("keep")
	h.Add("keep") // duplicate of the newest entry
	h.Add("next")
	got := h.Entries()
	if len(got) != 2 || got[0] != "keep" || got[1] != "next" {
		t.Fatalf("entries = %v", got)
	}
}

func TestHistoryCap(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	h := LoadHistory("/w")
	for i := 0; i < historyCap+100; i++ {
		h.Add("entry" + strconv.Itoa(i))
	}
	got := h.Entries()
	if len(got) != historyCap {
		t.Fatalf("kept %d entries, want %d", len(got), historyCap)
	}
	if got[len(got)-1] != "entry"+strconv.Itoa(historyCap+99) {
		t.Fatalf("newest entry = %q", got[len(got)-1])
	}
	if got[0] != "entry"+strconv.Itoa(100) {
		t.Fatalf("oldest entry = %q", got[0])
	}
	// the on-disk file matches
	re := LoadHistory("/w")
	if len(re.Entries()) != historyCap {
		t.Fatalf("reloaded %d entries", len(re.Entries()))
	}
}

func TestHistorySkipsMalformedLines(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	h := LoadHistory("/w")
	h.Add("good")
	dir := filepath.Join(state, "junocode", "history")
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	f, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("not json\n\"also fine\"\n")
	f.Close()

	re := LoadHistory("/w")
	got := re.Entries()
	if len(got) != 2 || got[0] != "good" || got[1] != "also fine" {
		t.Fatalf("entries = %v", got)
	}
}

func TestHistoryInMemoryWithoutStateDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "")
	h := LoadHistory("/w")
	h.Add("a")
	h.Add("b")
	if got := h.Entries(); len(got) != 2 || got[1] != "b" {
		t.Fatalf("entries = %v", got)
	}
}
