// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// The stdio round trip: initialize, tools/list and tools/call against a
// fake daemon that answers the junocode hello and whatever op a tool sends.

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/mcpserver"
	"github.com/JunoVM/junocode/internal/proto"
)

// fakeDaemon answers the hello, then every op from its table; ops missing
// from it come back as UNKNOWN_OP, as an old daemon would.
type fakeDaemon struct {
	mu    sync.Mutex // guards ops and conns
	ops   map[string]func(req proto.Request) proto.Reply
	sock  string
	ln    net.Listener
	conns []net.Conn
}

func startFakeDaemon(t *testing.T, root string) *fakeDaemon {
	t.Helper()
	d := dirs(root)
	if err := os.MkdirAll(d.Runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", d.Socket())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDaemon{sock: d.Socket(), ln: ln}
	t.Cleanup(func() {
		ln.Close()
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.conns {
			c.Close()
		}
	})
	go f.serve()
	return f
}

// on registers the reply for one op.
func (f *fakeDaemon) on(op string, h func(req proto.Request) proto.Reply) *fakeDaemon {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ops == nil {
		f.ops = map[string]func(proto.Request) proto.Reply{}
	}
	f.ops[op] = h
	return f
}

func (f *fakeDaemon) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns = append(f.conns, c)
		f.mu.Unlock()
		go f.conn(c)
	}
}

func (f *fakeDaemon) conn(c net.Conn) {
	defer c.Close()
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return
		}
		body := make([]byte, binary.NativeEndian.Uint32(hdr[:]))
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}
		// the hello comes first
		var h struct {
			V int `json:"v"`
		}
		if json.Unmarshal(body, &h) == nil && h.V > 0 {
			f.frame(c, proto.Reply{OK: true, V: proto.Version,
				Caps: []string{"fd_passing", "session", "ask", "events", "agent"}})
			continue
		}
		var req proto.Request
		if json.Unmarshal(body, &req) != nil {
			return
		}
		f.mu.Lock()
		p, ok := f.ops[req.Op]
		f.mu.Unlock()
		if ok {
			r := p(req)
			r.ID, r.OK = req.ID, true
			f.frame(c, r)
			continue
		}
		f.frame(c, proto.Reply{ID: req.ID, Err: &proto.Error{Code: proto.ErrUnknownOp, Msg: "unknown op " + req.Op}})
	}
}

// frame sends one reply as a length-prefixed JSON frame.
func (f *fakeDaemon) frame(c net.Conn, r proto.Reply) {
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	buf := make([]byte, 4+len(b))
	binary.NativeEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	c.Write(buf)
}

// mcpServer runs the MCP server in-process over a pipe and returns its
// replies; the writing end stays with the test.
func mcpServer(t *testing.T) (*mcpserver.Server, *bufio.Writer, *bufio.Scanner, func()) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := newServer(inR, outW)
	done := make(chan struct{})
	go func() { s.Run(); close(done) }()
	t.Cleanup(func() {
		inW.Close() // the loop ends on EOF
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("server did not stop")
		}
		outW.Close()
		outR.Close()
	})
	return s, bufio.NewWriter(inW), bufio.NewScanner(outR), func() { inW.Close() }
}

