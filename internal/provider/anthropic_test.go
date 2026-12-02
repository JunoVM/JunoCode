// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fixture = `event: message_start
data: {"type":"message_start","message":{"id":"m","usage":{"input_tokens":10,"cache_read_input_tokens":40,"cache_creation_input_tokens":5,"output_tokens":1}}}

event: ping
data: {"type":"ping"}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm "}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"x"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hel"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}

event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu1","name":"bash","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"comm"}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"and\":\"ls\"}"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":33}}

event: message_stop
data: {"type":"message_stop"}

`

func collect(ch <-chan Chunk) (text, reason string, calls []ToolCall, u *Usage, restarts int, err error) {
	for c := range ch {
		text += c.Delta
		reason += c.Reasoning
		if c.ToolCall != nil {
			calls = append(calls, *c.ToolCall)
		}
		if c.Usage != nil {
			u = c.Usage
		}
		if c.Restart {
			restarts++
			text, reason, calls = "", "", nil
		}
		if c.Err != nil {
			err = c.Err
		}
	}
	return
}

func TestAnthropicStreamFixture(t *testing.T) {
	var gotBody map[string]any
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &gotBody)
		sse(w, fixture)
	}))
	defer srv.Close()
	a := NewAnthropic(srv.URL, "claude-x", nil)
	ch, err := a.Stream(context.Background(), Request{Messages: []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
		Tools: []Tool{ProposeTool}})
	if err != nil {
		t.Fatal(err)
	}
	text, reason, calls, u, _, err := collect(ch)
	if err != nil || text != "Hello" || reason != "hmm " {
		t.Fatalf("%q %q %v", text, reason, err)
	}
	if len(calls) != 1 || calls[0].ID != "tu1" || calls[0].Name != "bash" || string(calls[0].Arguments) != `{"command":"ls"}` {
		t.Fatalf("%+v", calls)
	}
	if u == nil || u.Prompt != 55 || u.Cached != 40 || u.CacheCreation != 5 || u.Completion != 33 {
		t.Fatalf("%+v", u)
	}
	if hdr.Get("anthropic-version") != "2023-06-01" || gotBody["model"] != "claude-x" || gotBody["max_tokens"].(float64) != DefaultMaxTokens || gotBody["stream"] != true {
		t.Fatalf("%v %v", hdr, gotBody)
	}
}

func TestAnthropicBodyMapping(t *testing.T) {
	a := NewAnthropic("https://x/v1", "m", nil)
	a.MaxTokens = 99
	b, err := a.body(Request{
		Messages: []Message{
			{Role: "system", Content: "S"},
			{Role: "user", Content: "q"},
			{Role: "assistant", Content: "t", ToolCalls: []ToolCall{{ID: "a", Name: "n", Arguments: json.RawMessage(`{"x":1}`)}, {ID: "b", Name: "n"}}},
			{Role: "tool", ToolCallID: "a", Content: "r1"},
			{Role: "tool", ToolCallID: "b", Content: "r2"},
		},
		Tools: []Tool{{Name: "n", Description: "d", Parameters: json.RawMessage(`{"type":"object"}`)}, {Name: "o"}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		MaxTokens int `json:"max_tokens"`
		System    []struct {
			CC *aCache `json:"cache_control"`
		} `json:"system"`
		Messages []aMsg  `json:"messages"`
		Tools    []aTool `json:"tools"`
	}
	json.Unmarshal(b, &v)
	if v.MaxTokens != 99 || len(v.System) != 1 || v.System[0].CC == nil {
		t.Fatalf("%s", b)
	}
	if len(v.Messages) != 3 || len(v.Messages[1].Content) != 3 || string(v.Messages[1].Content[2].Input) != "{}" {
		t.Fatalf("%s", b)
	}
	res := v.Messages[2].Content
	if v.Messages[2].Role != "user" || len(res) != 2 || res[0].Type != "tool_result" || res[0].ToolUseID != "a" || res[1].CacheControl == nil || res[0].CacheControl != nil {
		t.Fatalf("%s", b)
	}
	if v.Tools[0].CacheControl != nil || v.Tools[1].CacheControl == nil || string(v.Tools[1].InputSchema) != `{"type":"object"}` {
		t.Fatalf("%s", b)
	}
	if a.endpoint() != "https://x/v1/messages" {
		t.Fatal(a.endpoint())
	}
}

func TestAnthropicErrorEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad\"}}\n\n")
	}))
	defer srv.Close()
	ch, _ := NewAnthropic(srv.URL, "m", nil).Stream(context.Background(), Request{})
	if _, _, _, _, _, err := collect(ch); err == nil || !strings.Contains(err.Error(), "invalid_request_error: bad") {
		t.Fatal(err)
	}
}

func TestAnthropicOverloadedRetried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			sse(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"o\"}}\n\n")
			return
		}
		sse(w, fixture)
	}))
	defer srv.Close()
	ch, _ := NewAnthropic(srv.URL, "m", nil).Stream(context.Background(), Request{})
	if text, _, _, _, _, err := collect(ch); err != nil || text != "Hello" || n.Load() != 2 {
		t.Fatalf("%q %v %d", text, err, n.Load())
	}
}

func TestAnthropic529Retried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(529)
			return
		}
		io.WriteString(w, `{"content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"t","name":"n","input":{"a":1}}],"usage":{"input_tokens":3,"output_tokens":4}}`)
	}))
	defer srv.Close()
	r, err := NewAnthropic(srv.URL, "m", nil).Complete(context.Background(), Request{})
	if err != nil || r.Text != "ok" || len(r.ToolCalls) != 1 || r.Usage.Prompt != 3 || n.Load() != 3 {
		t.Fatalf("%+v %v %d", r, err, n.Load())
	}
}

