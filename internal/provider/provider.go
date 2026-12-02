// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package provider is the LLM backend interface of the daemon.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Message is one chat turn; Role is system, user, assistant or tool.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // assistant turns
	ToolCallID string     `json:"tool_call_id,omitempty"` // tool results
	Reasoning  string     `json:"reasoning,omitempty"`    // assistant turns: thinking, sent back while its turn runs
	// ReasoningBlocks are the thinking blocks of an assistant turn, exact
	// JSON, sent back unchanged by the provider that produced them.
	ReasoningBlocks []json.RawMessage `json:"reasoning_blocks,omitempty"`
	// Images ride with a tool result (view_image); providers send them as
	// image parts after it.
	Images []Image `json:"images,omitempty"`
}

// Image is one picture for the model; Data is base64.
type Image struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
}

// Tool describes a function the model may call; Parameters is a JSON schema.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Request is one completion request.
type Request struct {
	Model    string    `json:"model,omitempty"`
	Messages []Message `json:"messages"`
	Tools    []Tool    `json:"tools,omitempty"`
	// Session is a stable random id of the conversation; providers may send it
	// in a header. It is never logged.
	Session string `json:"-"`
}

// ToolCall is a call the model made.
type ToolCall struct {
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Usage is the token accounting of one reply; zero fields are unknown.
type Usage struct {
	Prompt        int `json:"prompt"`
	Completion    int `json:"completion"`
	Cached        int `json:"cached,omitempty"`         // prompt tokens served from the cache
	CacheCreation int `json:"cache_creation,omitempty"` // prompt tokens written to the cache
	Reasoning     int `json:"reasoning,omitempty"`
}

// ToolResult is one replayed tool output (resuming an agent session).
type ToolResult struct {
	ID   string
	Text string
}

// Response is a complete reply.
type Response struct {
	Usage     *Usage `json:"usage,omitempty"`
	Text      string `json:"text"`
	Reasoning string `json:"reasoning,omitempty"` // kept on the assistant message for the running turn
	// ReasoningBlocks are the reply's thinking blocks as raw JSON, kept on
	// the assistant message so the next request can send them back.
	ReasoningBlocks []json.RawMessage `json:"reasoning_blocks,omitempty"`
	ToolCalls       []ToolCall        `json:"tool_calls,omitempty"`
}

// Chunk is one piece of a streamed reply. A tool call arrives whole in
// ToolCall; the channel is closed after the last chunk, Err set on failure.
type Chunk struct {
	Delta     string
	Reasoning string
	// ReasoningBlock is one whole thinking block, raw JSON; the receiver
	// keeps it on the assistant message in arrival order.
	ReasoningBlock json.RawMessage
	ToolCall       *ToolCall
	Usage          *Usage
	Err            error
	// Restart: drop the text, reasoning and tool calls received so far; a
	// fresh attempt follows. Usage already sent still counts. Note is for the user.
	Restart bool
	Note    string
}

// Provider is an LLM backend.
type Provider interface {
	Complete(ctx context.Context, req Request) (Response, error)
	Stream(ctx context.Context, req Request) (<-chan Chunk, error)
}

// ProposeCommand is the tool the shell offers: its argument becomes editable
// input at the prompt and is never run by the daemon.
const ProposeCommand = "propose_command"

// ProposeTool is the schema of ProposeCommand.
var ProposeTool = Tool{
	Name:        ProposeCommand,
	Description: "Propose one shell command for the user to review and run.",
	Parameters:  json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`),
}

// Command returns the command proposed by the tool calls, if any.
func Command(calls []ToolCall) string {
	for _, c := range calls {
		if c.Name != ProposeCommand {
			continue
		}
		var a struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(c.Arguments, &a) == nil && a.Command != "" {
			return a.Command
		}
	}
	return ""
}

// New builds the provider named by spec: "mock" or "mock:SCRIPT.json".
func New(spec string) (Provider, error) {
	name, arg, _ := strings.Cut(spec, ":")
	switch name {
	case "", "mock":
		return NewMock(arg)
	}
	return nil, fmt.Errorf("provider: unknown provider %q", name)
}
