// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/JunoVM/junocode/internal/provider"
)

// A subagent is a child loop in the daemon that works on one pool slot. Its
// bash, grep, glob and list run in the slot cell; read, write and edit are
// small commands run in the slot too (cat, printf), never openat2 on the host
// workspace, so the child cannot touch the real tree: everything it does lands
// in the slot's copy-on-write layer, for the parent to cell_diff and cell_merge.

const (
	defSubSteps  = 30
	maxSubSteps  = 100
	defSubTokens = 200_000
	maxSubTokens = 1_000_000
	maxSubAnswer = 16 << 10
	writeChunk   = 64 << 10
)

const subPrompt = "You are a subagent: you work on a private copy of the workspace (a slot) for a task " +
	"given by the main agent. Do the task, then finish with a concise final answer that says what you " +
	"did and found; do not paste long output."

var subTools = map[string]bool{"bash": true, "read": true, "write": true, "edit": true,
	"grep": true, "glob": true, "list": true, "skill": true}

func (a *Agent) spawnAgentTool() *tool {
	if a.parent != nil || a.cfg.Pool == nil {
		return nil
	}
	return &tool{
		name: "spawn_agent",
		desc: "Run a subagent on one cell slot: a child agent loop (same model) whose bash, read, write, edit, grep, glob and list " +
			"work on that slot's private copy of the workspace (your real workspace is never touched). It cannot spawn agents or use the web. " +
			"Give it a self-contained task in prompt. It stops at max_steps (default 30, at most 100) or token_budget " +
			"(prompt+completion tokens, default 200000, at most 1000000) and returns its final answer, the slot and how many files it changed; " +
			"then use cell_diff and cell_merge on that slot. Omit slot to use a free one. model (PROFILE/MODEL) picks the child's model; default is your own.",
		schema: `{"type":"object","additionalProperties":false,"properties":{"prompt":{"type":"string"},"slot":{"type":"string"},` +
			`"max_steps":{"type":"integer"},"token_budget":{"type":"integer"},"model":{"type":"string"}},"required":["prompt"]}`,
		prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
			var r struct {
				Prompt      string `json:"prompt"`
				Slot        string `json:"slot"`
				MaxSteps    int    `json:"max_steps"`
				TokenBudget int    `json:"token_budget"`
				Model       string `json:"model"`
			}
			if err := parse(raw, &r); err != nil {
				return "", "", nil, err
			}
			if strings.TrimSpace(r.Prompt) == "" {
				return "", "", nil, fmt.Errorf("empty prompt")
			}
			if r.MaxSteps < 0 || r.TokenBudget < 0 {
				return "", "", nil, fmt.Errorf("max_steps and token_budget must be positive")
			}
			if r.MaxSteps == 0 {
				r.MaxSteps = defSubSteps
			}
			if r.TokenBudget == 0 {
				r.TokenBudget = defSubTokens
			}
			if r.Model != "" {
				if v, ok := a.cfg.Prov.(provider.Validator); ok {
					if err := v.Validate(r.Model); err != nil {
						return "", "", nil, err
					}
				}
			}
			r.MaxSteps, r.TokenBudget = min(r.MaxSteps, maxSubSteps), min(r.TokenBudget, maxSubTokens)
			return "spawn", "spawn_agent: " + oneLine(r.Prompt, 100), func(ctx context.Context) (string, error) {
				return a.runChild(ctx, r.Prompt, r.Slot, r.MaxSteps, r.TokenBudget, r.Model)
			}, nil
		},
	}
}

// overBudget reports whether the session budget, or a child's own, is spent.
func (a *Agent) overBudget() bool {
	r := a
	if a.parent != nil {
		r = a.parent
	}
	r.mu.Lock()
	spent := r.spent
	r.mu.Unlock()
	if lim := r.cfg.TokenBudget; lim > 0 && spent >= lim {
		return true
	}
	if a.parent != nil && a.budget > 0 {
		return a.used() >= a.budget
	}
	return false
}

func (a *Agent) used() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ctxs.total.Prompt + a.ctxs.total.Completion
}

func (a *Agent) newChild(slot string, create bool, prompt string, steps, tokens int, model string) *Agent {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if model != "" {
		cfg.Model = model
	}
	cfg.MaxSteps, cfg.Pool, cfg.Spawner, cfg.Tx, cfg.Emit = steps, nil, nil, nil, nil
	cfg.Web = WebConfig{Off: true}
	c := &Agent{cfg: cfg, approve: map[string]string{}, pend: map[string]*pending{}, diffs: map[string]string{},
		parent: a, sub: slot, create: create, budget: tokens, skills: a.skills, projName: a.projName,
		jobs: map[int]*bgJob{}}
	c.cfg.SB = slotSB{c}
	c.tools = map[string]*tool{}
	for _, t := range c.toolset() {
		if t != nil && subTools[t.name] {
			if t.name == "bash" {
				t = subOpts(t)
			}
			c.tools[t.name] = t
			c.order = append(c.order, t.name)
		}
	}
	sys := a.msgs[0].Content + "\n\n" + subPrompt + "\n\nYour task:\n" + prompt
	c.msgs = []provider.Message{{Role: "system", Content: sys}}
	return c
}

