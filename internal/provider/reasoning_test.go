// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

// The running turn's assistant steps carry their reasoning back; older turns do not.
func TestBodySendsCurrentTurnReasoning(t *testing.T) {
	o := &OpenAI{Model: "m"}
	b, err := o.body(Request{Messages: []Message{
		{Role: "system", Content: "s"},
		{Role: "user", Content: "old"},
		{Role: "assistant", Content: "a", Reasoning: "OLD-THINK"},
		{Role: "user", Content: "new"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{}`)}}, Reasoning: "NEW-THINK"},
		{Role: "tool", ToolCallID: "c1", Content: "out"},
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Messages[2]["reasoning_content"]; ok {
		t.Error("reasoning of an earlier turn was sent")
	}
	if got.Messages[4]["reasoning_content"] != "NEW-THINK" {
		t.Errorf("current-turn reasoning missing: %v", got.Messages[4])
	}
}

func TestBodyCacheTTL(t *testing.T) {
	o := &OpenAI{CacheTTL: "1h"}
	req := Request{Messages: []Message{{Role: "system", Content: "s"}, {Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a"}, {Role: "user", Content: "u2"}}}
	b, err := o.body(req, true)
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Messages []struct {
			Role  string
			Cache *struct{ Type, TTL string } `json:"cache_control"`
		}
	}
	json.Unmarshal(b, &w)
	want := []bool{true, false, true, true}
	for i, m := range w.Messages {
		if (m.Cache != nil) != want[i] || m.Cache != nil && (m.Cache.Type != "ephemeral" || m.Cache.TTL != "1h") {
			t.Fatalf("message %d (%s): cache %+v", i, m.Role, m.Cache)
		}
	}
	o.CacheTTL = ""
	if b, _ := o.body(req, true); strings.Contains(string(b), "cache_control") {
		t.Fatal("cache_control sent without cache-ttl")
	}
}
