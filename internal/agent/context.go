// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/JunoVM/junocode/internal/provider"
)

const summaryPrompt = "Summarize the conversation so far for your own later use: the user's goal, what was " +
	"done, files and commands that matter, decisions, and what remains. Be concise and factual."

type ctxState struct {
	lastPrompt int // prompt tokens reported for the last request
	atMsgs     int // len(msgs) when it was sent; -1 when unknown
	before     int // estimate taken when the last elide or compact began
	total      provider.Usage
	elides     int                       // elide passes since the session started
	compacts   int                       // compactions since the session started
	stalls     int                       // streams resent after a stall or cut
	byModel    map[string]provider.Usage // root agent: all agents
}

func (a *Agent) noteUsage(model string, u provider.Usage) {
	a.mu.Lock()
	t := &a.ctxs.total
	t.Prompt += u.Prompt
	t.Completion += u.Completion
	t.Cached += u.Cached
	t.CacheCreation += u.CacheCreation
	t.Reasoning += u.Reasoning
	tot := *t
	a.mu.Unlock()
	r := a
	if a.parent != nil {
		r = a.parent
	}
	r.mu.Lock()
	r.spent += u.Prompt + u.Completion
	if r.ctxs.byModel == nil {
		r.ctxs.byModel = map[string]provider.Usage{}
	}
	m := r.ctxs.byModel[model]
	m.Prompt += u.Prompt
	m.Completion += u.Completion
	m.Cached += u.Cached
	m.CacheCreation += u.CacheCreation
	m.Reasoning += u.Reasoning
	r.ctxs.byModel[model] = m
	spent := r.spent
	r.mu.Unlock()
	a.ctxs.lastPrompt, a.ctxs.atMsgs = u.Prompt, len(a.msgs)
	a.rec("usage", map[string]any{"model": model,
		"prompt": u.Prompt, "completion": u.Completion, "cached": u.Cached,
		"cache_creation": u.CacheCreation, "reasoning": u.Reasoning,
		"total_prompt": tot.Prompt, "total_completion": tot.Completion, "total_cached": tot.Cached,
		"spent": spent,
	})
}

func msgBytes(m provider.Message) int {
	n := len(m.Content) + len(m.Reasoning) + len(m.Role) + 16
	for _, c := range m.ToolCalls {
		n += len(c.Name) + len(c.Arguments) + 16
	}
	return n
}

// estimate is the prompt size in tokens: a full recount at 3 bytes per token,
// raised to the last reported figure plus what was added since when that is
// higher and still valid (not after an elide).
func (a *Agent) estimate() int {
	b := 0
	for _, t := range a.Tools() {
		b += len(t.Name) + len(t.Description) + len(t.Parameters)
	}
	for _, m := range a.msgs {
		b += msgBytes(m)
	}
	est := b / 3
	if n := a.ctxs.atMsgs; a.ctxs.lastPrompt > 0 && n > 0 && n <= len(a.msgs) {
		nb := 0
		for _, m := range a.msgs[n:] {
			nb += msgBytes(m)
		}
		est = max(est, a.ctxs.lastPrompt+nb/3)
	}
	return est
}

func (a *Agent) limit() int { return a.cfg.ContextWindow - a.cfg.ContextReserve }

// elide replaces old tool result bodies by a stub, oldest first, stopping as
// soon as estimate() is at or under the low-water mark. Results from the
// current turn (after the last user message) are never touched. Persistent.
func (a *Agent) elide() bool {
	low := a.limit() * 6 / 10
	lastUser := -1
	for i := len(a.msgs) - 1; i >= 0; i-- {
		if a.msgs[i].Role == "user" {
			lastUser = i
			break
		}
	}
	var idx []int
	for i, m := range a.msgs {
		if m.Role == "tool" && i < lastUser {
			idx = append(idx, i)
		}
	}
	a.ctxs.before = a.estimate()
	a.ctxs.atMsgs = -1 // recount live, so the low-water stop sees elisions
	changed := false
	for _, i := range idx {
		if a.estimate() <= low {
			break
		}
		m := &a.msgs[i]
		if strings.HasPrefix(m.Content, "[output elided") {
			continue
		}
		m.Content = fmt.Sprintf("[output elided: %d bytes, re-run or read to see]", len(m.Content))
		changed = true
	}
	return changed
}

// manage keeps the request under window - reserve: elide old tool results
// down to the low-water mark, then compact when eliding cannot reach it. The
// transcript on disk is never touched.
func (a *Agent) manage(ctx context.Context) {
	if a.estimate() <= a.limit() {
		return
	}
	if a.elide() {
		a.ctxs.elides++
		after := a.estimate()
		a.rec("elide", map[string]any{"low": a.limit() * 6 / 10, "count": a.ctxs.elides,
			"before": a.ctxs.before, "after": after})
		if after <= a.limit()*6/10 {
			return
		}
	}
	if err := a.compact(ctx); err != nil && ctx.Err() == nil {
		a.rec("error", map[string]any{"error": "compact: " + err.Error()})
	}
}

// compact asks the model for a summary and restarts the history from system
// prompt, summary and the last user turn.
func (a *Agent) compact(ctx context.Context) error {
	last := -1
	for i := len(a.msgs) - 1; i > 0; i-- {
		if a.msgs[i].Role == "user" {
			last = i
			break
		}
	}
	if last < 0 || len(a.msgs) < 3 {
		return nil
	}
	hist := append(append([]provider.Message(nil), a.msgs...), provider.Message{Role: "user", Content: summaryPrompt})
	model := a.Model()
	resp, err := a.cfg.Prov.Complete(ctx, provider.Request{Model: model, Messages: hist, Tools: a.Tools(), Session: a.cfg.SessionID})
	if err != nil {
		return err
	}
	if resp.Usage != nil {
		a.noteUsage(model, *resp.Usage)
	}
	if strings.TrimSpace(resp.Text) == "" {
		return fmt.Errorf("empty summary")
	}
	before := len(a.msgs)
	lastUser := a.msgs[last]
	a.msgs = []provider.Message{a.msgs[0],
		{Role: "user", Content: "Summary of the conversation so far:\n" + resp.Text + a.todoNote()}}
	a.msgs = append(a.msgs, lastUser)
	// mid-turn: keep the newest whole steps of the running turn (an
	// assistant message and its tool results) that fit under the low-water
	// mark, so the model does not redo the calls it just made
	if tail := hist[last+1 : len(hist)-1]; len(tail) > 0 {
		room := a.limit()*6/10 - a.estimate()
		keep := len(tail)
		used := 0
		for i := len(tail) - 1; i >= 0; i-- {
			used += msgBytes(tail[i]) / 3
			if used > room {
				break
			}
			if tail[i].Role == "assistant" {
				keep = i
			}
		}
		if keep < len(tail) {
			a.msgs = append(a.msgs, tail[keep:]...)
		}
	}
	a.ctxs.lastPrompt, a.ctxs.atMsgs = 0, -1
	a.ctxs.compacts++
	a.rec("compact", map[string]any{"before": before, "after": len(a.msgs), "count": a.ctxs.compacts,
		"est_before": a.ctxs.before, "est_after": a.estimate(), "summary": resp.Text})
	return nil
}

// todoNote carries the todo list across a compaction.
func (a *Agent) todoNote() string {
	a.mu.Lock()
	n := len(a.todos)
	a.mu.Unlock()
	if n == 0 {
		return ""
	}
	return "\n\nCurrent todo list:\n" + a.todoText()
}