// runChild runs a subagent to its end on one slot and reports it.
func (a *Agent) runChild(ctx context.Context, prompt, slotArg string, steps, tokens int, model string) (string, error) {
	i, create, err := a.claim(slotArg, slotArg == "")
	if err != nil {
		return "", err
	}
	slot := slotName(i)
	c := a.newChild(slot, create, prompt, steps, tokens, model)
	reason, final, n := c.turn(ctx, "Begin the task.")
	c.mu.Lock()
	unused := c.create
	dead := c.dead
	c.mu.Unlock()
	if dead != nil {
		a.markDead(i, dead)
		a.release(i, "dead", false)
		return "", fmt.Errorf("subagent %s stopped after %d steps: %v", slot, n, dead)
	}
	a.release(i, reason, unused) // a slot whose cell never started is not live
	text := final
	if reason != "final" {
		text = c.lastText
	}
	if len(text) > maxSubAnswer {
		text = strings.ToValidUTF8(text[:maxSubAnswer], "") + "\n[answer truncated at 16 KiB]"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "subagent %s: stopped: %s after %d steps, %d tokens\n", slot, reason, n, c.used())
	if unused {
		b.WriteString("slot: none used\n")
	} else {
		fmt.Fprintf(&b, "slot: %s, files changed: %s (cell_diff and cell_merge it)\n", slot, a.changedCount(ctx, slot))
	}
	b.WriteString("final answer:\n" + text)
	return b.String(), nil
}

func (a *Agent) changedCount(ctx context.Context, slot string) string {
	_, l, err := a.slotLayer(ctx, slot)
	if err != nil {
		return "unknown"
	}
	w, err := openWorkspace(a.cfg.Workspace)
	if err != nil {
		return "unknown"
	}
	defer w.close()
	chs, more, err := a.collect(l, w)
	if err != nil {
		return "unknown"
	}
	n := 0
	for _, c := range chs {
		if c.skip == "" {
			n++
		}
	}
	if more {
		return fmt.Sprint(n, "+")
	}
	return fmt.Sprint(n)
}

// slotSB runs a child's commands in its slot.
type slotSB struct{ c *Agent }

func (s slotSB) Exec(ctx context.Context, argv []string, out *os.File) (int, error) {
	c := s.c
	c.mu.Lock()
	create := c.create
	c.create = false
	c.mu.Unlock()
	code, err := c.parent.cfg.Pool.Exec(ctx, c.sub, create, argv, out)
	var d *SlotDeadError
	if errors.As(err, &d) {
		c.mu.Lock()
		c.dead = err
		c.mu.Unlock()
		return code, err
	}
	if err != nil && create {
		// the cell did not start: leave it as new for a retry
		c.mu.Lock()
		c.create = true
		c.mu.Unlock()
		c.parent.cfg.Pool.Reset(context.Background(), c.sub)
	}
	return code, err
}

func (s slotSB) ExecNet(context.Context, []string, *os.File) (int, error) {
	return 0, fmt.Errorf("subagents have no network")
}

// slotRel validates a model path against the workspace and returns it
// relative to the slot's working directory.
func (a *Agent) slotRel(p string) (string, error) {
	w := workspace{root: a.cfg.Workspace}
	r, err := w.rel(p)
	if err != nil {
		return "", pathErr("path", p, err)
	}
	if r == "." {
		return ".", nil
	}
	return "./" + r, nil
}

func (a *Agent) slotCmd(ctx context.Context, max int, script string, args ...string) (string, error) {
	argv := append([]string{"timeout", "--kill-after=2", "30", "sh", "-c", script, "sh"}, args...)
	out, code, err := capture(max, func(o *os.File) (int, error) { return a.cfg.SB.Exec(ctx, argv, o) })
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("%s", strings.TrimSpace(out))
	}
	return out, nil
}

func (a *Agent) slotRead(ctx context.Context, p string) ([]byte, error) {
	r, err := a.slotRel(p)
	if err != nil {
		return nil, err
	}
	out, err := a.slotCmd(ctx, maxFileBytes+1, `[ -f "$1" ] || { echo "$1 is not a regular file" >&2; exit 3; }; cat -- "$1"`, r)
	if err != nil {
		return nil, fmt.Errorf("read %s: %v", p, err)
	}
	if len(out) > maxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, maxFileBytes)
	}
	return []byte(out), nil
}

// slotWrite writes b to p in the slot; content travels as argv, in chunks
// cut at rune boundaries.
func (a *Agent) slotWrite(ctx context.Context, p string, b []byte) error {
	r, err := a.slotRel(p)
	if err != nil {
		return err
	}
	if r == "." {
		return fmt.Errorf("write %s: is a directory", p)
	}
	if len(b) > maxFileBytes || strings.IndexByte(string(b), 0) >= 0 {
		return fmt.Errorf("write %s: content is too large or has NUL bytes", p)
	}
	script := `mkdir -p -- "$(dirname -- "$1")" && printf %s "$2" > "$1"`
	for first := true; first || len(b) > 0; first = false {
		n := min(len(b), writeChunk)
		for n < len(b) && n > 0 && !utf8.RuneStart(b[n]) {
			n--
		}
		if _, err := a.slotCmd(ctx, 4096, script, r, string(b[:n])); err != nil {
			return fmt.Errorf("write %s: %v", p, err)
		}
		b = b[n:]
		script = `printf %s "$2" >> "$1"`
	}
	return nil
}

// subOpts makes a bash tool refuse what a subagent has no business with,
// network and background jobs, both before any approval: a job would run on
// in its slot after the subagent is gone, with nobody left to read it.
func subOpts(t *tool) *tool {
	n := *t
	n.prepare = func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
		var v struct {
			Network    bool `json:"network"`
			Background bool `json:"background"`
		}
		if json.Unmarshal(raw, &v) == nil {
			if v.Network {
				return "", "", nil, fmt.Errorf("subagents have no network")
			}
			if v.Background {
				return "", "", nil, fmt.Errorf("subagents have no background jobs")
			}
		}
		return t.prepare(ctx, id, raw)
	}
	return &n
}
