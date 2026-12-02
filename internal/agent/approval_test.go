// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

// Approvals: an answer must name the action it approves, and
// approve-always = exact remembers that one action instead of a whole class.

import (
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
)

// waitOtherPending is waitPending skipping an already answered id: the
// answered one is deleted when the turn goes on, not when Answer returns.
func waitOtherPending(t *testing.T, a *agent.Agent, tx *txLog, id string) agent.Pending {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		for _, p := range a.Pending() {
			if p.ID != id {
				return p
			}
		}
	}
	t.Fatal("no new approval")
	return agent.Pending{}
}

// An answer carries the pending action's class and summary: a mismatch is
// refused and the approval stays pending; empty takes whatever is pending,
// which is what the terminal client sends.
func TestAnswerChecksClassAndSummary(t *testing.T) {
	cases := []struct {
		name    string
		class   string
		summary string
		wantErr string
	}{
		{"wrong class", "run", "", "approval ID is class write, not run"},
		{"wrong summary", "write", "write something else", "approval ID: summary does not match the pending action"},
		{"matching both", "write", "", ""}, // the summary comes from the pending
		{"empty both", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			prov := script(t,
				provider.MockResponse{ToolCalls: []provider.ToolCall{
					call("1", "write", map[string]any{"filePath": "x", "content": "y"}),
				}},
				provider.MockResponse{Text: "ok"})
			a, tx := newAgent(t, ws, prov, nil)
			a.Send("write")
			p := waitPending(t, a, tx)
			summary := tc.summary
			if tc.name == "matching both" {
				summary = p.Summary
			}
			err := a.Answer(p.ID, "approve", tc.class, summary)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Answer = %v, want %q", err, tc.wantErr)
				}
				// refused, so the approval is still pending and the
				// matching answer still gets through
				if err := a.Answer(p.ID, "approve", p.Class, p.Summary); err != nil {
					t.Fatalf("matching answer after the refusal: %v", err)
				}
			} else if err != nil {
				t.Fatalf("Answer: %v", err)
			}
			a.Wait()
			// the call went through: a refusal would leave it unanswered
			res := tx.find("tool_result")
			if len(res) == 0 {
				t.Fatal("the write never ran")
			}
		})
	}
}

// With approve-always = exact an "always" answer covers that exact action:
// an identical call runs without a new prompt, a different summary asks
// again.
func TestApproveAlwaysExact(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "write", map[string]any{"filePath": "x", "content": "same"}),
			call("2", "write", map[string]any{"filePath": "x", "content": "same"}),
			call("3", "write", map[string]any{"filePath": "other", "content": "z"}),
		}},
		provider.MockResponse{Text: "ok"})
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov,
		SB: l, Spawner: l, Tx: tx, ApproveAlways: "exact"})
	a.Send("go")
	p := waitPending(t, a, tx)
	if err := a.Answer(p.ID, "always", "", ""); err != nil {
		t.Fatal(err)
	}
	next := waitOtherPending(t, a, tx, p.ID)
	if next.Summary == p.Summary {
		if err := a.Answer(next.ID, "deny", "", ""); err != nil {
			t.Fatal(err)
		}
		a.Wait()
		t.Fatalf("the identical call prompted again: %+v", next)
	}
	if !strings.Contains(next.Summary, "other") {
		t.Errorf("next pending = %+v, want the call that is a different action", next)
	}
	if err := a.Answer(next.ID, "deny", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if n := len(tx.find("approval")); n != 2 {
		t.Fatalf("approvals = %d, want 2: the identical call must not prompt", n)
	}
	// the identical call still ran: its result is in the transcript
	var found bool
	for _, r := range tx.find("tool_result") {
		if r["id"] == "2" {
			found = true
		}
	}
	if !found {
		t.Error("the remembered call produced no result")
	}
}

// Network is never remembered, in either mode: an "always" answer to a
// networked run asks again for the same call.
func TestApproveAlwaysExactNetworkNotRemembered(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "bash", map[string]any{"command": "true", "network": true}),
			call("2", "bash", map[string]any{"command": "true", "network": true}),
		}},
		provider.MockResponse{Text: "ok"})
	tx := &txLog{}
	l := agenttest.Local{Dir: ws}
	a := agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), Prov: prov,
		SB: l, Spawner: l, Tx: tx, Approve: map[string]string{"run": "allow"}, ApproveAlways: "exact"})
	a.Send("go")
	p := waitPending(t, a, tx)
	if p.Class != "network" {
		t.Fatalf("pending %+v, want class network", p)
	}
	if err := a.Answer(p.ID, "always", "", ""); err != nil {
		t.Fatal(err)
	}
	again := waitOtherPending(t, a, tx, p.ID)
	if again.Class != "network" {
		t.Fatalf("second pending %+v, want class network", again)
	}
	if err := a.Answer(again.ID, "deny", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if n := len(tx.find("approval")); n != 2 {
		t.Fatalf("approvals = %d, want 2: network is never remembered", n)
	}
}
