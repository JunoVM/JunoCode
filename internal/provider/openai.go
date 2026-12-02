// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultOpenAIMaxTokens is the reply cap sent when none is configured.
const DefaultOpenAIMaxTokens = 32000

// OpenAI is a client of an OpenAI-compatible chat-completions endpoint. It
// holds no key: the request goes to URL through Client, and whatever sits on
// the way (a juno egress route) adds the credential.
type OpenAI struct {
	URL    string // base, without /chat/completions
	Model  string
	Client *http.Client
	// SessionHeader, when set, names a request header that carries
	// Request.Session (or a per-provider random id when that is empty).
	SessionHeader string
	// Idle aborts a stream that delivers no bytes for this long; 0 = 120 s.
	Idle time.Duration
	// Headers are extra request headers (not credentials for remote hosts).
	Headers map[string]string
	// MaxTokens caps the reply (max_tokens); 0 = DefaultOpenAIMaxTokens.
	MaxTokens int
	// CacheTTL, when set ("5m", "1h"), marks the first two system messages
	// and the last two others with cache_control {type: ephemeral, ttl}, the
	// openai-compatible form of explicit prompt caching.
	CacheTTL string

	fallback string
	once     sync.Once
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CacheRead        int `json:"cache_read_input_tokens"`
	CacheCreation    int `json:"cache_creation_input_tokens"`
	PromptDetails    struct {
		Cached int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails struct {
		Reasoning int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (w *wireUsage) usage() *Usage {
	if w == nil || (w.PromptTokens == 0 && w.CompletionTokens == 0) {
		return nil
	}
	c := w.PromptDetails.Cached
	if c == 0 {
		c = w.CacheRead
	}
	return &Usage{Prompt: w.PromptTokens, Completion: w.CompletionTokens, Cached: c,
		CacheCreation: w.CacheCreation, Reasoning: w.CompletionDetails.Reasoning}
}

// NewOpenAI returns a provider that posts to base+"/chat/completions".
func NewOpenAI(base, model string, c *http.Client) *OpenAI {
	if c == nil {
		c = http.DefaultClient
	}
	return &OpenAI{URL: strings.TrimRight(base, "/"), Model: model, Client: c}
}

type wireCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *oURL  `json:"image_url,omitempty"`
}

type oURL struct {
	URL string `json:"url"`
}

type wireMsg struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"` // *string or []oPart
	ToolCalls  []wireCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Reasoning  string     `json:"reasoning_content,omitempty"`
	Cache      *aCache    `json:"cache_control,omitempty"`
}

func (o *OpenAI) body(req Request, stream bool) ([]byte, error) {
	model := req.Model
	if model == "" {
		model = o.Model
	}
	// Interleaved-thinking models need the reasoning of the running turn's
	// tool-call steps back; older turns drop it.
	lastUser := -1
	for i, m := range req.Messages {
		if m.Role == "user" {
			lastUser = i
		}
	}
	var msgs []wireMsg
	for i, m := range req.Messages {
		w := wireMsg{Role: m.Role, ToolCallID: m.ToolCallID}
		if m.Role == "assistant" && i > lastUser {
			w.Reasoning = m.Reasoning
		}
		if m.Content != "" || len(m.ToolCalls) == 0 {
			c := m.Content
			w.Content = &c
		}
		for i, c := range m.ToolCalls {
			wc := wireCall{Index: i, ID: c.ID, Type: "function"}
			wc.Function.Name = c.Name
			wc.Function.Arguments = string(c.Arguments)
			if wc.Function.Arguments == "" {
				wc.Function.Arguments = "{}"
			}
			w.ToolCalls = append(w.ToolCalls, wc)
		}
		msgs = append(msgs, w)
		if len(m.Images) > 0 {
			// tool messages carry text only: the images follow as a user turn
			parts := []oPart{{Type: "text", Text: "image from tool call " + m.ToolCallID}}
			for _, im := range m.Images {
				parts = append(parts, oPart{Type: "image_url", ImageURL: &oURL{"data:" + im.Mime + ";base64," + im.Data}})
			}
			msgs = append(msgs, wireMsg{Role: "user", Content: parts})
		}
	}
	if o.CacheTTL != "" {
		mark := &aCache{Type: "ephemeral", TTL: o.CacheTTL}
		sys, rest := 0, 0
		for i := range msgs {
			if msgs[i].Role == "system" && sys < 2 {
				msgs[i].Cache, sys = mark, sys+1
			}
		}
		for i := len(msgs) - 1; i >= 0 && rest < 2; i-- {
			if msgs[i].Role != "system" {
				msgs[i].Cache, rest = mark, rest+1
			}
		}
	}
	var opts *struct {
		Usage bool `json:"include_usage"`
	}
	if stream {
		opts = &struct {
			Usage bool `json:"include_usage"`
		}{true}
	}
	type fn struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	}
	type tool struct {
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	var tools []tool
	for _, t := range req.Tools {
		tools = append(tools, tool{"function", fn{t.Name, t.Description, t.Parameters}})
	}
	mt := o.MaxTokens
	if mt <= 0 {
		mt = DefaultOpenAIMaxTokens
	}
	choice := ""
	if len(tools) > 0 {
		choice = "auto"
	}
	return json.Marshal(struct {
		Model      string    `json:"model,omitempty"`
		MaxTokens  int       `json:"max_tokens"`
		Messages   []wireMsg `json:"messages"`
		Tools      []tool    `json:"tools,omitempty"`
		ToolChoice string    `json:"tool_choice,omitempty"`
		Stream     bool      `json:"stream"`
		Options    *struct {
			Usage bool `json:"include_usage"`
		} `json:"stream_options,omitempty"`
	}{model, mt, msgs, tools, choice, stream, opts})
}

func (o *OpenAI) post(ctx context.Context, req Request, stream bool) (*http.Response, error) {
	b, err := o.body(req, stream)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, "POST", o.URL+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	for k, v := range o.Headers {
		hr.Header.Set(k, v)
	}
	if o.SessionHeader != "" {
		sid := req.Session
		if sid == "" {
			o.once.Do(func() {
				var r [12]byte
				rand.Read(r[:])
				o.fallback = hex.EncodeToString(r[:])
			})
			sid = o.fallback
		}
		hr.Header.Set(o.SessionHeader, sid)
	}
	if stream {
		hr.Header.Set("Accept", "text/event-stream")
	}
	return doRetry(ctx, o.Client, hr, b)
}

// Complete implements Provider.
func (o *OpenAI) Complete(ctx context.Context, req Request) (Response, error) {
	resp, err := o.post(ctx, req, false)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	var r struct {
		Choices []struct {
			Message struct {
				Content          string     `json:"content"`
				Reasoning        string     `json:"reasoning"`
				ReasoningContent string     `json:"reasoning_content"`
				ToolCalls        []wireCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage *wireUsage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&r); err != nil {
		return Response{}, fmt.Errorf("provider: bad reply: %w", err)
	}
	if len(r.Choices) == 0 {
		return Response{}, fmt.Errorf("provider: reply has no choices")
	}
	m := r.Choices[0].Message
	out := Response{Usage: r.Usage.usage(), Text: m.Content, Reasoning: m.Reasoning + m.ReasoningContent}
	for _, c := range r.Choices[0].Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(c.Function.Arguments)})
	}
	return out, nil
}

