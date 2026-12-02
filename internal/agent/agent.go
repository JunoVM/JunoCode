// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package agent is the coding-agent loop: it feeds a conversation and the
// tool schemas to a provider, runs the tool calls it gets back inside a
// sandbox, and asks the user before anything that needs approval.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/web"
)

// Sandbox runs commands in the agent's cell.
type Sandbox interface {
	// Exec runs argv in the workspace; stdout and stderr both go to out.
	// The result is the exit status (128+n for a signal).
	Exec(ctx context.Context, argv []string, out *os.File) (int, error)
	// ExecNet is Exec in a one-off cell that has network access, under the
	// same policy; a policy that forbids it makes it fail.
	ExecNet(ctx context.Context, argv []string, out *os.File) (int, error)
}

// Spawner runs a command in a child cell: its own cell under the same policy,
// the workspace read-only, no network. This is the seam for delegated cells.
type Spawner interface {
	Spawn(ctx context.Context, argv []string, out *os.File) (int, error)
}

// Log receives the transcript.
type Log interface {
	Add(kind string, fields map[string]any)
}

// Config describes one agent.
type Config struct {
	// CoreTools drops the cell slot, snapshot and subagent tools.
	CoreTools bool
	// System replaces the base system prompt (tests).
	System        string
	Workspace     string
	CheckpointDir string
	// SessionsDir and HyperDir feed the recall index (transcripts and
	// index files); empty HyperDir means the default state dir.
	SessionsDir string
	HyperDir    string
	Prov        provider.Provider
	Model       string
	SB          Sandbox
	Spawner     Spawner
	Tx          Log
	// Emit publishes an event (name without prefix, e.g. "tool_call").
	Emit    func(event string, data map[string]any)
	Approve map[string]string
	// ApproveAlways is what an "always" answer grants: "class" (default,
	// the whole approval class) or "exact" (only class+summary).
	ApproveAlways string
	MaxSteps      int
	// TokenBudget caps prompt+completion tokens for the session, children
	// included; 0 is unlimited.
	TokenBudget int
	// Pool provides the cell slots; nil means none (spawn_cell then uses Spawner).
	Pool Pool
	// BuildDir (relative to Workspace) is a slot's own layer: its changes
	// never reach cell_diff or cell_merge. PoolBase is run by pool_prepare.
	BuildDir string
	PoolBase string
	// SessionID is sent to the provider as the conversation id.
	SessionID string
	// ContextWindow and ContextReserve (tokens) bound the history; zero
	// values mean 128000 and 16000.
	ContextWindow  int
	ContextReserve int
	// Web configures the web tools: Off removes them, Allow lists domains
	// fetched without asking, Search is web_search (nil: no tool).
	Web WebConfig
}

// WebConfig is the web_fetch setup.
type WebConfig struct {
	Off   bool
	Crawl bool // web_crawl is offered
	Allow []string
	Fetch *web.Fetcher
	// Search is the web_search setup: the ordered backends; nil or an empty
	// Order (web-search = off) removes the tool.
	Search *web.Searcher
}

// Pending is an approval waiting for an answer.
type Pending struct {
	ID      string `json:"id"`
	Class   string `json:"class"`
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
}

type pending struct {
	Pending
	ch chan string
}

// Agent is one conversation.
type Agent struct {
	cfg   Config
	tools map[string]*tool
	order []string

	mu      sync.Mutex
	busy    bool
	cancel  context.CancelFunc
	approve map[string]string
	// alwaysExact holds class+"\x00"+summary of the actions an "always"
	// answer granted when ApproveAlways is "exact": only that exact action
	// is remembered, never the class.
	alwaysExact map[string]bool
	pend        map[string]*pending
	seq         int64
	nAppr       int
	nCall       int
	slots       []slotState
	nCP         int
	done        chan struct{}

	// background bash jobs: their context is the agent's, not a turn's, so
	// they outlive the call and the turn that started them; Close stops them.
	jobs     map[int]*bgJob
	nJob     int
	bgCtx    context.Context
	bgCancel context.CancelFunc

	msgs []provider.Message
	ctxs ctxState

	skills   []Skill
	projName string

	// spent counts prompt+completion tokens of the session (root only).
	spent int
	// a subagent: its parent, slot name (also its id), slot creation state,
	// own token budget and last assistant text
	parent   *Agent
	sub      string
	dead     error // a subagent: its slot's cell died
	create   bool
	budget   int
	lastText string
	todos    []todoItem
	loopKey  [32]byte
	loopN    int
	// diffs is the change preview of the call being prepared: the approval
	// and tool_result records carry it, then it is dropped.
	diffs map[string]string
	// images are what view_image loaded for a call, attached to its result
	images map[string][]provider.Image
	// outMu guards lastID/lastName/lastOut: the full output of the last
	// tool (top-level agent only), which Ctrl-O fetches.
	outMu    sync.Mutex
	lastID   string
	lastName string
	lastOut  string
}