// call writes one request and reads the answer with the same id.
func call(t *testing.T, w *bufio.Writer, sc *bufio.Scanner, id int, method string, params any) map[string]any {
	t.Helper()
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(string(req) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	for sc.Scan() {
		var r map[string]any
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if v, ok := r["id"].(float64); !ok || int(v) != id {
			continue
		}
		return r
	}
	t.Fatalf("no answer to %s", method)
	return nil
}

// A full round trip: initialize, tools/list, tools/call of status, list and
// a daemon op, all answered.
func TestMCPStdioRoundTrip(t *testing.T) {
	root := mcpRoot(t)
	in := &Instance{Name: "demo", Workspace: "/tmp/demo-ws", PlanFile: "/tmp/demo-ws/PLAN.md",
		Created: 1234, Sessions: []string{"deadbeef"}}
	if err := in.save(root); err != nil {
		t.Fatal(err)
	}
	const sid = "deadbeef"
	dir := filepath.Join(root, "data/junocode/sessions", sid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := int64(1700000000000)
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(joinLines([]string{
		recJSON(base, "user", map[string]any{"text": "go"}),
		recJSON(base+60000, "turn_end", map[string]any{"reason": "final", "steps": 2}),
	})), 0o600); err != nil {
		t.Fatal(err)
	}

	f := startFakeDaemon(t, root)
	sessions := []proto.Info{{ID: sid, Kind: "agent", State: "running"}}
	f.on("session.list", func(req proto.Request) proto.Reply {
		return proto.Reply{Sessions: sessions}
	})
	f.on("agent.send", func(req proto.Request) proto.Reply {
		return proto.Reply{OK: true}
	})

	_, w, sc, _ := mcpServer(t)

	r := call(t, w, sc, 1, "initialize", map[string]any{})
	res := r["result"].(map[string]any)
	if res["protocolVersion"] != mcpserver.ProtoVersion {
		t.Errorf("protocolVersion %v", res["protocolVersion"])
	}

	r = call(t, w, sc, 2, "tools/list", nil)
	tools := r["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 9 {
		t.Errorf("tools/list has %d tools, want 9", len(tools))
	}

	// tools/call: status comes from the fixture transcript, by root path
	r = call(t, w, sc, 3, "tools/call", map[string]any{
		"name": "junocode_status", "arguments": map[string]any{"name": root}})
	text := resultText(t, r)
	if !strings.Contains(text, `"state": "idle"`) || !strings.Contains(text, `"turn_end": "final"`) {
		t.Errorf("status: %s", text)
	}

	// the same by instance name, resolved under JUNOCODE_RUNS
	runs := t.TempDir()
	if err := os.Symlink(root, filepath.Join(runs, "demo")); err != nil {
		t.Skip("no symlinks here")
	}
	t.Setenv("JUNOCODE_RUNS", runs)
	r = call(t, w, sc, 3, "tools/call", map[string]any{
		"name": "junocode_status", "arguments": map[string]any{"name": "demo"}})
	if text := resultText(t, r); !strings.Contains(text, `"state": "idle"`) {
		t.Errorf("status by name: %s", text)
	}

	// tools/call: list
	t.Setenv("JUNOCODE_RUNS", filepath.Dir(root))
	r = call(t, w, sc, 4, "tools/call", map[string]any{
		"name": "junocode_list", "arguments": map[string]any{}})
	text = resultText(t, r)
	if !strings.Contains(text, "demo") || !strings.Contains(text, sid) {
		t.Errorf("list: %s", text)
	}

	// tools/call: send reaches the daemon
	r = call(t, w, sc, 5, "tools/call", map[string]any{
		"name": "junocode_send", "arguments": map[string]any{"name": root, "session": sid, "text": "continue"}})
	if text := resultText(t, r); !strings.Contains(text, `"sent": true`) {
		t.Errorf("send: %s", text)
	}

	// an unknown tool is a JSON-RPC error
	r = call(t, w, sc, 6, "tools/call", map[string]any{
		"name": "junocode_nope", "arguments": map[string]any{}})
	if r["error"] == nil {
		t.Error("unknown tool not an error")
	}

	// an unknown method too
	r = call(t, w, sc, 7, "bogus/method", nil)
	if r["error"] == nil {
		t.Error("unknown method not an error")
	}
}

// resultText is the first text content of a tools/call reply.
func resultText(t *testing.T, r map[string]any) string {
	t.Helper()
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", r)
	}
	content, ok := res["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("no content: %v", res)
	}
	first, _ := content[0].(map[string]any)
	s, _ := first["text"].(string)
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("tool error: %s", s)
	}
	return s
}

