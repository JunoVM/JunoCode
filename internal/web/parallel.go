// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"fmt"
	"strings"
)

// parallel searches through Parallel's MCP endpoint (keyless): it lists its
// tools first and calls the search tool the endpoint reports.
type parallel struct {
	tool string // the reported tool name, learned from tools/list
}

func (p *parallel) Name() string { return "parallel" }

func (p *parallel) Build(query string, n int) Request {
	if p.tool == "" {
		return mcpPost("parallel", "https://search.parallel.ai/mcp", "tools/list", nil)
	}
	return mcpPost("parallel", "https://search.parallel.ai/mcp", "tools/call", map[string]any{
		"name":      p.tool,
		"arguments": map[string]any{"query": query, "numResults": n},
	})
}

func (p *parallel) Parse(rep Reply) (Output, error) {
	m, err := mcpMessage(rep)
	if err != nil {
		return Output{}, err
	}
	if p.tool == "" { // the tools/list reply: pick the search tool
		var name string
		for _, t := range m.Result.Tools {
			if strings.Contains(strings.ToLower(t.Name), "search") {
				name = t.Name
				break
			}
			if name == "" {
				name = t.Name
			}
		}
		if name == "" {
			return Output{}, fmt.Errorf("endpoint reports no tools")
		}
		p.tool = name
		return Output{More: true}, nil
	}
	return Output{Text: mcpText(m)}, nil
}

func init() {
	register("parallel", nil, func() Backend { return &parallel{} })
}
