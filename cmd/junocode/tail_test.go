// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// tWant is the expected printed line of one stored record.
func tWant(t *testing.T, line string) string {
	t.Helper()
	var r rec
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		t.Fatal(err)
	}
	return eventLine(r)
}

// printTail prints only the last n records and reports where a follow
// starts: the end of the file.
func TestTailLastN(t *testing.T) {
	root := waitRoot(t)
	base := int64(1700000000000)
	lines := []string{
		trec(base, "user", map[string]any{"text": "go"}),
		trec(base+1000, "tool_call", map[string]any{"id": "c1", "name": "read", "args": map[string]any{"filePath": "a"}}),
		trec(base+2000, "tool_result", map[string]any{"id": "c1", "name": "read", "ok": true, "summary": "12 lines", "ms": 5}),
		trec(base+3000, "approval", map[string]any{"id": "ap1", "call": "c1", "class": "write", "summary": "edit README.md"}),
		trec(base+4000, "turn_end", map[string]any{"reason": "final", "steps": 3}),
	}
	path := writeTx(t, root, waitID, lines...)

	var buf bytes.Buffer
	off, err := printTail(&buf, path, 2)
	if err != nil {
		t.Fatalf("printTail: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if off != fi.Size() {
		t.Errorf("off = %d, want file size %d", off, fi.Size())
	}
	want := []string{tWant(t, lines[3]), tWant(t, lines[4])}
	got := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("got %d lines %q, want %d %q", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
	// the three earlier records were not printed
	first := tWant(t, lines[0])
	if strings.Contains(buf.String(), first) {
		t.Errorf("first record printed: %q", first)
	}
}

// follow keeps printing appended records until the exit record ends the
// session.
func TestTailFollowPicksUpAppend(t *testing.T) {
	root := waitRoot(t)
	base := int64(1700000000000)
	path := writeTx(t, root, waitID,
		trec(base, "user", map[string]any{"text": "go"}))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	tail := &tailer{path: path, off: fi.Size()}

	var buf bytes.Buffer
	stop := make(chan struct{})
	defer close(stop)
	done := make(chan struct{})
	go func() {
		follow(tail, &buf, stop)
		close(done)
	}()

	early := trec(base+1000, "assistant", map[string]any{"text": "working on it"})
	appendTx(t, path, early)
	last := trec(base+2000, "exit", map[string]any{"state": "done", "code": 0})
	appendTx(t, path, last)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("follow did not return within 2s")
	}
	for _, want := range []string{tWant(t, early), tWant(t, last)} {
		if !strings.Contains(buf.String(), want+"\n") {
			t.Errorf("missing %q in %q", want, buf.String())
		}
	}
	// the record written before follow started stays out
	if strings.Contains(buf.String(), tWant(t, trec(base, "user", map[string]any{"text": "go"}))) {
		t.Error("printed a record from before the follow start")
	}
}
