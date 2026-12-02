// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// DefaultMaxTokens is the reply cap sent when none is configured.
const DefaultMaxTokens = 8192

const anthropicVersion = "2023-06-01"

// Anthropic is a client of the Messages API. Like OpenAI it holds no key:
// the x-api-key header comes from the egress route (or is absent for a local
// endpoint).
type Anthropic struct {
	URL       string // base: with or without /v1
	Model     string
	Client    *http.Client
	MaxTokens int
	// CacheTTL is the cache_control ttl ("5m", "1h"); "" = the API default.
	CacheTTL string
	Idle     time.Duration // 0 = 120 s
	Headers  map[string]string
	// Thinking is "adaptive" to ask for adaptive thinking; "" (the
	// default) omits the field. Effort is low, medium, high, xhigh or
	// max; "" omits it. Both are anthropic-only.
	Thinking string
	Effort   string
}

// NewAnthropic returns a provider that posts to base+"/v1/messages".
func NewAnthropic(base, model string, c *http.Client) *Anthropic {
	if c == nil {
		c = http.DefaultClient
	}
	return &Anthropic{URL: strings.TrimRight(base, "/"), Model: model, Client: c}
}

type aCache struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type aBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text,omitempty"`
	ID           string          `json:"id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Input        json.RawMessage `json:"input,omitempty"`
	ToolUseID    string          `json:"tool_use_id,omitempty"`
	Content      string          `json:"content,omitempty"`
	Source       *aSource        `json:"source,omitempty"`
	CacheControl *aCache         `json:"cache_control,omitempty"`
	// raw keeps a block byte-for-byte as the provider sent it (thinking
	// blocks replayed to the API); when set it marshals as itself.
	raw json.RawMessage
}

// MarshalJSON emits raw unchanged, else the plain fields.
func (b aBlock) MarshalJSON() ([]byte, error) {
	if b.raw != nil {
		return b.raw, nil
	}
	type plain aBlock
	return json.Marshal(plain(b))
}

type aSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type aMsg struct {
	Role    string   `json:"role"`
	Content []aBlock `json:"content"`
}

type aTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema"`
	CacheControl *aCache         `json:"cache_control,omitempty"`
}