func TestAnthropicStallRestart(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			sse(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{}}\n\n"+
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"par\"}}\n\n")
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		sse(w, fixture)
	}))
	defer srv.Close()
	a := NewAnthropic(srv.URL, "m", nil)
	a.Idle = 150 * time.Millisecond
	ch, _ := a.Stream(context.Background(), Request{})
	text, _, _, _, restarts, err := collect(ch)
	if err != nil || restarts != 1 || text != "Hello" || n.Load() != 2 {
		t.Fatalf("%q %d %v %d", text, restarts, err, n.Load())
	}
}

// thinking and effort shape the request body; no thinking budget and no
// enabled block is ever sent.
func TestAnthropicThinkingEffortBody(t *testing.T) {
	for _, tc := range []struct {
		name, thinking, effort string
		want, not              []string
	}{
		{"default", "", "", nil, []string{`"thinking"`, `"output_config"`, "budget_tokens", `"enabled"`}},
		{"off", "off", "", nil, []string{`"thinking"`, `"output_config"`}},
		{"adaptive", "adaptive", "", []string{`"thinking":{"type":"adaptive","display":"summarized"}`},
			[]string{`"output_config"`, "budget_tokens", `"enabled"`}},
		{"effort", "", "xhigh", []string{`"output_config":{"effort":"xhigh"}`},
			[]string{`"thinking"`, "budget_tokens"}},
		{"both", "adaptive", "max", []string{`"thinking":{"type":"adaptive","display":"summarized"}`,
			`"output_config":{"effort":"max"}`}, []string{"budget_tokens", `"enabled"`}},
	} {
		a := NewAnthropic("https://x/v1", "m", nil)
		a.Thinking, a.Effort = tc.thinking, tc.effort
		b, err := a.body(Request{Messages: []Message{{Role: "user", Content: "q"}}}, false)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		s := string(b)
		for _, w := range tc.want {
			if !strings.Contains(s, w) {
				t.Errorf("%s: missing %s in %s", tc.name, w, s)
			}
		}
		for _, w := range tc.not {
			if strings.Contains(s, w) {
				t.Errorf("%s: unexpected %s in %s", tc.name, w, s)
			}
		}
	}
}

// streamFixture runs the fixture stream once and returns its reasoning blocks.
func streamFixture(t *testing.T) []json.RawMessage {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sse(w, fixture) }))
	defer srv.Close()
	ch, err := NewAnthropic(srv.URL, "claude-x", nil).Stream(context.Background(),
		Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	var blocks []json.RawMessage
	for c := range ch {
		if c.Err != nil {
			t.Fatal(c.Err)
		}
		if c.ReasoningBlock != nil {
			blocks = append(blocks, c.ReasoningBlock)
		}
	}
	return blocks
}

// A streamed thinking block comes back whole: one raw block carrying the
// full signature the deltas gave it.
func TestAnthropicStreamReasoningBlock(t *testing.T) {
	blocks := streamFixture(t)
	if len(blocks) != 1 || string(blocks[0]) != `{"type":"thinking","thinking":"hmm ","signature":"x"}` {
		t.Fatalf("%s", blocks)
	}
}

// The follow-up request replays the block byte-identical, ahead of the
// tool_use block.
func TestAnthropicFollowUpReasoningBlock(t *testing.T) {
	blocks := streamFixture(t)
	a := NewAnthropic("https://x/v1", "m", nil)
	b, err := a.body(Request{Messages: []Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "Hello", ReasoningBlocks: blocks,
			ToolCalls: []ToolCall{{ID: "tu1", Name: "bash", Arguments: json.RawMessage(`{"command":"ls"}`)}}},
		{Role: "tool", ToolCallID: "tu1", Content: "ok"},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Messages []struct {
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(b, &v); err != nil || len(v.Messages) != 3 {
		t.Fatalf("%s %v", b, err)
	}
	c := v.Messages[1].Content
	if len(c) != 3 || string(c[0]) != string(blocks[0]) {
		t.Fatalf("content %s want block %s", c, blocks[0])
	}
	var k struct {
		Type string `json:"type"`
	}
	json.Unmarshal(c[1], &k)
	if k.Type != "text" {
		t.Fatalf("second block %s", c[1])
	}
	json.Unmarshal(c[2], &k)
	if k.Type != "tool_use" {
		t.Fatalf("third block %s", c[2])
	}
	if i, j := strings.Index(string(b), string(blocks[0])), strings.Index(string(b), `"tool_use"`); i < 0 || i > j {
		t.Fatalf("block not before tool_use in %s", b)
	}
}

// A non-stream reply keeps each thinking block's exact JSON, redacted
// blocks included.
func TestAnthropicCompleteReasoningBlocks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"content":[{"type":"thinking","thinking":"t1","signature":"s1"},`+
			`{"type":"redacted_thinking","data":"D1"},{"type":"text","text":"hi"}],`+
			`"usage":{"input_tokens":3,"output_tokens":4}}`)
	}))
	defer srv.Close()
	r, err := NewAnthropic(srv.URL, "m", nil).Complete(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "hi" || r.Reasoning != "t1" || len(r.ReasoningBlocks) != 2 {
		t.Fatalf("%+v", r)
	}
	if string(r.ReasoningBlocks[0]) != `{"type":"thinking","thinking":"t1","signature":"s1"}` ||
		string(r.ReasoningBlocks[1]) != `{"type":"redacted_thinking","data":"D1"}` {
		t.Fatalf("%s", r.ReasoningBlocks)
	}
}
