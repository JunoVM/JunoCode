// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

// Resuming a stored agent session after the daemon restarted: the agent is
// rebuilt from the transcript, the next request carries the earlier user
// message, the resumed turn appends to the same transcript, and a stored
// non-agent session still refuses agent ops.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/session"
	"github.com/JunoVM/junocode/internal/store"
)

// resumeServer starts a daemon over the fake juno with an echo mock (its
// reply quotes the whole request, so a test sees the context sent) and the
// on-host sandbox.
func resumeServer(t *testing.T, pre ...func(*Server)) (*Server, store.Dirs, *proto.Client) {
	t.Helper()
	f := newFakeJuno(t)
	cfg := routeCfg(t, f)
	cfg.Provider = "mock"
	dirs := isolate(t)
	s, err := New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	s.env.NewSandbox = func(id, cwd string) (agent.Sandbox, agent.Spawner) {
		l := agenttest.Local{Dir: cwd}
		return l, l
	}
	for _, f := range pre {
		f(s)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	return s, dirs, c
}

// writeAgentTranscript seeds a stored session's transcript with one finished
// turn: the user asked to remember a marker, the assistant answered.
func writeAgentTranscript(t *testing.T, dirs store.Dirs, m store.Meta, marker string) {
	t.Helper()
	var b strings.Builder
	b.WriteString(`{"ts":1,"kind":"created","cwd":"` + m.Cwd + `","cell":"` + m.Cell + `"}` + "\n")
	b.WriteString(`{"ts":2,"kind":"user","seq":1,"text":"remember ` + marker + `"}` + "\n")
	b.WriteString(`{"ts":3,"kind":"assistant","seq":2,"text":"noted","tools":["bash"]}` + "\n")
	b.WriteString(`{"ts":4,"kind":"tool_call","seq":3,"id":"c1","name":"bash","args":{"command":"echo ` + marker + `"}}` + "\n")
	b.WriteString(`{"ts":5,"kind":"tool_result","seq":4,"id":"c1","name":"bash","ok":true,"summary":"` + marker + `","bytes":9,"ms":1}` + "\n")
	b.WriteString(`{"ts":6,"kind":"turn_end","seq":5,"reason":"final","steps":1,"text":"noted"}` + "\n")
	b.WriteString(`{"ts":7,"kind":"exit","state":"exited"}` + "\n")
	if err := os.MkdirAll(dirs.Session(m.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirs.Session(m.ID), "transcript.jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// storeAgentSeeds a stored agent session, as a previous daemon would have
// left it, and restarts the daemon over it.
func storeAgentSeeds(t *testing.T, marker string, pre ...func(*Server)) (*Server, store.Dirs, *proto.Client, string) {
	t.Helper()
	s, dirs, c := resumeServer(t, pre...)
	m := store.Meta{ID: store.NewID(), Kind: "agent", Cwd: t.TempDir(),
		State: "exited", Created: 1, Cell: "jc-x"}
	m.Cell = "jc-" + m.ID
	if err := dirs.SaveMeta(m); err != nil {
		t.Fatal(err)
	}
	writeAgentTranscript(t, dirs, m, marker)
	// a daemon restart keeps the stored record; the session joins this one
	ld := session.Load(s.env, m)
	s.mu.Lock()
	s.sessions[m.ID] = ld
	s.mu.Unlock()
	return s, dirs, c, m.ID
}

// transcriptAll fetches the whole transcript.
func transcriptAll(t *testing.T, c *proto.Client, id string) []map[string]any {
	t.Helper()
	r, _, err := c.Call(proto.Request{Op: "agent.transcript", Session: id, Since: 0})
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, raw := range r.Records {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// endWait waits until the resumed turn has ended: more turn_end records
// than the seeded turn left.
func endWait(t *testing.T, c *proto.Client, id string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		n := 0
		for _, m := range transcriptAll(t, c, id) {
			if m["kind"] == "turn_end" {
				n++
			}
		}
		if n >= 2 {
			return
		}
	}
	t.Fatal("turn did not end")
}

// The old bug: agent ops on a stored agent session failed with EINVAL "not
// an agent session". Now the session resumes; the echo mock quotes the whole
// request, and its text holds the earlier user message.
func TestResumeKeepsHistory(t *testing.T) {
	_, _, c, id := storeAgentSeeds(t, "MARKER77")
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: "what did I ask before?"}); err != nil {
		t.Fatalf("agent.send on a stored session: %v", err)
	}
	endWait(t, c, id)
	var reqText string
	for _, m := range transcriptAll(t, c, id) {
		if m["kind"] == "turn_end" && m["seq"].(float64) > 1 {
			reqText, _ = m["text"].(string)
		}
	}
	if !strings.Contains(reqText, "remember MARKER77") {
		t.Fatalf("the next request lacks the earlier user message:\n%.400s", reqText)
	}
	// the request is the fresh question, the summary stands for the rest
	if !strings.Contains(reqText, "what did I ask before?") {
		t.Fatalf("the next request lacks the new message:\n%.400s", reqText)
	}
}

// The resumed turn appends to the same transcript.jsonl.
func TestResumeAppendsSameTranscript(t *testing.T) {
	_, dirs, c, id := storeAgentSeeds(t, "MARKER88")
	p := filepath.Join(dirs.Session(id), "transcript.jsonl")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: "again"}); err != nil {
		t.Fatalf("agent.send: %v", err)
	}
	endWait(t, c, id)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"kind":"user"`) || len(b) <= int(st.Size()) {
		t.Fatal("the resumed turn did not append to the stored transcript")
	}
	// one file only: the resume created no second transcript
	ents, _ := os.ReadDir(dirs.Session(id))
	n := 0
	for _, e := range ents {
		if e.Name() == "transcript.jsonl" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d transcripts", n)
	}
}

// A resumed session runs again: the record is "running" and the rebuilt
// agent answers ops (the daemon map holds the resumed session).
func TestResumeRebuildStartsAgent(t *testing.T) {
	s, _, c, id := storeAgentSeeds(t, "MARKER99")
	if _, _, _, err := s.lookup(id).LastOutput(); err != nil {
		t.Fatalf("tool_output after resume: %v", err)
	}
	in := s.lookup(id).Info()
	if in.Busy {
		t.Error("a resumed session starts idle")
	}
	if in.State != "running" {
		t.Errorf("state %q", in.State)
	}
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil {
		t.Fatal(err)
	}
	for _, si := range r.Sessions {
		if si.ID == id && si.State != "running" {
			t.Errorf("listed state %q", si.State)
		}
	}
}

// A stored non-agent session still refuses agent ops clearly.
func TestStoredShellRefusesAgentOps(t *testing.T) {
	s, dirs, c := resumeServer(t)
	m := store.Meta{ID: store.NewID(), Kind: "shell", Cwd: "/", State: "exited", Created: 1, Cell: "jc-x"}
	m.Cell = "jc-" + m.ID
	if err := dirs.SaveMeta(m); err != nil {
		t.Fatal(err)
	}
	ld := session.Load(s.env, m)
	s.mu.Lock()
	s.sessions[m.ID] = ld
	s.mu.Unlock()
	for _, op := range []string{"agent.send", "agent.compact", "agent.transcript"} {
		req := proto.Request{Op: op, Session: m.ID, Text: "hi"}
		_, _, err := c.Call(req)
		pe, ok := err.(*proto.Error)
		if !ok || pe.Code != proto.ErrNotRunning || pe.Msg != "session is not running" {
			t.Fatalf("%s: want NOT_RUNNING \"session is not running\", got %v", op, err)
		}
	}
}