type aUsage struct {
	Input         int `json:"input_tokens"`
	Output        int `json:"output_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
}

// aThinking asks the API for adaptive thinking, summarised in the reply.
type aThinking struct {
	Type    string `json:"type"`
	Display string `json:"display,omitempty"`
}

// aOutputConfig carries the effort level of the reply.
type aOutputConfig struct {
	Effort string `json:"effort"`
}

// aThinkBlock is one thinking block as the API writes it, replayed
// unchanged in the next request.
type aThinkBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// merge overlays the non-zero fields of n (message_delta carries only output).
func (u *aUsage) merge(n *aUsage) {
	if n == nil {
		return
	}
	if n.Input > 0 {
		u.Input = n.Input
	}
	if n.Output > 0 {
		u.Output = n.Output
	}
	if n.CacheRead > 0 {
		u.CacheRead = n.CacheRead
	}
	if n.CacheCreation > 0 {
		u.CacheCreation = n.CacheCreation
	}
}

// usage maps to Usage; Prompt counts cached tokens too, as for OpenAI.
func (u *aUsage) usage() *Usage {
	p := u.Input + u.CacheRead + u.CacheCreation
	if p == 0 && u.Output == 0 {
		return nil
	}
	return &Usage{Prompt: p, Completion: u.Output, Cached: u.CacheRead, CacheCreation: u.CacheCreation}
}

func (a *Anthropic) cacheMark() *aCache { return &aCache{Type: "ephemeral", TTL: a.CacheTTL} }

func (a *Anthropic) body(req Request, stream bool) ([]byte, error) {
	ephemeral := a.cacheMark()
	model := req.Model
	if model == "" {
		model = a.Model
	}
	var sys []aBlock
	var msgs []aMsg
	add := func(role string, b aBlock) {
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content = append(msgs[n-1].Content, b)
			return
		}
		msgs = append(msgs, aMsg{Role: role, Content: []aBlock{b}})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			if m.Content != "" {
				sys = append(sys, aBlock{Type: "text", Text: m.Content})
			}
		case "tool":
			// results lead the user turn they belong to
			add("user", aBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Content})
			for _, im := range m.Images {
				add("user", aBlock{Type: "image", Source: &aSource{"base64", im.Mime, im.Data}})
			}
		case "assistant":
			for _, rb := range m.ReasoningBlocks {
				add("assistant", aBlock{raw: rb})
			}
			if m.Content != "" {
				add("assistant", aBlock{Type: "text", Text: m.Content})
			}
			for _, c := range m.ToolCalls {
				in := c.Arguments
				if len(in) == 0 {
					in = json.RawMessage("{}")
				}
				add("assistant", aBlock{Type: "tool_use", ID: c.ID, Name: c.Name, Input: in})
			}
		default:
			t := m.Content
			if t == "" {
				t = "(empty)"
			}
			add("user", aBlock{Type: "text", Text: t})
		}
	}
	if len(msgs) == 0 || msgs[0].Role != "user" {
		msgs = append([]aMsg{{Role: "user", Content: []aBlock{{Type: "text", Text: "(empty)"}}}}, msgs...)
	}
	if n := len(sys); n > 0 {
		sys[n-1].CacheControl = ephemeral
	}
	var tools []aTool
	for _, t := range req.Tools {
		sch := t.Parameters
		if len(sch) == 0 {
			sch = json.RawMessage(`{"type":"object"}`)
		}
		tools = append(tools, aTool{Name: t.Name, Description: t.Description, InputSchema: sch})
	}
	if n := len(tools); n > 0 {
		tools[n-1].CacheControl = ephemeral
	}
	last := &msgs[len(msgs)-1]
	last.Content[len(last.Content)-1].CacheControl = ephemeral
	mt := a.MaxTokens
	if mt <= 0 {
		mt = DefaultMaxTokens
	}
	var th *aThinking
	if a.Thinking == "adaptive" {
		th = &aThinking{Type: "adaptive", Display: "summarized"}
	}
	var oc *aOutputConfig
	if a.Effort != "" {
		oc = &aOutputConfig{Effort: a.Effort}
	}
	// no HTML escaping: replayed thinking blocks must stay byte-identical
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(struct {
		Model        string         `json:"model"`
		MaxTokens    int            `json:"max_tokens"`
		System       []aBlock       `json:"system,omitempty"`
		Messages     []aMsg         `json:"messages"`
		Tools        []aTool        `json:"tools,omitempty"`
		Stream       bool           `json:"stream"`
		Thinking     *aThinking     `json:"thinking,omitempty"`
		OutputConfig *aOutputConfig `json:"output_config,omitempty"`
	}{model, mt, sys, msgs, tools, stream, th, oc})
	if err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (a *Anthropic) endpoint() string {
	if strings.HasSuffix(a.URL, "/v1") {
		return a.URL + "/messages"
	}
	return a.URL + "/v1/messages"
}

func (a *Anthropic) post(ctx context.Context, req Request, stream bool) (*http.Response, error) {
	b, err := a.body(req, stream)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, "POST", a.endpoint(), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("anthropic-version", anthropicVersion)
	for k, v := range a.Headers {
		hr.Header.Set(k, v)
	}
	if stream {
		hr.Header.Set("Accept", "text/event-stream")
	}
	return doRetry(ctx, a.Client, hr, b)
}

// Complete implements Provider.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Response, error) {
	resp, err := a.post(ctx, req, false)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	var r struct {
		Content []json.RawMessage `json:"content"`
		Usage   aUsage            `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&r); err != nil {
		return Response{}, fmt.Errorf("provider: bad reply: %w", err)
	}
	out := Response{Usage: r.Usage.usage()}
	for _, raw := range r.Content {
		var c struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return Response{}, fmt.Errorf("provider: bad reply block: %w", err)
		}
		switch c.Type {
		case "text":
			out.Text += c.Text
		case "thinking":
			out.Reasoning += c.Thinking
			out.ReasoningBlocks = append(out.ReasoningBlocks, raw)
		case "redacted_thinking":
			out.ReasoningBlocks = append(out.ReasoningBlocks, raw)
		case "tool_use":
			in := c.Input
			if len(in) == 0 {
				in = json.RawMessage("{}")
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: c.ID, Name: c.Name, Arguments: in})
		}
	}
	return out, nil
}

