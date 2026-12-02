// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Command junocode-mcp is an MCP server over stdio: JSON-RPC 2.0 with just
// initialize, tools/list and tools/call, no SDK. The generic protocol lives
// in internal/mcpserver; this file only names the server and its tools.
//
// Every tool works on one named instance (a state root, see instance.go) and
// talks to its daemon through internal/proto over the socket at
// store.Dirs.Socket().
//
// Status and list are read-only: they dial the daemon, never start or
// restart one. Spawn starts the instance's daemon, the only tool that does.
package main

import (
	"io"
	"os"

	"github.com/JunoVM/junocode/internal/mcpserver"
)

const (
	serverName    = "junocode-mcp"
	serverVersion = "0.1.0"
)

// tools is the dispatch table of this server.
func tools() map[string]mcpserver.Tool {
	return map[string]mcpserver.Tool{
		"junocode_spawn":   {Desc: descSpawn, Schema: schemaSpawn, Run: toolSpawn},
		"junocode_list":    {Desc: descList, Schema: schemaEmpty, Run: toolList},
		"junocode_status":  {Desc: descStatus, Schema: schemaNameSession, Run: toolStatus},
		"junocode_send":    {Desc: descSend, Schema: schemaNameSessionText, Run: toolSend},
		"junocode_approve": {Desc: descApprove, Schema: schemaApprove, Run: toolApprove},
		"junocode_tail":    {Desc: descTail, Schema: schemaTail, Run: toolTail},
		"junocode_output":  {Desc: descOutput, Schema: schemaNameSessionID, Run: toolOutput},
		"junocode_cancel":  {Desc: descCancel, Schema: schemaNameSession, Run: toolCancel},
		"junocode_stop":    {Desc: descStop, Schema: schemaStop, Run: toolStop},
	}
}

// newServer builds this server over a stdio pair.
func newServer(in io.Reader, out io.Writer) *mcpserver.Server {
	return mcpserver.New(in, out, serverName, serverVersion, tools())
}

func main() {
	newServer(os.Stdin, os.Stdout).Run()
}