// extraTools are dropped with Config.CoreTools: a smaller tool list
// keeps the model on the shell and file tools.
var extraTools = map[string]bool{"spawn_cell": true, "cell_exec": true, "pool_prepare": true, "cell_list": true,
	"cell_stop": true, "cell_reset": true, "cell_diff": true, "cell_merge": true, "snapshot": true, "restore": true,
	"spawn_agent": true}

// New builds an agent.
func New(cfg Config) *Agent {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 100
	}
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = 128000
	}
	if cfg.ContextReserve <= 0 {
		cfg.ContextReserve = 16000
	}
	a := &Agent{cfg: cfg, approve: map[string]string{}, pend: map[string]*pending{}, diffs: map[string]string{}, images: map[string][]provider.Image{},
		alwaysExact: map[string]bool{},
		jobs:        map[int]*bgJob{}}
	a.bgCtx, a.bgCancel = context.WithCancel(context.Background())
	if cfg.Pool != nil {
		a.slots = make([]slotState, cfg.Pool.Size())
	}
	for k, v := range cfg.Approve {
		a.approve[k] = v
	}
	var proj string
	a.projName, proj = loadProjectInstructions(cfg.Workspace)
	a.skills = loadSkills(cfg.Workspace)
	a.tools = map[string]*tool{}
	for _, t := range append(append(a.toolset(), a.navTools()...), a.recallTools()...) {
		if t == nil || (cfg.CoreTools && extraTools[t.name]) {
			continue
		}
		a.tools[t.name] = t
		a.order = append(a.order, t.name)
	}
	base := systemPrompt
	if cfg.System != "" {
		base = cfg.System
	}
	if a.tools["spawn_agent"] != nil {
		base += "\n\n" + spawnPrompt
	}
	a.msgs = []provider.Message{{Role: "system", Content: buildPrompt(base, a.projName, proj, a.skills) + "\n\n" + loadNotes(cfg.Workspace)}}
	return a
}

// Tools returns the schemas sent to the provider.
func (a *Agent) Tools() []provider.Tool {
	var out []provider.Tool
	for _, n := range a.order {
		t := a.tools[n]
		out = append(out, provider.Tool{Name: t.name, Description: t.desc, Parameters: json.RawMessage(t.schema)})
	}
	return out
}

// rec writes a transcript record and publishes it as an event.
func (a *Agent) rec(kind string, f map[string]any) {
	if a.parent != nil {
		// a subagent's records join the parent's transcript tagged with sub
		out := make(map[string]any, len(f)+1)
		for k, v := range f {
			out[k] = v
		}
		out["sub"] = a.sub
		switch kind {
		case "user":
			kind = "sub_start"
		case "turn_end":
			kind = "sub_end"
		}
		a.parent.rec(kind, out)
		return
	}
	a.mu.Lock()
	a.seq++
	seq := a.seq
	a.mu.Unlock()
	out := make(map[string]any, len(f)+1)
	for k, v := range f {
		out[k] = v
	}
	out["seq"] = seq
	if a.cfg.Tx != nil {
		a.cfg.Tx.Add(kind, out)
	}
	a.event(kind, out)
}

func (a *Agent) event(name string, d map[string]any) {
	if a.parent != nil {
		return // a child's streaming text and thinking stay out of the parent's view
	}
	if a.cfg.Emit != nil {
		a.cfg.Emit(name, d)
	}
}

// Busy reports whether a turn is running.
func (a *Agent) Busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy
}

// Model is the model spec requests currently use.
func (a *Agent) Model() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Model
}

// SetModel switches the model for the next request; the history is kept.
func (a *Agent) SetModel(m string) {
	a.mu.Lock()
	a.cfg.Model = m
	a.mu.Unlock()
	a.rec("model", map[string]any{"model": m})
}