// Stream implements Provider: server-sent events; text arrives as deltas, a
// tool call whole once the stream ends; see pump for the retry rules.
func (o *OpenAI) Stream(ctx context.Context, req Request) (<-chan Chunk, error) {
	return pump(ctx, o.Idle, func(c context.Context) (*http.Response, error) { return o.post(c, req, true) }, o.readStream)
}

// readStream pumps one response and reports whether content was sent. A
// non-nil error is a transport failure; protocol errors are sent as chunks.
func (o *OpenAI) readStream(body io.Reader, send func(Chunk) bool) (started bool, rerr error) {
	calls := map[int]*wireCall{}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	ended := false
	for sc.Scan() {
		line := sc.Text()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			ended = true
			break
		}
		var ev struct {
			Error   json.RawMessage `json:"error"`
			Usage   *wireUsage      `json:"usage"`
			Choices []struct {
				Delta struct {
					Content          string     `json:"content"`
					Reasoning        string     `json:"reasoning"`
					ReasoningContent string     `json:"reasoning_content"`
					ToolCalls        []wireCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			send(Chunk{Err: fmt.Errorf("provider: bad stream event: %w", err)})
			return started, nil
		}
		if len(ev.Error) > 0 && string(ev.Error) != "null" {
			if transientEvent(ev.Error) {
				return started, &retryErr{"provider: " + string(ev.Error)}
			}
			send(Chunk{Err: fmt.Errorf("provider: %s", ev.Error)})
			return started, nil
		}
		if u := ev.Usage.usage(); u != nil && !send(Chunk{Usage: u}) {
			return started, nil
		}
		for _, c := range ev.Choices {
			if c.FinishReason != "" {
				ended = true
			}
			if c.Delta.Reasoning+c.Delta.ReasoningContent != "" || c.Delta.Content != "" {
				started = true
			}
			if rs := c.Delta.Reasoning + c.Delta.ReasoningContent; rs != "" && !send(Chunk{Reasoning: rs}) {
				return started, nil
			}
			if c.Delta.Content != "" && !send(Chunk{Delta: c.Delta.Content}) {
				return started, nil
			}
			for _, tc := range c.Delta.ToolCalls {
				started = true
				cur := calls[tc.Index]
				if cur == nil {
					cur = &wireCall{Index: tc.Index}
					calls[tc.Index] = cur
				}
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Function.Name != "" {
					cur.Function.Name = tc.Function.Name
				}
				cur.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	if err := sc.Err(); err != nil {
		return started, err
	}
	if !ended {
		return started, errTruncated
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		c := calls[i]
		args := c.Function.Arguments
		if args == "" {
			args = "{}"
		}
		if !send(Chunk{ToolCall: &ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(args)}}) {
			return started, nil
		}
	}
	return started, nil
}