// Stream implements Provider; see pump for the retry rules. Tool calls are
// sent whole once the stream ends.
func (a *Anthropic) Stream(ctx context.Context, req Request) (<-chan Chunk, error) {
	return pump(ctx, a.Idle, func(c context.Context) (*http.Response, error) { return a.post(c, req, true) }, a.readStream)
}

type aCall struct {
	id, name string
	args     strings.Builder
}

func (a *Anthropic) readStream(body io.Reader, send func(Chunk) bool) (started bool, rerr error) {
	calls := map[int]*aCall{}
	thinks := map[int]*aThinkBlock{}
	var use aUsage
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	ended := false
	for sc.Scan() && !ended {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message struct {
				Usage *aUsage `json:"usage"`
			} `json:"message"`
			Usage *aUsage `json:"usage"`
			Block struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
				Data string `json:"data"` // redacted_thinking
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"` // signature_delta
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &ev); err != nil {
			send(Chunk{Err: fmt.Errorf("provider: bad stream event: %w", err)})
			return started, nil
		}
		switch ev.Type {
		case "message_start":
			use.merge(ev.Message.Usage)
		case "message_delta":
			use.merge(ev.Usage)
		case "content_block_start":
			switch ev.Block.Type {
			case "tool_use":
				started = true
				calls[ev.Index] = &aCall{id: ev.Block.ID, name: ev.Block.Name}
			case "thinking", "redacted_thinking":
				thinks[ev.Index] = &aThinkBlock{Type: ev.Block.Type, Data: ev.Block.Data}
			}
		case "content_block_stop":
			if b := thinks[ev.Index]; b != nil {
				delete(thinks, ev.Index)
				raw, err := json.Marshal(b)
				if err != nil {
					return started, err
				}
				if !send(Chunk{ReasoningBlock: raw}) {
					return started, nil
				}
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					started = true
					if !send(Chunk{Delta: ev.Delta.Text}) {
						return started, nil
					}
				}
			case "thinking_delta":
				if t := thinks[ev.Index]; t != nil {
					t.Thinking += ev.Delta.Thinking
				}
				if ev.Delta.Thinking != "" {
					started = true
					if !send(Chunk{Reasoning: ev.Delta.Thinking}) {
						return started, nil
					}
				}
			case "signature_delta":
				if t := thinks[ev.Index]; t != nil {
					t.Signature += ev.Delta.Signature
				}
			case "input_json_delta":
				if c := calls[ev.Index]; c != nil {
					c.args.WriteString(ev.Delta.PartialJSON)
				}
			}
		case "message_stop":
			ended = true
		case "error":
			msg := "provider: " + ev.Error.Type + ": " + ev.Error.Message
			if ev.Error.Type == "overloaded_error" && !started {
				return started, &retryErr{msg}
			}
			send(Chunk{Err: fmt.Errorf("%s", msg)})
			return started, nil
		}
	}
	if err := sc.Err(); err != nil {
		return started, err
	}
	if !ended {
		return started, errTruncated
	}
	if u := use.usage(); u != nil && !send(Chunk{Usage: u}) {
		return started, nil
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		c := calls[i]
		args := c.args.String()
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		if !send(Chunk{ToolCall: &ToolCall{ID: c.id, Name: c.name, Arguments: json.RawMessage(args)}}) {
			return started, nil
		}
	}
	return started, nil
}
