// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// The generic part: initialize, tools/list, tools/call and the error paths,
// against dummy tools. The junocode-specific table is tested in cmd.

package mcpserver

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// runServer starts a server over a pipe and returns the writing end of its
// input and a scanner over its output.
func runServer(t *testing.T, tools map[string]Tool) (*bufio.Writer, *bufio.Scanner) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := New(inR, outW, "demo-mcp", "9.9.9", tools)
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
	return bufio.NewWriter(inW), bufio.NewScanner(outR)
}

// ask writes one request and reads the answer with the same id.
func ask(t *testing.T, w *bufio.Writer, sc *bufio.Scanner, id int, method string, params any) map[string]any {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(string(b) + "\n"); err != nil {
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

func dummyTools() map[string]Tool {
	return map[string]Tool{
		"zeta":  {Desc: "last", Schema: map[string]any{"type": "object"}, Run: func(json.RawMessage) (any, error) { return map[string]any{"v": 1}, nil }},
		"alpha": {Desc: "first", Schema: map[string]any{"type": "object"}, Run: func(json.RawMessage) (any, error) { return nil, nil }},
		"fail":  {Desc: "refuses", Schema: map[string]any{"type": "object"}, Run: func(json.RawMessage) (any, error) { return nil, errors.New("nope") }},
	}
}

// initialize announces the protocol version and the name we were built with;
// tools/list is sorted and carries the schema of every tool.
func TestInitializeAndList(t *testing.T) {
	w, sc := runServer(t, dummyTools())

	r := ask(t, w, sc, 1, "initialize", map[string]any{})
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", r)
	}
	if res["protocolVersion"] != ProtoVersion {
		t.Errorf("protocolVersion %v, want %s", res["protocolVersion"], ProtoVersion)
	}
	info := res["serverInfo"].(map[string]any)
	if info["name"] != "demo-mcp" || info["version"] != "9.9.9" {
		t.Errorf("serverInfo %v", info)
	}

	r = ask(t, w, sc, 2, "tools/list", nil)
	tools := r["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools/list has %d tools, want 3", len(tools))
	}
	var names []string
	for _, tm := range tools {
		m := tm.(map[string]any)
		names = append(names, m["name"].(string))
		if m["description"] == nil || m["inputSchema"] == nil {
			t.Errorf("tool %v lacks description or schema", m)
		}
	}
	if strings.Join(names, ",") != "alpha,fail,zeta" {
		t.Errorf("tools/list order %v, want sorted", names)
	}
}

// tools/call answers a value, the bare "ok" for nothing, and a tool error as
// isError; unknown tools, bad params and unknown methods are JSON-RPC errors.
func TestCallAndErrors(t *testing.T) {
	w, sc := runServer(t, dummyTools())

	r := ask(t, w, sc, 1, "tools/call", map[string]any{"name": "zeta", "arguments": map[string]any{}})
	text := contentText(t, r)
	if !strings.Contains(text, `"v": 1`) {
		t.Errorf("zeta: %s", text)
	}
	if isErr(t, r) {
		t.Errorf("zeta flagged as an error: %s", text)
	}

	r = ask(t, w, sc, 2, "tools/call", map[string]any{"name": "alpha", "arguments": map[string]any{}})
	if text := contentText(t, r); text != "ok" {
		t.Errorf("nil result: %q, want ok", text)
	}

	r = ask(t, w, sc, 3, "tools/call", map[string]any{"name": "fail", "arguments": map[string]any{}})
	if !isErr(t, r) {
		t.Errorf("a failing tool is not flagged: %s", contentText(t, r))
	} else if text := contentText(t, r); text != "nope" {
		t.Errorf("tool error: %q", text)
	}

	r = ask(t, w, sc, 4, "tools/call", map[string]any{"name": "nope", "arguments": map[string]any{}})
	if errMsg(r) == nil {
		t.Error("unknown tool is not a JSON-RPC error")
	}
	r = ask(t, w, sc, 5, "tools/call", nil)
	if errMsg(r) == nil {
		t.Error("bad params is not a JSON-RPC error")
	}
	r = ask(t, w, sc, 6, "bogus/method", nil)
	if errMsg(r) == nil {
		t.Error("unknown method is not a JSON-RPC error")
	}
}

// A line that is not JSON gets -32700; a notification (no id) is answered
// with nothing, so the next request's answer is the first line out.
func TestParseErrorAndNotification(t *testing.T) {
	w, sc := runServer(t, dummyTools())

	if _, err := w.WriteString("not json\n"); err != nil {
		t.Fatal(err)
	}
	// notifications carry no id
	n, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(string(n) + "\n"); err != nil {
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
		e, _ := r["error"].(map[string]any)
		if e == nil {
			t.Fatalf("first answer is not the parse error: %v", r)
		}
		if int(e["code"].(float64)) != errParse {
			t.Errorf("code %v, want %d", e["code"], errParse)
		}
		break
	}
	// a notification before a real request is answered with nothing: the next
	// answer is that request's
	r := ask(t, w, sc, 7, "tools/list", nil)
	if errMsg(r) != nil {
		t.Errorf("loop dead after a notification: %v", r)
	}
}

// contentText is the first text content of a tools/call reply.
func contentText(t *testing.T, r map[string]any) string {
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
	return s
}

func isErr(t *testing.T, r map[string]any) bool {
	t.Helper()
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", r)
	}
	v, _ := res["isError"].(bool)
	return v
}

func errMsg(r map[string]any) any { return r["error"] }
