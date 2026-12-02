// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
)

func recallAgent(t *testing.T) (*agent.Agent, string) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "widget.go"), []byte("package w\n\nfunc FrobnicateWidget() {}\n"), 0o644)
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), SB: l, Spawner: l, Tx: &txLog{},
		HyperDir: t.TempDir(), SessionsDir: t.TempDir(), CoreTools: true})
	return a, ws
}

func TestRecallAndNoteTools(t *testing.T) {
	a, _ := recallAgent(t)
	run := func(name, args string) (string, error) {
		_, _, f, err := a.Prepare(name, "1", args)
		if err != nil {
			return "", err
		}
		return f(t.Context())
	}
	out, err := run("recall", `{"query":"frobnicate widget"}`)
	if err != nil || !strings.Contains(out, "file:widget.go") || !strings.Contains(out, "3: func FrobnicateWidget") {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := run("note", `{"id":"file:widget.go","meaning":"the quux widget"}`); err != nil {
		t.Fatal(err)
	}
	out, _ = run("recall", `{"query":"quux"}`)
	if !strings.Contains(out, "meaning: the quux widget") {
		t.Fatalf("%q", out)
	}
	if _, err := run("recall", `{"query":"x","k":21}`); err == nil {
		t.Fatal("k over 20 accepted")
	}
	if _, err := run("note", `{"id":"file:none","meaning":"x"}`); err == nil {
		t.Fatal("unknown id accepted")
	}
	if class, _, _, _ := a.Prepare("recall", "1", `{"query":"x"}`); class != "" {
		t.Fatalf("class %q", class)
	}
}
