// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"strings"
	"testing"
)

// since is how jobs output reads on from an offset: the head, the tail, and
// what the buffer had to drop in between.
func TestCapBufSince(t *testing.T) {
	c := capBuf{max: 8}
	c.Write([]byte("0123456789abcdef"))
	m8 := "[... 8 bytes of output dropped ...]"
	for _, tc := range []struct {
		after int
		text  string
		note  string
	}{
		{0, "0123\n" + m8 + "\ncdef", ""},
		{-1, "0123\n" + m8 + "\ncdef", ""},
		{2, "23\n" + m8 + "\ncdef", ""},
		{4, "cdef", m8},
		{10, "cdef", "[... 2 bytes of output dropped ...]"},
		{12, "cdef", ""},
		{14, "ef", ""},
		{16, "", ""},
		{99, "", ""},
	} {
		text, note := c.since(tc.after)
		if text != tc.text || note != tc.note {
			t.Errorf("since(%d) = %q, %q; want %q, %q", tc.after, text, note, tc.text, tc.note)
		}
	}
	// a buffer that dropped nothing is contiguous
	s := capBuf{max: 32}
	s.Write([]byte("hello"))
	if text, note := s.since(2); text != "llo" || note != "" {
		t.Errorf("since(2) = %q, %q", text, note)
	}
	if text, _ := s.since(5); text != "" {
		t.Errorf("since(5) = %q", text)
	}
}

// A subagent's bash refuses background=true: its job would run on in the
// slot after the subagent is gone, with nobody left to read it.
func TestSubagentNoBackgroundJobs(t *testing.T) {
	a := New(Config{Workspace: t.TempDir(), CheckpointDir: t.TempDir()})
	c := a.newChild("s1", true, "do it", defSubSteps, 0, "")
	_, _, _, err := c.tools["bash"].prepare(context.Background(), "c1", []byte(`{"command":"true","background":true}`))
	if err == nil || !strings.Contains(err.Error(), "no background jobs") {
		t.Fatalf("background: %v", err)
	}
	_, _, _, err = c.tools["bash"].prepare(context.Background(), "c2", []byte(`{"command":"true","network":true}`))
	if err == nil || !strings.Contains(err.Error(), "no network") {
		t.Fatalf("network: %v", err)
	}
	// a plain run still passes through
	class, _, run, err := c.tools["bash"].prepare(context.Background(), "c3", []byte(`{"command":"true"}`))
	if err != nil || class != "run" || run == nil {
		t.Fatalf("plain run: class %q, err %v", class, err)
	}
	if c.tools["jobs"] != nil {
		t.Fatal("subagent got the jobs tool")
	}
}
