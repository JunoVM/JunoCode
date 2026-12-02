// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Command juno-mcp is an MCP server over stdio that runs the juno CLI: eight
// tools, one per subcommand, no daemon and no state of its own. The generic
// protocol (JSON-RPC 2.0, initialize, tools/list, tools/call) is
// internal/mcpserver; this file only names the server and its tools.
//
// juno is found as $JUNO_BIN, else as "juno" next to this binary, else on
// PATH. A non-zero exit of juno is a tool error carrying juno's stderr, except
// for juno_exec, which reports the exit status of the command it ran.
package main

import (
	"io"
	"os"

	"github.com/JunoVM/junocode/internal/mcpserver"
)

const (
	serverName    = "juno"
	serverVersion = "0.1.0"
)

// tools is the dispatch table of this server.
func tools() map[string]mcpserver.Tool {
	return map[string]mcpserver.Tool{
		"juno_run":      {Desc: descRun, Schema: schemaRun, Run: toolRun},
		"juno_exec":     {Desc: descExec, Schema: schemaExec, Run: toolExec},
		"juno_list":     {Desc: descList, Schema: schemaEmpty, Run: toolList},
		"juno_status":   {Desc: descStatus, Schema: schemaName, Run: toolStatus},
		"juno_logs":     {Desc: descLogs, Schema: schemaLogs, Run: toolLogs},
		"juno_stop":     {Desc: descStop, Schema: schemaStop, Run: toolStop},
		"juno_rm":       {Desc: descRm, Schema: schemaRm, Run: toolRm},
		"juno_snapshot": {Desc: descSnapshot, Schema: schemaSnapshot, Run: toolSnapshot},
	}
}

// newServer builds this server over a stdio pair.
func newServer(in io.Reader, out io.Writer) *mcpserver.Server {
	return mcpserver.New(in, out, serverName, serverVersion, tools())
}

func main() {
	newServer(os.Stdin, os.Stdout).Run()
}