// status and list never start a daemon: with nothing listening and a
// daemon binary that would mark its start, they still answer.
func TestStatusListNeverStartDaemon(t *testing.T) {
	root := mcpRoot(t)
	in := &Instance{Name: "solo", Workspace: "/tmp/w", Created: 1, Sessions: []string{"deadbeef"}}
	if err := in.save(root); err != nil {
		t.Fatal(err)
	}
	mcpTx(t, root, "deadbeef",
		recJSON(1700000000000, "user", map[string]any{"text": "go"}))
	marker := filepath.Join(root, "started")
	script := "#!/bin/sh\ntouch " + marker + "\n"
	if err := os.WriteFile(filepath.Join(root, "junocoded"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNOCODE_BIN", filepath.Join(root, "junocoded"))

	if _, err := toolStatus([]byte(`{"name":"` + root + `"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := toolList(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a daemon was started")
	}
	// no socket, no lock: nothing appeared in run/
	if ents, _ := os.ReadDir(filepath.Join(root, "run", "junocode")); len(ents) != 0 {
		names := []string{}
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Errorf("daemon artefacts in run/junocode: %v", names)
	}
}

// junocode_output through a daemon that has agent.tool_output; an old one
// (UNKNOWN_OP) gets the clear error.
func TestJunocodeOutput(t *testing.T) {
	root := mcpRoot(t)
	in := &Instance{Name: "out", Workspace: "/tmp/w", Created: 1, Sessions: []string{"deadbeef"}}
	if err := in.save(root); err != nil {
		t.Fatal(err)
	}
	f := startFakeDaemon(t, root)
	data, _ := json.Marshal(map[string]any{"id": "call_7", "name": "bash", "out": "hello out"})
	f.on("agent.tool_output", func(req proto.Request) proto.Reply {
		return proto.Reply{Data: data}
	})
	got, err := toolOutput([]byte(`{"name":"` + root + `","session":"deadbeef","call_id":"call_7"}`))
	if err != nil {
		t.Fatal(err)
	}
	d := got.(toolOutputData)
	if d.Out != "hello out" || d.ID != "call_7" {
		t.Errorf("output %+v", d)
	}

	// a wrong call_id is refused
	if _, err := toolOutput([]byte(`{"name":"` + root + `","session":"deadbeef","call_id":"call_9"}`)); err == nil {
		t.Error("wrong call_id accepted")
	}

	// an old daemon: UNKNOWN_OP becomes the clear error
	root2 := mcpRoot(t)
	in2 := &Instance{Name: "old", Workspace: "/tmp/w", Created: 1, Sessions: []string{"deadbeef"}}
	if err := in2.save(root2); err != nil {
		t.Fatal(err)
	}
	startFakeDaemon(t, root2) // no agent.tool_output registered
	_, err = toolOutput([]byte(`{"name":"` + root2 + `","session":"deadbeef"}`))
	if err == nil || !strings.Contains(err.Error(), "no agent.tool_output") {
		t.Errorf("old daemon: %v, want the clear error", err)
	}
}

// spawn config validation: a missing juno-bin fails before anything starts,
// a bad config value comes back verbatim.
func TestSpawnConfigValidation(t *testing.T) {
	ws := t.TempDir()
	plan := filepath.Join(ws, "PLAN.md")
	if err := os.WriteFile(plan, []byte("# plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// no juno anywhere: spawn refuses before any daemon starts
	t.Setenv("JUNO_BIN", "/nonexistent/juno")
	t.Setenv("PATH", "/nonexistent")
	root, err := instancePath("validation")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(root)) })
	if _, err := toolSpawn([]byte(`{"name":"validation","workspace":"` + ws + `","prompt":"read PLAN.md","plan_file":"` + plan + `"}`)); err == nil {
		t.Fatal("spawn without juno-bin accepted")
	} else if !strings.Contains(err.Error(), "juno-bin") {
		t.Errorf("error %q", err)
	}

	// an existing juno, but a config value the store refuses: the daemon's
	// (the store's) wording comes back verbatim
	fake := filepath.Join(t.TempDir(), "juno")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNO_BIN", fake)
	daemon := filepath.Join(t.TempDir(), "junocoded")
	if err := os.WriteFile(daemon, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNOCODE_BIN", daemon)
	cfgDir := filepath.Join(root, "config/junocode")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config"), []byte("approve.network = always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = toolSpawn([]byte(`{"name":"validation","workspace":"` + ws + `","prompt":"read PLAN.md","plan_file":"` + plan + `"}`))
	if err == nil || !strings.Contains(err.Error(), "approve.network must be one of") {
		t.Errorf("bad config value: %v, want the store's wording", err)
	}
}

// spawn writes the defaults explicitly into the config and stops at
// session.create when the fake daemon refuses unknown ops.
func TestSpawnWritesDefaults(t *testing.T) {
	ws := t.TempDir()
	plan := filepath.Join(ws, "PLAN.md")
	os.WriteFile(plan, []byte("# plan\n"), 0o600)
	juno := filepath.Join(t.TempDir(), "juno")
	if err := os.WriteFile(juno, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNO_BIN", juno)
	root, err := instancePath("defaults")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(root)) })
	// the daemon is already listening: spawn goes straight to create,
	// which the fake daemon (no ops registered) refuses
	startFakeDaemon(t, root)
	r, err := toolSpawn([]byte(`{"name":"defaults","workspace":"` + ws + `","prompt":"read PLAN.md","plan_file":"` + plan + `","max_steps":55,"approve":{"network":"deny"}}`))
	if err == nil {
		t.Fatalf("spawn accepted: %+v", r)
	}
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.ErrUnknownOp {
		t.Fatalf("want UNKNOWN_OP from the fake daemon, got %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "config/junocode/config"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(b)
	// approvals defaults to host: free inside the cell, the caller's map on
	// top, and approve-always exact
	for _, want := range []string{"max-steps = 55", "approve.network = deny", "approve.run = allow", "approve-always = exact", "juno-bin = " + juno} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
	if !strings.Contains(cfg, "context-window = ") {
		t.Error("context-window not written")
	}
	// the session id is not recorded: the create failed
	in, err := loadInstance(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Sessions) != 0 {
		t.Errorf("failed create recorded sessions %v", in.Sessions)
	}
}

// spawn's approvals argument: host (the default) lets the cell's own work run
// and asks at the boundary; strict writes auto on every class and refuses an
// allow mode before anything is written; both set approve-always exact;
// local keeps the store's defaults, today's behaviour.
func TestSpawnApprovals(t *testing.T) {
	ws := t.TempDir()
	plan := filepath.Join(ws, "PLAN.md")
	if err := os.WriteFile(plan, []byte("# plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	juno := filepath.Join(t.TempDir(), "juno")
	if err := os.WriteFile(juno, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNO_BIN", juno)
	read := func(t *testing.T, root string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, "config/junocode/config"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	spawn := func(t *testing.T, name string, args string) string {
		t.Helper()
		root, err := instancePath(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(filepath.Dir(root)) })
		// already listening: spawn stops at session.create, UNKNOWN_OP
		startFakeDaemon(t, root)
		if _, err := toolSpawn([]byte(`{"name":"` + name + `","workspace":"` + ws + `","prompt":"read PLAN.md","plan_file":"` + plan + `"` + args + `}`)); err != nil {
			var pe *proto.Error
			if !errors.As(err, &pe) || pe.Code != proto.ErrUnknownOp {
				t.Fatalf("want UNKNOWN_OP from the fake daemon, got %v", err)
			}
		} else {
			t.Fatal("spawn accepted: it must stop at the fake daemon")
		}
		return root
	}

	// host, the default: free inside the cell, ask at the boundary
	hostCfg := read(t, spawn(t, "approvals-host", ``))
	for _, want := range []string{"approve.run = allow", "approve.write = allow-workspace",
		"approve.network = ask", "approve.spawn = auto", "approve-always = exact"} {
		if !strings.Contains(hostCfg, want) {
			t.Errorf("host config lacks %q:\n%s", want, hostCfg)
		}
	}
	// host takes an allow mode from the caller
	read(t, spawn(t, "approvals-host-allow", `,"approve":{"spawn":"allow"}`))

	// strict: auto on every class, approve-always exact
	strictCfg := read(t, spawn(t, "approvals-strict", `,"approvals":"strict"`))
	for _, want := range []string{"approve.run = auto", "approve.write = auto",
		"approve.network = auto", "approve.spawn = auto", "approve-always = exact"} {
		if !strings.Contains(strictCfg, want) {
			t.Errorf("strict config lacks %q:\n%s", want, strictCfg)
		}
	}

	// local: today's behaviour, the store's defaults and no approve-always
	localCfg := read(t, spawn(t, "approvals-local", `,"approvals":"local"`))
	if !strings.Contains(localCfg, "approve.run = ask") {
		t.Errorf("local config lacks approve.run = ask:\n%s", localCfg)
	}
	if strings.Contains(localCfg, "approve-always") {
		t.Errorf("local wrote approve-always:\n%s", localCfg)
	}

	// strict refuses an allow mode, before anything is written
	allowRoot, err := instancePath("approvals-allow")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(allowRoot)) })
	if _, err := toolSpawn([]byte(`{"name":"approvals-allow","workspace":"` + ws + `","prompt":"read PLAN.md","plan_file":"` + plan + `","approvals":"strict","approve":{"run":"allow"}}`)); err == nil ||
		err.Error() != "approvals=strict: allow modes would bypass the host; use approvals=host or local" {
		t.Errorf("allow under strict: err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(allowRoot, "config/junocode/config")); err == nil {
		t.Error("the config was written before the refusal")
	}
}

// A successful spawn: create, send, the session id recorded, the sent
// prompt pointing at the plan file.
func TestSpawnSuccess(t *testing.T) {
	ws := t.TempDir()
	plan := filepath.Join(ws, "PLAN.md")
	if err := os.WriteFile(plan, []byte("# plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	juno := filepath.Join(t.TempDir(), "juno")
	if err := os.WriteFile(juno, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUNO_BIN", juno)
	root, err := instancePath("spawned")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(root)) })
	fd := startFakeDaemon(t, root)
	fd.on("session.create", func(req proto.Request) proto.Reply {
		if req.Kind != "agent" || req.Cwd != ws {
			t.Errorf("create %+v", req)
		}
		return proto.Reply{Session: &proto.Info{ID: "cafe1234", Kind: "agent", State: "running", Cwd: req.Cwd}}
	}).on("agent.send", func(req proto.Request) proto.Reply {
		if req.Session != "cafe1234" || !strings.Contains(req.Text, "PLAN.md") {
			t.Errorf("send %+v", req)
		}
		return proto.Reply{}
	})
	r, err := toolSpawn([]byte(`{"name":"spawned","workspace":"` + ws + `","prompt":"follow PLAN.md","plan_file":"` + plan + `","max_steps":9}`))
	if err != nil {
		t.Fatal(err)
	}
	out := r.(map[string]any)
	if out["session"] != "cafe1234" || out["instance"] != "spawned" {
		t.Errorf("spawn: %v", out)
	}
	in, err := loadInstance(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Sessions) != 1 || in.Sessions[0] != "cafe1234" {
		t.Errorf("sessions %v", in.Sessions)
	}
	if in.MaxSteps != 9 || in.Workspace != ws {
		t.Errorf("instance record: %+v", in)
	}

	// a second spawn on the same instance adds a session (the daemon is
	// still listening, so spawn does not start another)
	fd.on("session.create", func(req proto.Request) proto.Reply {
		return proto.Reply{Session: &proto.Info{ID: "cafe5678", Kind: "agent", State: "running", Cwd: req.Cwd}}
	}).on("agent.send", func(req proto.Request) proto.Reply {
		return proto.Reply{}
	})
	if _, err := toolSpawn([]byte(`{"name":"spawned","workspace":"` + ws + `","prompt":"follow PLAN.md","plan_file":"` + plan + `"}`)); err != nil {
		t.Fatal(err)
	}
	if in, _ = loadInstance(root); len(in.Sessions) != 2 {
		t.Errorf("sessions %v, want both", in.Sessions)
	}

	// another workspace for the same name is refused
	if _, err := toolSpawn([]byte(`{"name":"spawned","workspace":"` + filepath.Dir(ws) + `","prompt":"x","plan_file":"` + plan + `"}`)); err == nil {
		t.Error("spawn onto another workspace accepted")
	}
}

// approve picks the pending approval out of session.list and answers it;
// tail trims; cancel ends the turn; stop refuses while a turn runs and
// passes force through.
// junocode_approve names the pending action: without class and summary
// nothing is approved, and the call is refused before it reaches the daemon.
func TestApproveNeedsClassAndSummary(t *testing.T) {
	root := mcpRoot(t)
	in := &Instance{Name: "appr", Workspace: "/tmp/w", Created: 1, Sessions: []string{"deadbeef"}}
	if err := in.save(root); err != nil {
		t.Fatal(err)
	}
	base := `{"name":"` + root + `","session":"deadbeef","decision":"yes"`
	for _, args := range []string{
		base + `}`,
		base + `,"class":"network"}`,
		base + `,"summary":"fetch http://x"}`,
	} {
		if _, err := toolApprove([]byte(args)); err == nil || !strings.Contains(err.Error(), "class and summary") {
			t.Errorf("%s: err = %v, want the class and summary requirement", args, err)
		}
	}
}

func TestApproveTailCancelStop(t *testing.T) {
	root := mcpRoot(t)
	in := &Instance{Name: "full", Workspace: "/tmp/w", Created: 1, Sessions: []string{"deadbeef"}}
	if err := in.save(root); err != nil {
		t.Fatal(err)
	}
	mcpTx(t, root, "deadbeef",
		recJSON(1700000000000, "user", map[string]any{"text": "go"}),
		recJSON(1700000001000, "assistant", map[string]any{"text": "let me look"}),
		recJSON(1700000002000, "tool_call", map[string]any{"id": "c1", "name": "bash", "args": map[string]any{"command": "curl http://x"}}),
		recJSON(1700000003000, "approval", map[string]any{"id": "ap1", "call": "c1", "class": "network", "summary": "fetch http://x"}))
	var answered string
	f := startFakeDaemon(t, root)
	f.on("session.list", func(req proto.Request) proto.Reply {
		return proto.Reply{Sessions: []proto.Info{{
			ID: "deadbeef", Kind: "agent", State: "running", Busy: true,
			Pending: []proto.PendingInfo{{ID: "ap1", Class: "network", Tool: "bash", Summary: "fetch http://x"}},
		}}}
	})
	f.on("agent.approve", func(req proto.Request) proto.Reply {
		answered = req.Approval + ":" + req.Decision + ":" + req.Class + ":" + req.Summary
		return proto.Reply{}
	})
	f.on("agent.cancel", func(req proto.Request) proto.Reply {
		if req.Session != "deadbeef" {
			t.Errorf("cancel %+v", req)
		}
		return proto.Reply{}
	})
	killed := ""
	f.on("session.kill", func(req proto.Request) proto.Reply {
		killed += req.Session
		return proto.Reply{}
	})
	f.on("daemon.shutdown", func(req proto.Request) proto.Reply {
		if killed == "" {
			t.Error("shutdown before the sessions were ended")
		}
		return proto.Reply{}
	})

	// approve yes, with the pending action's class and summary
	got, err := toolApprove([]byte(`{"name":"` + root + `","session":"deadbeef","decision":"yes","class":"network","summary":"fetch http://x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if answered != "ap1:approve:network:fetch http://x" {
		t.Errorf("answered %q", answered)
	}
	if m := got.(map[string]any); m["decision"] != "approve" {
		t.Errorf("approve: %v", m)
	}

	// a bad decision word is refused
	if _, err := toolApprove([]byte(`{"name":"` + root + `","session":"deadbeef","decision":"maybe"}`)); err == nil {
		t.Error("bad decision accepted")
	}

	// tail: the last entries, trimmed
	got, err = toolTail([]byte(`{"name":"` + root + `","session":"deadbeef","n":2,"kinds":["tool_call","assistant"]}`))
	if err != nil {
		t.Fatal(err)
	}
	entries := got.(map[string]any)["entries"].([]json.RawMessage)
	if len(entries) != 2 {
		t.Fatalf("tail entries %d, want 2", len(entries))
	}
	var e map[string]any
	if err := json.Unmarshal(entries[1], &e); err != nil {
		t.Fatal(err)
	}
	if e["kind"] != "tool_call" {
		t.Errorf("filter kept the wrong records: %v", e)
	}
	// the text was trimmed
	if s, _ := e["text"].(string); len(s) > 400 {
		t.Errorf("text not trimmed: %d bytes", len(s))
	}

	// tail with kinds that match nothing: empty, no error
	got, err = toolTail([]byte(`{"name":"` + root + `","session":"deadbeef","kinds":["nope"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if entries := got.(map[string]any)["entries"].([]json.RawMessage); len(entries) != 0 {
		t.Errorf("entries %d, want 0", len(entries))
	}

	// cancel reaches the daemon
	if _, err := toolCancel([]byte(`{"name":"` + root + `","session":"deadbeef"}`)); err != nil {
		t.Fatal(err)
	}

	// stop refuses with a running turn
	if _, err := toolStop([]byte(`{"name":"` + root + `"}`)); err == nil || !strings.Contains(err.Error(), "force") {
		t.Errorf("stop with a running turn: %v, want the force hint", err)
	}
	// ... and answers with force
	if _, err := toolStop([]byte(`{"name":"` + root + `","force":true}`)); err != nil {
		t.Fatal(err)
	}
	if killed != "deadbeef" {
		t.Errorf("sessions ended before shutdown: %q, want deadbeef", killed)
	}
	_ = f
}

// an unknown instance gives a clear error, not a crash.
func TestToolsUnknownInstance(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    func() error
	}{
		{"status", func() error { _, err := toolStatus([]byte(`{"name":"/nonexistent-jcmcp-root"}`)); return err }},
		{"send", func() error {
			_, err := toolSend([]byte(`{"name":"/nonexistent-jcmcp-root","session":"s","text":"x"}`))
			return err
		}},
		{"tail", func() error {
			_, err := toolTail([]byte(`{"name":"/nonexistent-jcmcp-root","session":"s"}`))
			return err
		}},
		{"stop", func() error { _, err := toolStop([]byte(`{"name":"/nonexistent-jcmcp-root"}`)); return err }},
	} {
		if err := tc.f(); err == nil {
			t.Errorf("%s: no error for an unknown instance", tc.name)
		}
	}
	// a bad name is refused by the name rule
	if _, err := toolStatus([]byte(`{"name":"../escape"}`)); err == nil {
		t.Error("path escape accepted as a bare name")
	}
}

func TestSpawnPlanOutsideWorkspaceRefused(t *testing.T) {
	ws := t.TempDir()
	plan := filepath.Join(t.TempDir(), "PLAN.md")
	os.WriteFile(plan, []byte("# plan\n"), 0o600)
	_, err := toolSpawn([]byte(`{"name":"outside","workspace":"` + ws + `","prompt":"p","plan_file":"` + plan + `"}`))
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("err = %v", err)
	}
	link := filepath.Join(ws, "PLAN.md")
	os.Symlink(plan, link)
	_, err = toolSpawn([]byte(`{"name":"outside","workspace":"` + ws + `","prompt":"p","plan_file":"` + link + `"}`))
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("symlink: err = %v", err)
	}
}

func TestWriteConfigCallerModel(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := writeConfig(cfg, &Instance{Name: "m", Model: "glm-x"}, "/bin/true", nil, "local"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(cfg)
	if !strings.Contains(string(b), "model = glm-x\n") {
		t.Fatalf("config:\n%s", b)
	}
}
