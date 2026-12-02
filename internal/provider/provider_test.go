// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func script(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "m.json")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func req(q string) Request {
	return Request{Messages: []Message{{Role: "system", Content: "s"}, {Role: "user", Content: q}}}
}

func TestMockDeterministic(t *testing.T) {
	m, err := New("mock:" + script(t, `{"responses":[
		{"match":"list","text":"try ls","command":"ls -la"},
		{"text":"first"},{"text":"second"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r, _ := m.Complete(ctx, req("please list files"))
	if r.Text != "try ls" || Command(r.ToolCalls) != "ls -la" {
		t.Fatalf("%+v", r)
	}
	var seq []string
	for i := 0; i < 3; i++ {
		r, _ := m.Complete(ctx, req("zzz"))
		seq = append(seq, r.Text)
	}
	if strings.Join(seq, ",") != "first,second,first" {
		t.Fatal(seq)
	}
	ch, err := m.Stream(ctx, req("list"))
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var calls []ToolCall
	for c := range ch {
		text += c.Delta
		if c.ToolCall != nil {
			calls = append(calls, *c.ToolCall)
		}
	}
	if text != "try ls" || Command(calls) != "ls -la" {
		t.Fatalf("%q %v", text, calls)
	}
}

func TestMockEchoAndErrors(t *testing.T) {
	m, _ := New("mock")
	r, _ := m.Complete(context.Background(), req("hello"))
	if !strings.Contains(r.Text, "hello") {
		t.Fatal(r.Text)
	}
	if _, err := New("nope"); err == nil {
		t.Fatal("unknown provider accepted")
	}
	if _, err := New("mock:" + script(t, "{")); err == nil {
		t.Fatal("bad script accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Stream(ctx, req("x")); err == nil {
		t.Fatal("cancelled context accepted")
	}
}

func TestOpenAIUsage(t *testing.T) {
	const reply = `{"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":1200,"completion_tokens":40,` +
		`"prompt_tokens_details":{"cached_tokens":1000},"completion_tokens_details":{"reasoning_tokens":7}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(readAll(r), `"stream":true`) {
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"h\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2,\"cache_read_input_tokens\":4,\"cache_creation_input_tokens\":3}}\n\ndata: [DONE]\n\n")
			return
		}
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	o := NewOpenAI(srv.URL, "m", nil)
	r, err := o.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
	if err != nil || r.Usage == nil || *r.Usage != (Usage{Prompt: 1200, Completion: 40, Cached: 1000, Reasoning: 7}) {
		t.Fatalf("%v %+v", err, r.Usage)
	}
	ch, err := o.Stream(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	var u *Usage
	for c := range ch {
		if c.Usage != nil {
			u = c.Usage
		}
	}
	if u == nil || *u != (Usage{Prompt: 9, Completion: 2, Cached: 4, CacheCreation: 3}) {
		t.Fatalf("%+v", u)
	}
}

func readAll(r *http.Request) string {
	b, _ := io.ReadAll(r.Body)
	return string(b)
}
