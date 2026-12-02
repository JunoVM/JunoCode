// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"encoding/json"
	"fmt"
)

// tavily is the Tavily Search API, keyed: its key file holds the whole
// `Authorization` value (like llm-secret), added by a juno egress route,
// never through this package.
type tavily struct{}

func (tavily) Name() string { return "tavily" }

func (tavily) Build(query string, n int) Request {
	body, _ := json.Marshal(map[string]any{"query": query, "max_results": n})
	return Request{
		Backend: "tavily",
		Method:  "POST",
		URL:     "https://api.tavily.com/search",
		Headers: map[string]string{
			"Accept":       "application/json, text/event-stream",
			"Content-Type": "application/json",
		},
		Body: body,
	}
}

func (tavily) Parse(rep Reply) (Output, error) {
	var r struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rep.Body, &r); err != nil {
		return Output{}, fmt.Errorf("bad reply: %v", err)
	}
	hits := make([]hit, 0, len(r.Results))
	for _, x := range r.Results {
		hits = append(hits, hit{Title: x.Title, URL: x.URL, Text: x.Content})
	}
	text, err := hitsText(hits)
	if err != nil {
		return Output{}, err
	}
	return Output{Text: text}, nil
}

func init() {
	register("tavily", &KeyedRoute{Base: "https://api.tavily.com", Header: "Authorization"},
		func() Backend { return &tavily{} })
}