// SetWindow sets the context window for the next requests; 0 keeps it.
func (a *Agent) SetWindow(w int) {
	if w <= 0 {
		return
	}
	a.mu.Lock()
	a.cfg.ContextWindow = w
	a.mu.Unlock()
}

// Usage is the token total per model, subagents included.
func (a *Agent) Usage() map[string]provider.Usage {
	r := a
	if a.parent != nil {
		r = a.parent
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]provider.Usage, len(r.ctxs.byModel))
	for k, v := range r.ctxs.byModel {
		out[k] = v
	}
	return out
}

// Limits reports the model, context window and live slots/slot quota.
func (a *Agent) Limits() (model string, window, cells, maxCells int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Model, a.cfg.ContextWindow, a.liveLocked(), len(a.slots)
}

// ContextEvents reports how often old tool results were elided, the
// history compacted and a stream resent after a stall, subagents included.
func (a *Agent) ContextEvents() (elides, compacts, stalls int) {
	r := a
	if a.parent != nil {
		r = a.parent
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctxs.elides, r.ctxs.compacts, r.ctxs.stalls
}

// Pending lists the approvals waiting for an answer.
func (a *Agent) Pending() []Pending {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Pending
	for _, p := range a.pend {
		out = append(out, p.Pending)
	}
	return out
}

// ErrBusy is returned by Send while a turn runs.
var ErrBusy = errors.New("agent: a turn is running")

// Send starts a turn with the user's message. Wait for the turn_end event
// (or Wait) to learn the outcome.
func (a *Agent) Send(text string) error {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return ErrBusy
	}
	a.busy = true
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.done = make(chan struct{})
	a.mu.Unlock()
	go func() {
		a.turn(ctx, text)
		cancel()
		a.mu.Lock()
		a.busy = false
		close(a.done)
		a.mu.Unlock()
	}()
	return nil
}

// Compact summarizes the conversation in the background; turn_end follows.
func (a *Agent) Compact() error {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return ErrBusy
	}
	a.busy = true
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.done = make(chan struct{})
	a.mu.Unlock()
	go func() {
		err := a.compact(ctx)
		reason := "compact"
		if err != nil {
			reason = "error"
			a.rec("error", map[string]any{"error": err.Error()})
		}
		a.rec("turn_end", map[string]any{"reason": reason, "steps": 0, "text": ""})
		cancel()
		a.mu.Lock()
		a.busy = false
		close(a.done)
		a.mu.Unlock()
	}()
	return nil
}

// Wait blocks until the running turn, if any, has ended.
func (a *Agent) Wait() {
	a.mu.Lock()
	d := a.done
	busy := a.busy
	a.mu.Unlock()
	if busy && d != nil {
		<-d
	}
}

// Cancel stops the running turn; pending approvals are denied.
func (a *Agent) Cancel() {
	a.mu.Lock()
	c := a.cancel
	a.mu.Unlock()
	if c != nil {
		c()
	}
}

// Answer resolves a pending approval: "approve", "deny" or "always". Class
// and summary name the action being approved: empty accepts whatever is
// pending (the terminal client), a different value is refused, so a host
// driven through the MCP tools can only answer for the action it saw.
func (a *Agent) Answer(id, decision, class, summary string) error {
	if decision != "approve" && decision != "deny" && decision != "always" {
		return fmt.Errorf("agent: decision must be approve, deny or always")
	}
	a.mu.Lock()
	p := a.pend[id]
	a.mu.Unlock()
	if p == nil {
		return fmt.Errorf("agent: no pending approval %q", id)
	}
	if class != "" && class != p.Class {
		return fmt.Errorf("approval ID is class %s, not %s", p.Class, class)
	}
	if summary != "" && summary != p.Summary {
		return fmt.Errorf("approval ID: summary does not match the pending action")
	}
	select {
	case p.ch <- decision:
		return nil
	default:
		return fmt.Errorf("agent: approval %q already answered", id)
	}
}

// capBytes keeps at most max bytes of s, at a rune boundary.
func capBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	// step back to a rune start: at most utf8.UTFMax-1 bytes, so invalid
	// bytes earlier in s cost nothing
	for i := 0; i < utf8.UTFMax-1 && max > 0 && !utf8.RuneStart(s[max]); i++ {
		max--
	}
	return s[:max]
}

