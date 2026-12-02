// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

// exa searches through Exa's MCP endpoint (web_search_exa), keyless.
//
// An `exa` key file in the secrets dir is ignored: only the keyless path
// runs. Sending it would take a juno egress route header, as for the LLM key.
type exa struct{}

func (exa) Name() string { return "exa" }

func (exa) Build(query string, n int) Request {
	return mcpPost("exa", "https://mcp.exa.ai/mcp", "tools/call", map[string]any{
		"name":      "web_search_exa",
		"arguments": map[string]any{"query": query, "numResults": n},
	})
}

func (exa) Parse(rep Reply) (Output, error) {
	m, err := mcpMessage(rep)
	if err != nil {
		return Output{}, err
	}
	return Output{Text: mcpText(m)}, nil
}

func init() {
	register("exa", nil, func() Backend { return &exa{} })
}
