// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
)

// brave is the Brave Search API, keyed: the token comes from the `brave`
// key file through a juno egress route, never through this package.
type brave struct{}

func (brave) Name() string { return "brave" }

func (brave) Build(query string, n int) Request {
	return Request{
		Backend: "brave",
		Method:  "GET",
		URL: "https://api.search.brave.com/res/v1/web/search?q=" + url.QueryEscape(query) +
			"&count=" + strconv.Itoa(n),
		Headers: map[string]string{
			"Accept":       "application/json, text/event-stream",
			"Content-Type": "application/json",
		},
	}
}

func (brave) Parse(rep Reply) (Output, error) {
	var r struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(rep.Body, &r); err != nil {
		return Output{}, fmt.Errorf("bad reply: %v", err)
	}
	hits := make([]hit, 0, len(r.Web.Results))
	for _, x := range r.Web.Results {
		hits = append(hits, hit{Title: x.Title, URL: x.URL, Text: x.Description})
	}
	text, err := hitsText(hits)
	if err != nil {
		return Output{}, err
	}
	return Output{Text: text}, nil
}

func init() {
	register("brave", &KeyedRoute{Base: "https://api.search.brave.com", Header: "X-Subscription-Token"},
		func() Backend { return &brave{} })
}
