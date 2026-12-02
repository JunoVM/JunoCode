// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/JunoVM/junocode/internal/hyper"
)

func (a *Agent) hyperOpts() hyper.Options {
	return hyper.Options{Root: a.cfg.Workspace, Sessions: a.cfg.SessionsDir, State: a.cfg.HyperDir}
}

// recallTools are the read-only recall index and its notes.
func (a *Agent) recallTools() []*tool {
	obj := func(props, req string) string {
		return `{"type":"object","additionalProperties":false,"properties":{` + props + `},"required":[` + req + `]}`
	}
	return []*tool{
		{
			name: "recall",
			desc: "Search an index of the repo's files and of earlier session turns (BM25 boosted by how connected a " +
				"document is) and return the best hits: file:PATH with its best-matching lines, turn:SESSION/SEQ with " +
				"the user line and the start of the final answer. Use it first to find what the repo or an earlier " +
				"session already established, instead of rereading files. k defaults to 8, at most 20.",
			schema: obj(`"query":{"type":"string"},"k":{"type":"integer"}`, `"query"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct {
					Query string
					K     int
				}
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				if r.Query == "" {
					return "", "", nil, fmt.Errorf("empty query")
				}
				if r.K < 0 || r.K > hyper.MaxK {
					return "", "", nil, fmt.Errorf("k must be 1..%d", hyper.MaxK)
				}
				return "", "", func(ctx context.Context) (string, error) {
					hits, err := hyper.Search(a.hyperOpts(), r.Query, r.K)
					if err != nil {
						return "", err
					}
					return hyper.Render(hits), nil
				}, nil
			},
		},
		{
			name: "note",
			desc: "Store a one-line meaning (at most 300 characters) against a recall hit id, such as file:PATH or " +
				"turn:SESSION/SEQ. It is shown with the hit in later recalls and searched with a boost. A note on a " +
				"file is dropped when the file changes.",
			schema: obj(`"id":{"type":"string"},"meaning":{"type":"string"}`, `"id","meaning"`),
			prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
				var r struct{ ID, Meaning string }
				if err := parse(raw, &r); err != nil {
					return "", "", nil, err
				}
				return "", "", func(ctx context.Context) (string, error) {
					if err := hyper.SetNote(a.hyperOpts(), r.ID, r.Meaning); err != nil {
						return "", err
					}
					return "noted " + r.ID, nil
				}, nil
			},
		},
	}
}
