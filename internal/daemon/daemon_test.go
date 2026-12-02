// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"encoding/binary"
	"encoding/json"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

// shortTemp returns a private directory whose path keeps unix socket paths
// under the 107-byte limit.
func shortTemp(t testing.TB) string {
	base := os.TempDir()
	if len(base) > 24 {
		base = "/tmp"
	}
	d, err := os.MkdirTemp(base, "jc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// isolate points every XDG and juno directory at a private tree.
func isolate(t testing.TB) store.Dirs {
	d := shortTemp(t)
	for k, v := range map[string]string{"XDG_RUNTIME_DIR": "xr", "XDG_DATA_HOME": "xd", "XDG_CONFIG_HOME": "xc",
		"JUNO_RUNTIME_DIR": "jr", "JUNO_DATA_DIR": "jd", "TMPDIR": "tmp"} {
		p := filepath.Join(d, v)
		os.MkdirAll(p, 0o700)
		switch tt := t.(type) {
		case *testing.T:
			tt.Setenv(k, p)
		case *testing.F:
			tt.Setenv(k, p)
		}
	}
	dirs, err := store.DefaultDirs()
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// startServer runs a daemon; pre adjusts it before it serves (no race with Serve).
func startServer(t *testing.T, cfg store.Config, pre ...func(*Server)) (*Server, store.Dirs) {
	dirs := isolate(t)
	s, err := New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	for _, f := range pre {
		f(s)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	return s, dirs
}

func TestSocketModes(t *testing.T) {
	_, dirs := startServer(t, store.DefaultConfig())
	if st, err := os.Stat(dirs.Runtime); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v %v", st, err)
	}
	if st, err := os.Stat(dirs.Socket()); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("socket %v %v", st, err)
	}
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Caps) == 0 {
		t.Fatal("no caps")
	}
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil || len(r.Sessions) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	// a second daemon on the same socket is refused
	s2, _ := New(dirs, store.DefaultConfig())
	if err := s2.Listen(); err == nil {
		t.Fatal("second daemon bound the socket")
	}
}

func TestPeerUIDCheck(t *testing.T) {
	dirs := isolate(t)
	s, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	s.AllowUID = uint32(os.Getuid()) + 1 // we are now a foreign peer
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	nc, err := net.Dial("unix", dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	body, _ := json.Marshal(proto.Hello{V: 1})
	hdr := make([]byte, 4)
	binary.NativeEndian.PutUint32(hdr, uint32(len(body)))
	nc.Write(append(hdr, body...))
	nc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := nc.Read(make([]byte, 64))
	if n != 0 || err == nil {
		t.Fatalf("foreign peer got %d bytes", n)
	}
	uid, err := proto.PeerUID(nc.(*net.UnixConn))
	if err != nil || uid != uint32(os.Getuid()) {
		t.Fatalf("PeerUID %d %v", uid, err)
	}
}

func rawConn(t testing.TB, s *Server) *proto.Conn {
	a, b, err := pair()
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve1(b)
	t.Cleanup(func() { a.Close() })
	return proto.NewConn(a)
}

func pair() (*net.UnixConn, *net.UnixConn, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	mk := func(fd int) (*net.UnixConn, error) {
		f := os.NewFile(uintptr(fd), "p")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			return nil, err
		}
		return c.(*net.UnixConn), nil
	}
	a, err := mk(fds[0])
	if err != nil {
		return nil, nil, err
	}
	b, err := mk(fds[1])
	return a, b, err
}

func readErr(t *testing.T, c *proto.Conn) string {
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	body, _, err := c.ReadFrame(proto.MaxReply)
	if err != nil {
		return "EOF"
	}
	var r proto.Reply
	json.Unmarshal(body, &r)
	if r.Err == nil {
		return "ok"
	}
	return r.Err.Code
}

func TestProtocolErrors(t *testing.T) {
	s, _ := startServer(t, store.DefaultConfig())
	cases := []struct {
		name   string
		frames []string
		want   string
	}{
		{"no hello", []string{`{"id":1,"op":"session.list"}`}, proto.ErrNoHello},
		{"bad version", []string{`{"v":2,"caps":[]}`}, proto.ErrBadVersion},
		{"not json", []string{`xx`}, proto.ErrBadFrame},
		{"array", []string{`[1,2]`}, proto.ErrBadFrame},
	}
	for _, tc := range cases {
		c := rawConn(t, s)
		for _, f := range tc.frames {
			c.WriteFrame([]byte(f))
		}
		if got := readErr(t, c); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	hello := `{"v":1,"caps":[]}`
	after := []struct{ name, frame, want string }{
		{"no id", `{"op":"session.list"}`, proto.ErrBadFrame},
		{"no op", `{"id":1}`, proto.ErrBadFrame},
		{"unknown", `{"id":1,"op":"nope"}`, proto.ErrUnknownOp},
		{"no session", `{"id":1,"op":"session.attach","session":"zz"}`, proto.ErrNoSession},
		{"bad kind", `{"id":1,"op":"session.create","kind":"tui","cwd":"/"}`, proto.ErrInvalid},
		{"bad cwd", `{"id":1,"op":"session.create","kind":"shell","cwd":"rel"}`, proto.ErrInvalid},
		{"missing cwd", `{"id":1,"op":"session.create","kind":"shell","cwd":"/nonexistent-dir-x"}`, proto.ErrInvalid},
	}
	for _, tc := range after {
		c := rawConn(t, s)
		c.WriteFrame([]byte(hello))
		if got := readErr(t, c); got != "ok" {
			t.Fatalf("hello: %s", got)
		}
		c.WriteFrame([]byte(tc.frame))
		if got := readErr(t, c); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	// oversize announced length
	c := rawConn(t, s)
	c.WriteFrame([]byte(hello))
	readErr(t, c)
	hdr := make([]byte, 4)
	binary.NativeEndian.PutUint32(hdr, proto.MaxRequest+1)
	c.Write(hdr)
	if got := readErr(t, c); got != proto.ErrTooBig {
		t.Errorf("too big: %s", got)
	}
}

// feed sends arbitrary bytes as a connection's whole input and checks the
// server neither panics nor hangs.
func feed(t testing.TB, s *Server, data []byte) {
	a, b, err := pair()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { s.Serve1(b); close(done) }()
	go func() {
		a.Write(data)
		a.CloseWrite()
		a.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 4096)
		for {
			if _, err := a.Read(buf); err != nil {
				break
			}
		}
		a.Close()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish")
	}
}

func frame(body string) []byte {
	b := make([]byte, 4, 4+len(body))
	binary.NativeEndian.PutUint32(b, uint32(len(body)))
	return append(b, body...)
}

func fuzzServer(t testing.TB) *Server {
	dirs := isolate(t)
	s, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFrameFuzzBounded(t *testing.T) {
	s := fuzzServer(t)
	rnd := rand.New(rand.NewSource(7))
	hello := frame(`{"v":1,"caps":[]}`)
	ops := []string{"session.create", "session.list", "session.attach", "session.detach", "session.kill",
		"session.chat", "session.resize", "session.scrollback", "ask", "events", "", "x"}
	for i := 0; i < 400; i++ {
		var in []byte
		switch rnd.Intn(4) {
		case 0: // raw garbage
			in = make([]byte, rnd.Intn(300))
			rnd.Read(in)
		case 1: // garbage after a valid hello
			g := make([]byte, rnd.Intn(300))
			rnd.Read(g)
			in = append(append([]byte(nil), hello...), g...)
		case 2: // plausible requests with random members
			in = append([]byte(nil), hello...)
			for j := 0; j < 3; j++ {
				body := `{"id":` + string(rune('1'+rnd.Intn(8))) + `,"op":"` + ops[rnd.Intn(len(ops))] +
					`","session":"` + strings.Repeat("a", rnd.Intn(10)) + `","rows":` + string(rune('0'+rnd.Intn(10))) +
					`,"text":"t","cwd":"/x","kind":"shell"}`
				if op := ops[rnd.Intn(len(ops))]; op == "events" || op == "ask" {
					continue // streams hold the connection until EOF; covered below
				}
				in = append(in, frame(body)...)
			}
		case 3: // hostile lengths
			in = append([]byte(nil), hello...)
			h := make([]byte, 4)
			binary.NativeEndian.PutUint32(h, rnd.Uint32())
			in = append(in, h...)
			in = append(in, "{}"...)
		}
		feed(t, s, in)
	}
	// deeply nested and huge-but-legal JSON
	feed(t, s, append(append([]byte(nil), hello...), frame(strings.Repeat("[", 5000))...))
	feed(t, s, append(append([]byte(nil), hello...), frame(`{"id":1,"op":"session.list","text":"`+strings.Repeat("x", 60000)+`"}`)...))
}

func FuzzProtocol(f *testing.F) {
	f.Add(append(frame(`{"v":1,"caps":[]}`), frame(`{"id":1,"op":"session.list"}`)...))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	s := fuzzServer(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			t.Skip()
		}
		feed(t, s, data)
	})
}

// A record left "running" by a previous daemon is listed exited, and the
// daemon starts normally.
func TestRestartListsDead(t *testing.T) {
	dirs := isolate(t)
	id := store.NewID()
	dirs.SaveMeta(store.Meta{ID: id, Kind: "shell", Cwd: "/", Cell: "jc-" + id, State: "running", Created: 5})
	id2 := store.NewID()
	dirs.SaveMeta(store.Meta{ID: id2, Kind: "shell", Cwd: "/", Cell: "jc-" + id2, State: "exited", Created: 6, Status: 3})
	os.WriteFile(filepath.Join(dirs.Sessions(), "junk"), []byte("x"), 0o600)
	os.Mkdir(filepath.Join(dirs.Sessions(), "zzzzzzzz"), 0o700)
	t.Setenv("JUNO_BIN", "/nonexistent/juno") // cell cleanup fails quietly

	s, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	defer s.Close()
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil || len(r.Sessions) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.Sessions[0].ID != id || r.Sessions[0].State != "exited" || r.Sessions[1].State != "exited" || r.Sessions[1].Status != 3 {
		t.Fatalf("%+v", r.Sessions)
	}
	// attach to a dead session is refused, not a crash
	if _, _, err := c.Call(proto.Request{Op: "session.attach", Session: id}); err == nil {
		t.Fatal("attach to dead session")
	}
	// kill with purge forgets it
	if _, _, err := c.Call(proto.Request{Op: "session.kill", Session: id, Purge: true}); err != nil {
		t.Fatal(err)
	}
	r, _, _ = c.Call(proto.Request{Op: "session.list"})
	if len(r.Sessions) != 1 {
		t.Fatalf("%+v", r.Sessions)
	}
	// the state was persisted
	if ms := dirs.LoadMetas(); len(ms) != 1 || ms[0].State != "exited" {
		t.Fatalf("%+v", ms)
	}
}

func TestAskAndEventsStreams(t *testing.T) {
	dirs := isolate(t)
	os.MkdirAll(dirs.Data, 0o700)
	script := filepath.Join(dirs.Data, "mock.json")
	os.WriteFile(script, []byte(`{"responses":[{"match":"files","text":"use ls please","command":"ls -la"}]}`), 0o600)
	id := store.NewID()
	dirs.SaveMeta(store.Meta{ID: id, Kind: "shell", Cwd: "/srv", Cell: "jc-" + id, State: "exited", Created: 1})
	cfg := store.DefaultConfig()
	cfg.Provider = "mock:" + script
	s, err := New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Listen()
	go s.Serve()
	defer s.Close()

	ev, _ := proto.Dial(dirs.Socket())
	if _, _, err := ev.Call(proto.Request{Op: "events"}); err != nil {
		t.Fatal(err)
	}
	s.bus.publish(id, "probe", map[string]any{"n": 1})
	var e proto.Reply
	ev.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := ev.Read(&e); err != nil || e.Event != "probe" || e.ID2 != id {
		t.Fatalf("%+v %v", e, err)
	}

	c, _ := proto.Dial(dirs.Socket())
	if _, _, err := c.Call(proto.Request{Op: "ask", Session: id, Text: ""}); err == nil {
		t.Fatal("empty text accepted")
	}
	c, _ = proto.Dial(dirs.Socket())
	if _, _, err := c.Call(proto.Request{Op: "ask", Session: id, Text: "list the files"}); err != nil {
		t.Fatal(err)
	}
	var text string
	for {
		var r proto.Reply
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(&r); err != nil {
			t.Fatal(err)
		}
		if r.Event == "ask.delta" {
			text += r.Text
		}
		if r.Event == "ask.done" {
			if r.Command != "ls -la" || r.Text != "use ls please" || text != r.Text {
				t.Fatalf("%+v %q", r, text)
			}
			break
		}
	}
	// the transcript recorded it, with the context
	b, _ := os.ReadFile(filepath.Join(dirs.Session(id), "transcript.jsonl"))
	if !strings.Contains(string(b), `"kind":"ask"`) || !strings.Contains(string(b), `"cwd":"/srv"`) {
		t.Fatalf("transcript: %s", b)
	}
}