// headLines is the first n lines of s, each cut to 200 runes: what the
// front-end shows under a tool line.
func headLines(s string, n int) []string {
	if s == "" {
		return []string{}
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	out := make([]string, len(lines))
	for i, ln := range lines {
		if r := []rune(ln); len(r) > 200 {
			ln = string(r[:200])
		}
		out[i] = ln
	}
	return out
}

// lineCount is how many lines a tool result has (0 for nothing).
func lineCount(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// LastOutput is the full output of the last tool the model ran in this
// (top-level) agent: its id, its name and up to 256 KiB of output.
func (a *Agent) LastOutput() (string, string, string) {
	a.outMu.Lock()
	defer a.outMu.Unlock()
	return a.lastID, a.lastName, a.lastOut
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "..."
	}
	return s
}

func (a *Agent) turn(ctx context.Context, text string) (string, string, int) {
	a.msgs = append(a.msgs, provider.Message{Role: "user", Content: text})
	a.rec("user", map[string]any{"text": text})
	reason, final, steps := "max_steps", "", 0
	a.loopN = 0
	empties := 0
loop:
	for steps < a.cfg.MaxSteps {
		if ctx.Err() != nil {
			reason = "cancelled"
			break
		}
		if a.overBudget() {
			reason = "budget"
			break
		}
		steps++
		a.manage(ctx)
		resp, err := a.complete(ctx)
		if err != nil {
			if ctx.Err() != nil {
				reason = "cancelled"
			} else {
				reason, final = "error", err.Error()
				a.rec("error", map[string]any{"error": final})
			}
			break
		}
		for i := range resp.ToolCalls {
			if resp.ToolCalls[i].ID == "" {
				a.nCall++
				resp.ToolCalls[i].ID = fmt.Sprintf("call_%d", a.nCall)
			}
			if len(resp.ToolCalls[i].Arguments) == 0 {
				resp.ToolCalls[i].Arguments = json.RawMessage("{}")
			}
		}
		a.msgs = append(a.msgs, provider.Message{Role: "assistant", Content: resp.Text, ToolCalls: resp.ToolCalls,
			Reasoning: resp.Reasoning, ReasoningBlocks: resp.ReasoningBlocks})
		names := make([]string, len(resp.ToolCalls))
		for i, c := range resp.ToolCalls {
			names[i] = c.Name
		}
		if resp.Text != "" {
			a.lastText = resp.Text
		}
		a.rec("assistant", map[string]any{"text": resp.Text, "tools": names})
		if len(resp.ToolCalls) == 0 {
			// an empty reply (a think cut at max_tokens) is not an answer:
			// nudge the model twice, then give up
			if strings.TrimSpace(resp.Text) == "" && empties < maxEmpty {
				empties++
				a.msgs = append(a.msgs, provider.Message{Role: "user", Content: emptyNudge})
				a.rec("nudge", map[string]any{"why": "empty reply", "count": empties})
				continue
			}
			reason, final = "final", resp.Text
			if strings.TrimSpace(resp.Text) == "" {
				reason = "empty"
			}
			break
		}
		for _, c := range resp.ToolCalls {
			content := a.call(ctx, c)
			if k := loopKey(c.Name, c.Arguments, content); k == a.loopKey {
				a.loopN++
			} else {
				a.loopKey, a.loopN = k, 1
			}
			if a.loopN >= loopWarn {
				content += fmt.Sprintf("\n[this exact call returned this exact result %d times in a row: "+
					"repeating it will not change anything; change approach or finish and report]", a.loopN)
			}
			a.msgs = append(a.msgs, provider.Message{Role: "tool", ToolCallID: c.ID, Content: content, Images: a.images[c.ID]})
			delete(a.images, c.ID)
			if a.loopN >= loopStop {
				reason, final = "loop", fmt.Sprintf("stopped: %s repeated %d times with the same result", c.Name, a.loopN)
				a.rec("error", map[string]any{"error": final})
				break loop
			}
			if ctx.Err() != nil {
				reason = "cancelled"
				break loop
			}
			a.mu.Lock()
			d := a.dead
			a.mu.Unlock()
			if d != nil {
				reason, final = "slot_dead", d.Error()
				break loop
			}
		}
	}
	a.rec("turn_end", map[string]any{"reason": reason, "steps": steps, "text": final})
	return reason, final, steps
}

// complete asks the provider for one assistant message, publishing the text
// as it arrives (deltas are events only, the whole text is recorded later).
func (a *Agent) complete(ctx context.Context) (provider.Response, error) {
	var r provider.Response
	model := a.Model()
	ch, err := a.cfg.Prov.Stream(ctx, provider.Request{Model: model, Messages: a.msgs, Tools: a.Tools(), Session: a.cfg.SessionID})
	if err != nil {
		return r, err
	}
	var pend strings.Builder
	last := time.Now()
	flush := func() {
		if pend.Len() > 0 {
			a.event("delta", map[string]any{"text": pend.String()})
			pend.Reset()
		}
		last = time.Now()
	}
	var ferr error
	var rb strings.Builder
	t0 := time.Now()
	for c := range ch {
		if c.Err != nil {
			ferr = c.Err
			continue
		}
		if c.Restart {
			flush()
			r.Text, r.ToolCalls = "", nil
			r.ReasoningBlocks = nil
			rb.Reset()
			a.mu.Lock()
			a.ctxs.stalls++
			n := a.ctxs.stalls
			a.mu.Unlock()
			a.event("restart", map[string]any{"note": c.Note, "stalls": n})
			continue
		}
		if c.Reasoning != "" {
			if rb.Len() == 0 {
				a.event("thinking", map[string]any{})
			}
			rb.WriteString(c.Reasoning)
		}
		if c.ReasoningBlock != nil {
			r.ReasoningBlocks = append(r.ReasoningBlocks, c.ReasoningBlock)
		}
		if c.Delta != "" {
			r.Text += c.Delta
			pend.WriteString(c.Delta)
			if time.Since(last) > 30*time.Millisecond || pend.Len() > 512 {
				flush()
			}
		}
		if c.ToolCall != nil {
			r.ToolCalls = append(r.ToolCalls, *c.ToolCall)
		}
		if c.Usage != nil {
			r.Usage = c.Usage
		}
	}
	flush()
	if rb.Len() > 0 {
		r.Reasoning = rb.String()
		a.rec("reasoning", map[string]any{"text": r.Reasoning, "ms": time.Since(t0).Milliseconds()})
	}
	if ferr != nil {
		return r, ferr
	}
	if r.Usage != nil {
		a.noteUsage(model, *r.Usage)
	}
	return r, ctx.Err()
}

// approval decides whether a call of the given class may run. It records the
// request and every decision.
func (a *Agent) approval(ctx context.Context, class, tool, callID, summary string) (bool, string) {
	if a.parent != nil {
		// a child asks through the parent: same grants, same prompt
		return a.parent.approvalSub(ctx, a.sub, class, tool, callID, summary)
	}
	return a.approvalSub(ctx, "", class, tool, callID, summary)
}

func (a *Agent) approvalSub(ctx context.Context, sub, class, tool, callID, summary string) (bool, string) {
	tag := func(m map[string]any) map[string]any {
		if sub != "" {
			m["sub"] = sub
		}
		return m
	}
	// what the user is shown; the rules of mode "auto" see the raw summary
	shown := summary
	if sub != "" {
		shown = "subagent " + sub + ": " + summary
	}
	a.mu.Lock()
	mode := a.approve[class]
	a.mu.Unlock()
	if class == "network" && mode == "deny" {
		a.rec("decision", tag(map[string]any{"call": callID, "class": class, "decision": "deny", "by": "policy:deny"}))
		return false, "network denied by policy (approve.network = deny)"
	}
	if class != "network" && (mode == "allow" || mode == "allow-workspace") {
		a.rec("decision", tag(map[string]any{"call": callID, "class": class, "decision": "approve", "by": "policy:" + mode}))
		return true, ""
	}
	// auto: fixed rules on the action, never a model; what they do not
	// cover falls through to the prompt below
	if mode == "auto" {
		if ok, rule := autoAllow(class, tool, summary); ok {
			a.rec("decision", tag(map[string]any{"call": callID, "class": class, "decision": "approve", "by": "auto:" + rule}))
			return true, ""
		}
	}
	// approve-always = exact: an "always" answer remembered this exact
	// action (class and summary), so the same call needs no new prompt.
	// Network is never remembered.
	if class != "network" && a.cfg.ApproveAlways == "exact" {
		a.mu.Lock()
		hit := a.alwaysExact[class+"\x00"+summary]
		a.mu.Unlock()
		if hit {
			a.rec("decision", tag(map[string]any{"call": callID, "class": class, "decision": "approve", "by": "always:exact"}))
			return true, ""
		}
	}
	a.mu.Lock()
	a.nAppr++
	id := fmt.Sprintf("ap%d", a.nAppr)
	p := &pending{Pending: Pending{ID: id, Class: class, Tool: tool, Summary: shown}, ch: make(chan string, 1)}
	a.pend[id] = p
	a.mu.Unlock()
	rec := map[string]any{"id": id, "call": callID, "class": class, "tool": tool, "summary": shown}
	if d := a.diffs[callID]; d != "" {
		rec["diff"] = d
	}
	a.rec("approval", tag(rec))
	var d string
	select {
	case d = <-p.ch:
	case <-ctx.Done():
		d = "deny"
	}
	a.mu.Lock()
	delete(a.pend, id)
	if d == "always" && class != "network" {
		if a.cfg.ApproveAlways == "exact" {
			a.alwaysExact[class+"\x00"+summary] = true
		} else {
			a.approve[class] = map[bool]string{true: "allow-workspace", false: "allow"}[class == "write"]
		}
	}
	a.mu.Unlock()
	by := "user"
	if ctx.Err() != nil {
		by = "cancel"
	}
	a.rec("decision", tag(map[string]any{"id": id, "call": callID, "class": class, "decision": d, "by": by}))
	if d == "deny" {
		return false, "denied by the user"
	}
	return true, ""
}

// call runs one tool call and returns the text for the model.
func (a *Agent) call(ctx context.Context, c provider.ToolCall) string {
	t := a.tools[c.Name]
	args := string(c.Arguments)
	a.rec("tool_call", map[string]any{"id": c.ID, "name": c.Name, "args": recArgs(args)})
	start := time.Now()
	finish := func(ok bool, out string) string {
		ms := time.Since(start).Milliseconds()
		// head/lines fold in the front-end; the full output never enters
		// the record, it stays in memory for Ctrl-O (agent.tool_output).
		m := map[string]any{"id": c.ID, "name": c.Name, "ok": ok, "summary": oneLine(out, 160), "bytes": len(out), "ms": ms,
			"head": headLines(out, 3), "lines": lineCount(out)}
		if d := a.diffs[c.ID]; d != "" {
			m["diff"] = d
		}
		delete(a.diffs, c.ID)
		if a.parent == nil {
			a.outMu.Lock()
			a.lastID, a.lastName, a.lastOut = c.ID, c.Name, capBytes(out, 256<<10)
			a.outMu.Unlock()
		}
		a.rec("tool_result", m)
		if !ok {
			return "error: " + out
		}
		return out
	}
	if t == nil {
		return finish(false, "unknown tool "+c.Name)
	}
	class, summary, run, err := t.prepare(ctx, c.ID, c.Arguments)
	if err != nil {
		return finish(false, "bad arguments: "+err.Error())
	}
	if class != "" {
		ok, why := a.approval(ctx, class, c.Name, c.ID, summary)
		if !ok {
			return finish(false, why)
		}
	}
	out, err := run(ctx)
	if err != nil {
		if out != "" {
			out += "\n"
		}
		return finish(false, out+err.Error())
	}
	return finish(true, out)
}

// recArgs is the args value of a tool_call record: the compact JSON, or when
// over 64 KiB the same object with strings over 16 KiB elided.
func recArgs(s string) json.RawMessage {
	c := compact(s)
	if len(c) <= 64<<10 {
		return json.RawMessage(c)
	}
	var v any
	if json.Unmarshal([]byte(c), &v) != nil {
		return json.RawMessage(c)
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			if len(x) > 16<<10 {
				return fmt.Sprintf("[%d bytes elided]", len(x))
			}
		case map[string]any:
			for k, e := range x {
				x[k] = walk(e)
			}
		case []any:
			for i, e := range x {
				x[i] = walk(e)
			}
		}
		return v
	}
	b, _ := json.Marshal(walk(v))
	return b
}

func compact(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		b, _ := json.Marshal(s)
		return string(b)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// RestoreHistory seeds a resumed agent with the conversation rebuilt from
// its transcript. It is called before the first turn.
func (a *Agent) RestoreHistory(msgs []provider.Message) {
	a.mu.Lock()
	a.msgs = append(a.msgs, msgs...)
	a.mu.Unlock()
}
