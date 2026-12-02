// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"encoding/json"
	"strings"
	"testing"
)

func rec(t *testing.T, s string) json.RawMessage {
	t.Helper()
	return json.RawMessage(s)
}

// The transcript turns become user/assistant/tool messages, one turn each.
func TestTranscriptHistory(t *testing.T) {
	recs := []json.RawMessage{
		rec(t, `{"kind":"user","text":"fix a.txt"}`),
		rec(t, `{"kind":"assistant","text":"reading","tools":["bash"]}`),
		rec(t, `{"kind":"tool_call","id":"c1","name":"bash","args":{"command":"cat a.txt"}}`),
		rec(t, `{"kind":"tool_result","id":"c1","name":"bash","ok":true,"summary":"bad","bytes":4,"ms":3}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":"done"}`),
		rec(t, `{"kind":"error","error":"provider stall"}`), // not part of a turn
	}
	h := transcriptHistory(recs)
	if len(h) != 3 {
		t.Fatalf("messages = %d: %+v", len(h), h)
	}
	if h[0].Role != "user" || h[0].Content != "fix a.txt" {
		t.Errorf("h0 = %+v", h[0])
	}
	if h[1].Role != "assistant" || h[1].Content != "reading" || len(h[1].ToolCalls) != 1 {
		t.Errorf("h1 = %+v", h[1])
	}
	if h[1].ToolCalls[0].Name != "bash" || string(h[1].ToolCalls[0].Arguments) != `{"command":"cat a.txt"}` {
		t.Errorf("tool call = %+v", h[1].ToolCalls[0])
	}
	if h[2].Role != "tool" || h[2].ToolCallID != "c1" || h[2].Content != "bad" {
		t.Errorf("h2 = %+v (want the summary \"bad\")", h[2])
	}
	// a failed tool result is marked; a successful one keeps its summary
	recs2 := []json.RawMessage{
		rec(t, `{"kind":"user","text":"go"}`),
		rec(t, `{"kind":"tool_result","id":"c2","name":"bash","ok":false,"summary":"exit 3","error":"boom"}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":""}`),
	}
	h2 := transcriptHistory(recs2)
	if len(h2) != 2 || h2[1].Content != "error: boom" {
		t.Errorf("failed result: %+v", h2)
	}
	// a tool_call with no assistant record ahead still yields a message
	h3 := transcriptHistory([]json.RawMessage{rec(t, `{"kind":"user","text":"x"}`),
		rec(t, `{"kind":"tool_call","id":"c","name":"write","args":{"filePath":"f"}}`),
		rec(t, `{"kind":"turn_end","reason":"max_steps","steps":1,"text":""}`)})
	if len(h3) != 2 || len(h3[1].ToolCalls) != 1 {
		t.Errorf("dangling call: %+v", h3)
	}
}

// A turn with no user record is dropped, not attached to the next one.
func TestTranscriptHistorySkipsHeadless(t *testing.T) {
	recs := []json.RawMessage{
		rec(t, `{"kind":"assistant","text":"stray"}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":"stray"}`),
		rec(t, `{"kind":"user","text":"real"}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":""}`),
	}
	h := transcriptHistory(recs)
	if len(h) != 1 || h[0].Content != "real" {
		t.Errorf("history = %+v", h)
	}
}

// The summary names the user messages and the tools run.
func TestResumeSummary(t *testing.T) {
	h := transcriptHistory([]json.RawMessage{
		rec(t, `{"kind":"user","text":"remember MARKER42\nsecond line"}`),
		rec(t, `{"kind":"assistant","text":"noted","tools":[]}`),
		rec(t, `{"kind":"tool_call","id":"c1","name":"bash","args":{}}`),
		rec(t, `{"kind":"tool_result","id":"c1","ok":true}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":""}`),
	})
	s := resumeSummary(h)
	for _, want := range []string{"user: remember MARKER42", "ran bash"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	// a second user message makes the first one summary material
	if s := resumeSummary(transcriptHistory([]json.RawMessage{
		rec(t, `{"kind":"user","text":"earlier"}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":""}`),
		rec(t, `{"kind":"user","text":"latest"}`),
		rec(t, `{"kind":"turn_end","reason":"final","steps":1,"text":""}`)})); !strings.Contains(s, "user: earlier") {
		t.Errorf("two turns gave no summary:\n%s", s)
	}
}
