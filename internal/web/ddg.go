// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// noteDDG says in the output header what this backend gives: answers, not a
// web result list.
const noteDDG = "DuckDuckGo Instant Answer: answers, not a web result list"

// ddg is the keyless DuckDuckGo Instant Answer API: an answer and related
// topics, not a web result list.
type ddg struct {
	n int // numResults of the current search, caps the topics shown
}

func (d *ddg) Name() string { return "ddg" }

func (d *ddg) Build(query string, n int) Request {
	d.n = n
	return Request{
		Backend: "ddg",
		Method:  "GET",
		URL: "https://api.duckduckgo.com/?q=" + url.QueryEscape(query) +
			"&format=json&no_html=1&skip_disambig=1",
		Headers: map[string]string{
			"Accept":       "application/json, text/event-stream",
			"Content-Type": "application/json",
		},
	}
}

func (d *ddg) Parse(rep Reply) (Output, error) {
	var r struct {
		AbstractText string `json:"AbstractText"`
		AbstractURL  string `json:"AbstractURL"`
		Answer       string `json:"Answer"`
		Related      []struct {
			Text     string `json:"Text"`
			FirstURL string `json:"FirstURL"`
			Topics   []struct {
				Text     string `json:"Text"`
				FirstURL string `json:"FirstURL"`
			} `json:"Topics"`
		} `json:"RelatedTopics"`
	}
	if err := json.Unmarshal(rep.Body, &r); err != nil {
		return Output{}, fmt.Errorf("bad reply: %v", err)
	}
	var parts, topics []string
	if r.Answer != "" {
		parts = append(parts, "Answer: "+r.Answer)
	}
	if r.AbstractText != "" {
		line := r.AbstractText
		if r.AbstractURL != "" {
			line += " (" + r.AbstractURL + ")"
		}
		parts = append(parts, line)
	}
	add := func(text, first string) {
		if text != "" && first != "" && (d.n <= 0 || len(topics) < d.n) {
			topics = append(topics, "- "+text+" ("+first+")")
		}
	}
	for _, t := range r.Related {
		add(t.Text, t.FirstURL)
		for _, s := range t.Topics {
			add(s.Text, s.FirstURL)
		}
	}
	parts = append(parts, topics...)
	if len(parts) == 0 {
		return Output{}, fmt.Errorf("no results")
	}
	return Output{Text: strings.Join(parts, "\n"), Note: noteDDG}, nil
}

func init() {
	register("ddg", nil, func() Backend { return &ddg{} })
}
