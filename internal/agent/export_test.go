// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
)

func (a *Agent) CellDiff(slot string) (string, error) { return a.cellDiff(context.Background(), slot) }

func (a *Agent) CellMerge(slot string, paths ...string) (string, error) {
	return a.cellMerge(context.Background(), slot, paths)
}

// Prepare runs one tool's prepare without the model: the approval class it
// asks for, the approval summary and the action to run.
func (a *Agent) Prepare(name, id, args string) (class, summary string, run func(context.Context) (string, error), err error) {
	t := a.tools[name]
	if t == nil {
		return "", "", nil, fmt.Errorf("no tool %q", name)
	}
	return t.prepare(context.Background(), id, json.RawMessage(args))
}

// AutoAllow is the fixed-rule table behind the "auto" approval mode.
func AutoAllow(class, tool, summary string) (bool, string) { return autoAllow(class, tool, summary) }
