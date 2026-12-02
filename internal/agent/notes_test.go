// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadNotes(t *testing.T) {
	ws := t.TempDir()
	if s := loadNotes(ws); !strings.HasPrefix(s, "No workspace notes yet") {
		t.Fatalf("missing: %q", s)
	}
	os.MkdirAll(filepath.Join(ws, ".junocode"), 0o755)
	p := filepath.Join(ws, ".junocode", "notes.md")
	os.WriteFile(p, []byte("build with make"), 0o644)
	if s := loadNotes(ws); !strings.HasPrefix(s, "Workspace notes (.junocode/notes.md") || !strings.HasSuffix(s, "build with make") {
		t.Fatalf("present: %q", s)
	}
	os.WriteFile(p, []byte(strings.Repeat("x", maxNotesBytes+10)), 0o644)
	if s := loadNotes(ws); !strings.HasSuffix(s, "[truncated at 8 KiB]") || len(s) > maxNotesBytes+200 {
		t.Fatalf("cap: len %d", len(s))
	}
}

func TestNotesInSystemPrompt(t *testing.T) {
	ws := t.TempDir()
	os.MkdirAll(filepath.Join(ws, ".junocode"), 0o755)
	os.WriteFile(filepath.Join(ws, ".junocode", "notes.md"), []byte("NOTE-MARKER-42"), 0o644)
	a := New(Config{Workspace: ws})
	if !strings.Contains(a.msgs[0].Content, "NOTE-MARKER-42") {
		t.Fatal("notes not in system prompt")
	}
}
