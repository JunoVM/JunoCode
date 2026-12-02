// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"strings"
	"testing"
)

func TestImagesOnWire(t *testing.T) {
	req := Request{Messages: []Message{
		{Role: "user", Content: "look"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "view_image", Arguments: []byte(`{}`)}}},
		{Role: "tool", ToolCallID: "c1", Content: "attached", Images: []Image{{Mime: "image/png", Data: "QUJD"}}},
	}}
	b, err := (&OpenAI{Model: "m"}).body(req, false)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, `"image_url":{"url":"data:image/png;base64,QUJD"}`) || !strings.Contains(s, `"tool_call_id":"c1"`) {
		t.Fatalf("openai body: %s", s)
	}
	ab, err := (&Anthropic{Model: "m"}).body(req, false)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(ab); !strings.Contains(s, `"source":{"type":"base64","media_type":"image/png","data":"QUJD"}`) {
		t.Fatalf("anthropic body: %s", s)
	}
}
