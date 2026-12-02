// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// mcpPost builds a JSON-RPC 2.0 request for an MCP endpoint. The reply may
// be plain JSON or an SSE stream of data: lines; both carry the same object.
func mcpPost(backend, endpoint, method string, params any) Request {
	msg := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		msg["params"] = params
	}
	body, _ := json.Marshal(msg)
	return Request{
		Backend: backend,
		Method:  "POST",
		URL:     endpoint,
		Headers: map[string]string{
			"Accept":       "application/json, text/event-stream",
			"Content-Type": "application/json",
		},
		Body: body,
	}
}

// mcpReply is what an MCP endpoint answers: the result of a tools/call or a
// tools/list, or an error.
type mcpReply struct {
	Result *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// mcpMessage picks the JSON-RPC object out of a reply: a plain JSON body or
// an SSE stream of data: lines (one event per blank line, several data
// lines joined).
func mcpMessage(rep Reply) (mcpReply, error) {
	body := bytes.TrimSpace(rep.Body)
	isJSON := len(body) > 0 && body[0] == '{'
	var cands [][]byte
	if isJSON && !strings.Contains(rep.Type, "event-stream") {
		cands = append(cands, body)
	}
	cands = append(cands, sseData(body)...)
	if isJSON && strings.Contains(rep.Type, "event-stream") {
		cands = append(cands, body)
	}
	for _, c := range cands {
		var m mcpReply
		if json.Unmarshal(c, &m) != nil || (m.Result == nil && m.Error == nil) {
			continue
		}
		if m.Error != nil {
			return mcpReply{}, fmt.Errorf("mcp error %d: %s", m.Error.Code, m.Error.Message)
		}
		return m, nil
	}
	return mcpReply{}, fmt.Errorf("unparsable mcp reply")
}

// sseData returns the data payload of every event of an SSE body.
func sseData(body []byte) [][]byte {
	var out [][]byte
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, []byte(strings.Join(cur, "\n")))
			cur = nil
		}
	}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			cur = append(cur, strings.TrimPrefix(line[5:], " "))
		}
	}
	flush()
	return out
}

// mcpText joins the text items of a tools/call result.
func mcpText(m mcpReply) string {
	if m.Result == nil {
		return ""
	}
	var parts []string
	for _, c := range m.Result.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}
