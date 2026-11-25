// Copyright 2026, Dario Casalinuovo. All rights reserved.

package web

// exa searches through Exa's MCP endpoint (web_search_exa), keyless.
//
// TODO(route): a key file `exa` in the secrets dir should be added by a
// juno egress route header the way the LLM key is; the keyless path is the
// one that runs today and the key file is ignored.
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
