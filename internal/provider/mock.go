// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
)

// MockScript is the JSON file the mock reads. The first entry whose Match is
// a substring of the last user message answers; an entry without Match
// answers when none matched, in file order. Echo makes the text the received
// request instead, so a test can see the context the daemon built.
//
//	{"responses":[{"match":"list","text":"try ls","command":"ls -la"}]}
//
// With Steps the mock is a sequence instead: every call answers with the next
// step whatever was asked, and after the last one with "(script finished)".
// Tool calls in a step carry their arguments as JSON.
//
// A response entry answers once per user turn: when the last message is a
// tool result the mock gives the final reply instead, the Text of the first
// plain entry without tool calls, or "(done)". Command becomes a call to
// propose_command when the request offers it (the shell), else to bash (the
// agent); ToolCalls are sent as written, so they must name tools the session
// offers.
type MockScript struct {
	Responses []MockResponse `json:"responses"`
	Steps     []MockResponse `json:"steps,omitempty"`
}

// MockResponse is one scripted answer.
type MockResponse struct {
	Match     string     `json:"match,omitempty"`
	Text      string     `json:"text,omitempty"`
	Reasoning string     `json:"reasoning,omitempty"`
	Echo      bool       `json:"echo,omitempty"`
	Command   string     `json:"command,omitempty"` // shorthand for a propose_command call
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	Usage     *Usage     `json:"usage,omitempty"`
}

// Mock is a deterministic provider.
type Mock struct {
	mu     sync.Mutex
	script MockScript
	next   int
	steps  int
}

// Requests returns how many answers the mock has given in step mode.
func (m *Mock) Requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.steps
}

// NewMock loads the script at path; an empty path gives a mock that echoes.
func NewMock(path string) (*Mock, error) {
	m := &Mock{}
	if path == "" {
		m.script.Responses = []MockResponse{{Echo: true}}
		return m, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m.script); err != nil {
		return nil, fmt.Errorf("mock script %s: %w", path, err)
	}
	return m, nil
}

func lastUser(req Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			return req.Messages[i].Content
		}
	}
	return ""
}

func (m *Mock) pick(req Request) Response {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.script.Steps) > 0 {
		i := m.steps
		m.steps++
		if i >= len(m.script.Steps) {
			return Response{Text: "(script finished)"}
		}
		r := m.script.Steps[i]
		out := Response{Text: r.Text, Reasoning: r.Reasoning, Usage: r.Usage, ToolCalls: append([]ToolCall(nil), r.ToolCalls...)}
		for j := range out.ToolCalls {
			if out.ToolCalls[j].ID == "" {
				out.ToolCalls[j].ID = fmt.Sprintf("m%d_%d", i, j)
			}
		}
		return out
	}
	if n := len(req.Messages); n > 0 && req.Messages[n-1].Role != "user" {
		for _, c := range m.script.Responses {
			if c.Match == "" && !c.Echo && c.Command == "" && len(c.ToolCalls) == 0 {
				return Response{Text: c.Text, Usage: c.Usage}
			}
		}
		return Response{Text: "(done)"}
	}
	q := lastUser(req)
	var r *MockResponse
	for i := range m.script.Responses {
		c := &m.script.Responses[i]
		if c.Match != "" && strings.Contains(q, c.Match) {
			r = c
			break
		}
	}
	if r == nil {
		var plain []*MockResponse
		for i := range m.script.Responses {
			if m.script.Responses[i].Match == "" {
				plain = append(plain, &m.script.Responses[i])
			}
		}
		if len(plain) == 0 {
			return Response{Text: "(no scripted answer)"}
		}
		r = plain[m.next%len(plain)]
		m.next++
	}
	out := Response{Text: r.Text, Usage: r.Usage, ToolCalls: append([]ToolCall(nil), r.ToolCalls...)}
	if r.Echo {
		b, _ := json.Marshal(req.Messages)
		out.Text = lastUser(req) + "\n--messages--\n" + string(b)
	}
	if r.Command != "" {
		args, _ := json.Marshal(map[string]string{"command": r.Command})
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: "mock", Name: commandTool(req), Arguments: args})
	}
	return out
}

// commandTool is the tool a Command shorthand calls: propose_command where
// offered, else bash where offered.
func commandTool(req Request) string {
	bash := false
	for _, t := range req.Tools {
		switch t.Name {
		case ProposeCommand:
			return ProposeCommand
		case "bash":
			bash = true
		}
	}
	if bash {
		return "bash"
	}
	return ProposeCommand
}

// Complete implements Provider.
func (m *Mock) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	return m.pick(req), nil
}

// Stream implements Provider: the text in pieces of at most 16 bytes on rune
// boundaries, then the tool calls.
func (m *Mock) Stream(ctx context.Context, req Request) (<-chan Chunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := m.pick(req)
	ch := make(chan Chunk)
	go func() {
		defer close(ch)
		send := func(c Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if r.Reasoning != "" && !send(Chunk{Reasoning: r.Reasoning}) {
			return
		}
		rs := []rune(r.Text)
		for len(rs) > 0 {
			n := min(8, len(rs))
			if !send(Chunk{Delta: string(rs[:n])}) {
				return
			}
			rs = rs[n:]
		}
		for i := range r.ToolCalls {
			if !send(Chunk{ToolCall: &r.ToolCalls[i]}) {
				return
			}
		}
		if r.Usage != nil {
			send(Chunk{Usage: r.Usage})
		}
	}()
	return ch, nil
}
