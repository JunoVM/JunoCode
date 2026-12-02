// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

// Integration tests: they start real cells and need the juno binary
// (JUNO_BIN, and JUNO_INIT when juno-init is not next to it). Run with
// JUNOCODE_IT=1; `make test-it` sets everything up.

import (
	"bytes"
	"context"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

func needIT(t *testing.T) {
	if os.Getenv("JUNOCODE_IT") != "1" {
		t.Skip("set JUNOCODE_IT=1 (needs juno, see make test-it)")
	}
	if os.Getenv("JUNO_BIN") == "" {
		t.Fatal("JUNO_BIN is not set")
	}
}

type itEnv struct {
	t    *testing.T
	s    *Server
	dirs store.Dirs
	work string
	c    *proto.Client
}

func writeScript(t *testing.T, dirs store.Dirs, body string) store.Config {
	os.MkdirAll(dirs.Data, 0o700)
	p := filepath.Join(dirs.Data, "mock.json")
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(body, "SECRETS", dirs.Secrets(store.DefaultConfig()))), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := store.DefaultConfig()
	cfg.MemFallback = "rlimit" // hosts without a delegated cgroup
	cfg.Provider = "mock:" + p
	return cfg
}

const echoScript = `{"responses":[{"match":"list","text":"here","command":"echo PROP''OSED_RUN"},{"echo":true}]}`

func newIT(t *testing.T, script string) *itEnv {
	return newITCfg(t, script, nil)
}

