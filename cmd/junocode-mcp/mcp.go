// Copyright 2026, Dario Casalinuovo. All rights reserved.

// Command junocode-mcp is an MCP server over stdio: JSON-RPC 2.0 with just
// initialize, tools/list and tools/call, no SDK. Every tool works on one
// named instance (a state root, see instance.go) and talks to its daemon
// through internal/proto over the socket at store.Dirs.Socket().
//
// Status and list are read-only: they dial the daemon, never start or
// restart one. Spawn starts the instance's daemon, the only tool that does.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"sort"
	"sync"
)

const (
	protoVersion  = "2024-11-05"
	serverName    = "junocode-mcp"
	serverVersion = "0.1.0"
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

// JSON-RPC error codes we use.
const (
	errParse    = -32700
	errMethod   = -32601
	errInvalid  = -32602
	errInternal = -32603
)

func ecode(code int, msg string, data any) *rpcError {
	return &rpcError{Code: code, Message: msg, Data: data}
}

// tool is one entry of tools/list and of the dispatch table.
type tool struct {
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

// server is one MCP session over one stdio pair.
type server struct {
	in    *bufio.Reader
	out   io.Writer
	outMu sync.Mutex
	tools map[string]tool
	run   func() // the request-serving loop, tests replace it
}

func newServer(in io.Reader, out io.Writer) *server {
	s := &server{in: bufio.NewReader(in), out: out}
	s.tools = map[string]tool{
		"junocode_spawn":   {Desc: descSpawn, Schema: schemaSpawn, Run: toolSpawn},
		"junocode_list":    {Desc: descList, Schema: schemaEmpty, Run: toolList},
		"junocode_status":  {Desc: descStatus, Schema: schemaNameSession, Run: toolStatus},
		"junocode_send":    {Desc: descSend, Schema: schemaNameSessionText, Run: toolSend},
		"junocode_approve": {Desc: descApprove, Schema: schemaApprove, Run: toolApprove},
		"junocode_tail":    {Desc: descTail, Schema: schemaTail, Run: toolTail},
		"junocode_output":  {Desc: descOutput, Schema: schemaNameSessionID, Run: toolOutput},
		"junocode_cancel":  {Desc: descCancel, Schema: schemaNameSession, Run: toolCancel},
		"junocode_stop":    {Desc: descStop, Schema: schemaNameOnly, Run: toolStop},
	}
	s.run = s.serve
	return s
}

// Run serves until the input ends.
func (s *server) Run() { s.run() }

// serve is the JSON-RPC loop: one line, one request (stdio transport).
func (s *server) serve() {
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
func (s *server) send(r reply) {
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
func (s *server) dispatch(req jsonrpc2) reply {
	switch req.Method {
	case "initialize":
		return reply{ID: req.ID, Result: map[string]any{
			"protocolVersion": protoVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": serverName, "version": serverVersion},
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

func main() {
	newServer(os.Stdin, os.Stdout).Run()
}
