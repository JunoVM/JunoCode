// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package mcpserver is the generic MCP server over stdio: JSON-RPC 2.0 with
// just initialize, tools/list and tools/call, no SDK. It knows nothing about
// junocode: the caller passes the tool table, the server name and version.
package mcpserver

import (
	"bufio"
	"encoding/json"
	"io"
	"sort"
	"sync"
)

// ProtoVersion is the MCP protocol version we announce on initialize.
const ProtoVersion = "2024-11-05"

// JSON-RPC error codes we use.
const (
	errParse    = -32700
	errMethod   = -32601
	errInvalid  = -32602
	errInternal = -32603
)

// jsonrpc2 is one request or notification from the client.
type jsonrpc2 struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// reply is one answer, or an error. Result and Error are exclusive.
type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is a JSON-RPC 2.0 error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func ecode(code int, msg string, data any) *rpcError {
	return &rpcError{Code: code, Message: msg, Data: data}
}

// Tool is one entry of tools/list and of the dispatch table.
type Tool struct {
	Desc string `json:"description"`
	// Schema is the JSON schema of the arguments.
	Schema map[string]any `json:"inputSchema"`
	// Run gets the call's arguments and returns the result content.
	Run func(args json.RawMessage) (any, error)
}

// textContent wraps what a tool returns (MCP content arrays).
type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// toolResult is a successful tools/call result; isError flags a tool-level
// failure (a refusal, a missing instance) that the caller must see.
type toolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func textResult(v any, err error) (*toolResult, *rpcError) {
	switch {
	case err != nil:
		return &toolResult{Content: []textContent{{Type: "text", Text: err.Error()}}, IsError: true}, nil
	case v == nil:
		return &toolResult{Content: []textContent{{Type: "text", Text: "ok"}}}, nil
	default:
		b, merr := json.MarshalIndent(v, "", "  ")
		if merr != nil {
			return nil, ecode(errInternal, merr.Error(), nil)
		}
		return &toolResult{Content: []textContent{{Type: "text", Text: string(b)}}}, nil
	}
}

// Server is one MCP session over one stdio pair.
type Server struct {
	in      *bufio.Reader
	out     io.Writer
	outMu   sync.Mutex
	name    string
	version string
	tools   map[string]Tool
	run     func() // the request-serving loop, tests replace it
}

// New builds a server over in and out that announces name/version and
// serves the given tools.
func New(in io.Reader, out io.Writer, name, version string, tools map[string]Tool) *Server {
	if tools == nil {
		tools = map[string]Tool{}
	}
	s := &Server{in: bufio.NewReader(in), out: out, name: name, version: version, tools: tools}
	s.run = s.serve
	return s
}

// Run serves until the input ends.
func (s *Server) Run() { s.run() }

// serve is the JSON-RPC loop: one line, one request (stdio transport).
func (s *Server) serve() {
	for {
		line, err := s.in.ReadString('\n')
		if err != nil {
			return
		}
		if line == "\n" {
			continue
		}
		var req jsonrpc2
		if json.Unmarshal([]byte(line), &req) != nil {
			s.send(reply{JSONRPC: "2.0", ID: json.RawMessage("null"),
				Error: ecode(errParse, "parse error", nil)})
			continue
		}
		if req.Method == "notifications/initialized" || req.ID == nil {
			continue // a notification: nothing to answer
		}
		s.send(s.dispatch(req))
	}
}

// send writes one answer line.
func (s *Server) send(r reply) {
	r.JSONRPC = "2.0"
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	s.out.Write(append(b, '\n'))
}

// dispatch answers one request.
func (s *Server) dispatch(req jsonrpc2) reply {
	switch req.Method {
	case "initialize":
		return reply{ID: req.ID, Result: map[string]any{
			"protocolVersion": ProtoVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.name, "version": s.version},
		}}
	case "tools/list":
		names := make([]string, 0, len(s.tools))
		for n := range s.tools {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]map[string]any, 0, len(names))
		for _, n := range names {
			t := s.tools[n]
			out = append(out, map[string]any{"name": n, "description": t.Desc, "inputSchema": t.Schema})
		}
		return reply{ID: req.ID, Result: map[string]any{"tools": out}}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			return reply{ID: req.ID, Error: ecode(errInvalid, "bad params", nil)}
		}
		t, ok := s.tools[p.Name]
		if !ok {
			return reply{ID: req.ID, Error: ecode(errInvalid, "unknown tool "+p.Name, nil)}
		}
		res, rerr := textResult(t.Run(p.Arguments))
		if rerr != nil {
			return reply{ID: req.ID, Error: rerr}
		}
		return reply{ID: req.ID, Result: res}
	}
	return reply{ID: req.ID, Error: ecode(errMethod, "unknown method "+req.Method, nil)}
}