func newITCfg(t *testing.T, script string, edit func(*store.Config)) *itEnv {
	needIT(t)
	dirs := isolate(t)
	cfg := writeScript(t, dirs, script)
	if edit != nil {
		edit(&cfg)
	}
	s, err := New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	e := &itEnv{t: t, s: s, dirs: dirs, work: filepath.Join(filepath.Dir(dirs.Data), "w")}
	os.MkdirAll(e.work, 0o700)
	t.Cleanup(func() {
		s.Close()
		cells, _ := (&junogo.Juno{}).List(context.Background())
		for _, c := range cells {
			t.Errorf("stray cell %s", c.Name)
			(&junogo.Juno{}).Remove(context.Background(), c.Name, true)
		}
	})
	e.c, err = proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *itEnv) create(policy string) string {
	r, _, err := e.c.Call(proto.Request{Op: "session.create", Kind: "shell", Cwd: e.work, Policy: policy, Rows: 30, Cols: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Session.ID
}

func (e *itEnv) info(id string) proto.Info {
	r, _, err := e.c.Call(proto.Request{Op: "session.list"})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, s := range r.Sessions {
		if s.ID == id {
			return s
		}
	}
	e.t.Fatalf("session %s not listed", id)
	return proto.Info{}
}

func (e *itEnv) until(what string, d time.Duration, f func() bool) {
	e.t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	e.t.Fatalf("timeout waiting for %s", what)
}

func (e *itEnv) prompt(id string) {
	e.t.Helper()
	e.until("prompt", 15*time.Second, func() bool { return e.info(id).Prompt == "input" })
}

// term is an attached front-end.
type term struct {
	t    *testing.T
	conn net.Conn
	mu   sync.Mutex
	buf  []byte
	eof  chan struct{}
}

func (e *itEnv) attach(id string) *term {
	r, files, err := e.c.Call(proto.Request{Op: "session.attach", Session: id, Rows: 30, Cols: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	_ = r
	if len(files) != 1 {
		e.t.Fatal("no fd")
	}
	nc, err := net.FileConn(files[0])
	files[0].Close()
	if err != nil {
		e.t.Fatal(err)
	}
	tm := &term{t: e.t, conn: nc, eof: make(chan struct{})}
	go func() {
		b := make([]byte, 8192)
		for {
			n, err := nc.Read(b)
			tm.mu.Lock()
			tm.buf = append(tm.buf, b[:n]...)
			tm.mu.Unlock()
			if err != nil {
				close(tm.eof)
				return
			}
		}
	}()
	e.t.Cleanup(func() { nc.Close() })
	return tm
}

func (tm *term) send(s string) { tm.conn.Write([]byte(s)) }

func (tm *term) mark() int {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return len(tm.buf)
}

func (tm *term) since(off int) string {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return string(tm.buf[off:])
}

func (tm *term) wait(sub string, from int) string {
	tm.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if s := tm.since(from); strings.Contains(s, sub) {
			return s
		}
	}
	tm.t.Fatalf("timeout waiting for %q; got %q", sub, tm.since(from))
	return ""
}

func TestITPassthroughByteExact(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	tm := e.attach(id)
	e.prompt(id)
	off := tm.mark()
	tm.send("stty raw -echo; printf 'RE%s\\n' ADY; cat\r")
	tm.wait("READY\n", off)
	start := tm.mark()

	rnd := rand.New(rand.NewSource(42))
	data := make([]byte, 16384)
	rnd.Read(data)
	// escape sequences, prompt marks, a '?' and the front-end prefix key
	copy(data[100:], "\x1b[?1049h\x1b]133;A\x07?question\x1b[A\x1d\x03\x04")
	for i := 0; i < len(data); i += 700 {
		tm.conn.Write(data[i:min(i+700, len(data))])
	}
	e.until("echo of all bytes", 15*time.Second, func() bool { return tm.mark()-start >= len(data) })
	tm.mu.Lock()
	got := append([]byte(nil), tm.buf[start:start+len(data)]...)
	tm.mu.Unlock()
	if !bytes.Equal(got, data) {
		t.Fatal("bytes differ after the round trip")
	}
}

func TestITQuestionReachesProvider(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	tm := e.attach(id)
	e.prompt(id)
	off := tm.mark()
	tm.send("echo MARK''ER_ONE\r")
	tm.wait("MARKER_ONE\r\n", off)
	e.prompt(id)
	tm.send("false\r")
	e.until("exit 1", 5*time.Second, func() bool { i := e.info(id); return i.Prompt == "input" && i.Exit == 1 })

	off = tm.mark()
	tm.send("?what now\r")
	out := tm.wait("--messages--", off)
	for _, want := range []string{"cwd: " + e.work, "last exit code: 1", "MARKER_ONE", "question: what now"} {
		if !strings.Contains(out, want) {
			t.Errorf("reply lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not found") {
		t.Fatal("bash saw the question")
	}
	e.prompt(id)
	r, _, _ := e.c.Call(proto.Request{Op: "session.scrollback", Session: id, Lines: 100})
	if strings.Contains(strings.Join(r.Lines, "\n"), "what now") {
		t.Fatal("question reached the shell")
	}
	// the shell is intact afterwards
	off = tm.mark()
	tm.send("echo AFT''ER\r")
	tm.wait("AFTER\r\n", off)
	b, _ := os.ReadFile(filepath.Join(e.dirs.Session(id), "transcript.jsonl"))
	if !strings.Contains(string(b), `"text":"what now"`) {
		t.Fatalf("transcript: %s", b)
	}
	if st, _ := os.Stat(filepath.Join(e.dirs.Session(id), "transcript.jsonl")); st.Mode().Perm() != 0o600 {
		t.Fatal("transcript mode")
	}
}

func TestITChatMode(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	tm := e.attach(id)
	e.prompt(id)
	on := true
	if _, _, err := e.c.Call(proto.Request{Op: "session.chat", Session: id, On: &on}); err != nil {
		t.Fatal(err)
	}
	e.prompt(id)
	off := tm.mark()
	tm.send("plain words\r")
	tm.wait("question: plain words", off)
	e.prompt(id)
	off2 := false
	if _, _, err := e.c.Call(proto.Request{Op: "session.chat", Session: id, On: &off2}); err != nil {
		t.Fatal(err)
	}
	off3 := tm.mark()
	tm.send("echo BACK''TO_BASH\r")
	tm.wait("BACKTO_BASH\r\n", off3)
}

func TestITAltScreenNotCaptured(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	tm := e.attach(id)
	e.prompt(id)
	tm.send("printf '\\033[?1049h'; echo SECRET''INALT; sleep 2; printf '\\033[?1049l'; echo AFT''ER_ALT\r")
	e.until("alt screen", 10*time.Second, func() bool { return e.info(id).Alt })
	e.until("secret printed", 5*time.Second, func() bool { return strings.Contains(tm.since(0), "SECRETINALT") })
	r, _, _ := e.c.Call(proto.Request{Op: "session.scrollback", Session: id, Lines: 200})
	if strings.Contains(strings.Join(r.Lines, "\n"), "SECRETINALT") {
		t.Fatal("alt-screen output captured")
	}
	// '?' inside a full-screen program is not a question
	off := tm.mark()
	tm.wait("AFTER_ALT", off)
	e.until("alt left", 5*time.Second, func() bool { return !e.info(id).Alt })
	r, _, _ = e.c.Call(proto.Request{Op: "session.scrollback", Session: id, Lines: 200})
	all := strings.Join(r.Lines, "\n")
	if strings.Contains(all, "SECRETINALT") || !strings.Contains(all, "AFTER_ALT") {
		t.Fatalf("scrollback:\n%s", all)
	}
}

func TestITCommandProposalNotExecuted(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	tm := e.attach(id)
	e.prompt(id)
	off := tm.mark()
	tm.send("?please list files\r")
	tm.wait("here", off)
	tm.wait("echo PROP''OSED_RUN", off)
	time.Sleep(700 * time.Millisecond)
	if strings.Contains(tm.since(off), "PROPOSED_RUN") {
		t.Fatal("the proposed command ran by itself")
	}
	// it sits on the line, editable; Enter runs it
	tm.send(" #edited\r")
	tm.wait("PROPOSED_RUN\r\n", off)
}

func TestITDetachReattach(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	a := e.attach(id)
	e.prompt(id)
	off := a.mark()
	a.send("echo KEEP''ME\r")
	a.wait("KEEPME\r\n", off)
	e.prompt(id)
	a.conn.Close()
	e.until("detached", 5*time.Second, func() bool { return !e.info(id).Attached })
	if e.info(id).State != "running" {
		t.Fatal("session died with its front-end")
	}
	b := e.attach(id)
	off = b.mark()
	b.send("sleep 1; echo WHILE''AWAY\r")
	b.wait("sleep 1", off)
	b.conn.Close()
	e.until("detached again", 5*time.Second, func() bool { return !e.info(id).Attached })
	e.until("output while detached", 10*time.Second, func() bool {
		r, _, _ := e.c.Call(proto.Request{Op: "session.scrollback", Session: id, Lines: 50})
		return strings.Contains(strings.Join(r.Lines, "\n"), "WHILEAWAY")
	})
	e.prompt(id)
	c := e.attach(id)
	c.wait("KEEPME", 0)
	c.wait("WHILEAWAY", 0)
	// a second attach takes over
	d := e.attach(id)
	select {
	case <-c.eof:
	case <-time.After(5 * time.Second):
		t.Fatal("old attachment still open")
	}
	off = d.mark()
	d.send("echo STILL''HERE\r")
	d.wait("STILLHERE\r\n", off)
}

func TestITResizeAndKill(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	tm := e.attach(id)
	e.prompt(id)
	off := tm.mark()
	tm.send("stty size\r")
	tm.wait("30 100\r\n", off)
	if _, _, err := e.c.Call(proto.Request{Op: "session.resize", Session: id, Rows: 40, Cols: 120}); err != nil {
		t.Fatal(err)
	}
	e.prompt(id)
	off = tm.mark()
	tm.send("stty size\r")
	tm.wait("40 120\r\n", off)
	// workspace is writable, the root is not
	e.prompt(id)
	off = tm.mark()
	tm.send("touch " + e.work + "/f && echo WR''OK; touch /usr/x 2>/dev/null || echo RO''OK\r")
	tm.wait("WROK", off)
	tm.wait("ROOK", off)
	if _, err := os.Stat(filepath.Join(e.work, "f")); err != nil {
		t.Fatal("workspace file missing on the host")
	}
	r, _, err := e.c.Call(proto.Request{Op: "session.kill", Session: id})
	if err != nil || r.Session.State != "exited" {
		t.Fatalf("%+v %v", r, err)
	}
	select {
	case <-tm.eof:
	case <-time.After(5 * time.Second):
		t.Fatal("attachment not closed")
	}
	if _, _, err := e.c.Call(proto.Request{Op: "session.attach", Session: id}); err == nil {
		t.Fatal("attached to a finished session")
	}
}

func TestITPolicyDenied(t *testing.T) {
	e := newIT(t, echoScript)
	empty := filepath.Join(filepath.Dir(e.dirs.Data), "empty.policy")
	os.WriteFile(empty, nil, 0o600)
	_, _, err := e.c.Call(proto.Request{Op: "session.create", Kind: "shell", Cwd: e.work, Policy: empty})
	pe, ok := err.(*proto.Error)
	if !ok || pe.Code != proto.ErrPolicy {
		t.Fatalf("want POLICY_DENIED, got %v", err)
	}
	r, _, _ := e.c.Call(proto.Request{Op: "session.list"})
	if len(r.Sessions) != 0 {
		t.Fatal("failed create left a session")
	}
	if ents, _ := os.ReadDir(e.dirs.Sessions()); len(ents) != 0 {
		t.Fatal("failed create left files")
	}
}

func TestITDaemonRestart(t *testing.T) {
	e := newIT(t, echoScript)
	id := e.create("")
	e.prompt(id)
	b, _ := os.ReadFile(filepath.Join(e.dirs.Session(id), "meta.json"))
	if !strings.Contains(string(b), `"running"`) {
		t.Fatal(string(b))
	}
	e.s.Crash()
	s2, err := New(e.dirs, e.s.env.Cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Listen(); err != nil {
		t.Fatal(err)
	}
	go s2.Serve()
	defer s2.Close()
	c, err := proto.Dial(e.dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil || len(r.Sessions) != 1 || r.Sessions[0].State != "exited" {
		t.Fatalf("%+v %v", r, err)
	}
	cells, _ := (&junogo.Juno{}).List(context.Background())
	if len(cells) != 0 {
		t.Fatalf("cell of the dead session left: %+v", cells)
	}
	time.Sleep(300 * time.Millisecond) // the old session's waiter must not rewrite the record
	if ms := e.dirs.LoadMetas(); len(ms) != 1 || ms[0].State != "exited" {
		t.Fatalf("%+v", ms)
	}
}
