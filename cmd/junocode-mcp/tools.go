// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// The MCP tools. Every tool takes the instance name (or a state root path)
// and works on that instance's daemon, reached through internal/proto over
// store.Dirs.Socket() with the instance's XDG_* environment.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

const (
	descSpawn   = `spawn a junocode run: create or reuse the instance (a state root holding config/ run/ data/ state/ cache/ plus the workspace), write its config, start its daemon, create an agent session and send the prompt; returns the session id. plan_file is required: the prompt points at it. approvals is host (default: commands and workspace writes run freely inside the cell, network and sub-agents ask the host), strict (every class through the fixed auto rules, the rest asks the host) or local (the instance's own approve rules). continue_from starts a fresh session seeded with a state summary when resume is impossible.`
	descList    = `list the junocode instances and their sessions with their state. Read-only: never starts or restarts a daemon.`
	descStatus  = `one run's state: running, idle, approval or dead; the last turn-end reason (max_steps, done, error), steps used against the limit, calls, writes, reads, minutes to the first write, tokens and cost when known, and the pending approval (class and summary). Computed from the transcript; never starts or restarts a daemon.`
	descSend    = `send text to a running agent (findings, "continue").`
	descApprove = `answer a pending approval: yes (approve), no (deny) or always. class and summary are required and must be copied verbatim from junocode_status pending_approval: the call is refused if either differs from the pending action, so the host's permission rules see and judge the real action.`
	descTail    = `the last N transcript entries of a session, trimmed: assistant text capped, tool results as summaries. kinds filters by record kind.`
	descOutput  = `the full output of the session's last tool call; call_id must be that call's id.`
	descCancel  = `cancel the running turn (the session stays).`
	descStop    = `end the instance's sessions (kept on disk) and shut its daemon down; refuses while a turn runs unless force.`
)

var (
	schemaEmpty = map[string]any{"type": "object", "properties": map[string]any{}}

	schemaSpawn = map[string]any{
		"type":     "object",
		"required": []string{"name", "workspace", "prompt", "plan_file"},
		"properties": map[string]any{
			"name":           jstr("instance name, or a path to a state root"),
			"workspace":      jstr("absolute path of the directory the run works in"),
			"prompt":         jstr("the first message; it points at the plan file"),
			"plan_file":      jstr("absolute path of the plan file the run follows"),
			"model":          jstr("PROFILE/MODEL, default: the config's"),
			"max_steps":      jnum("step limit, default 400"),
			"context_window": jnum("context window in tokens, default: the model's"),
			"approve":        map[string]any{"type": "object", "description": "approval defaults: run, write, network, spawn (values as in the config: ask, allow, allow-workspace, deny, auto)", "additionalProperties": map[string]any{"type": "string"}},
			"approvals":      jstr("host (default): run allow, write allow-workspace, network ask, spawn auto; strict: every class auto, allow refused; local: this instance's own approve settings. host and strict set approve-always = exact; the approve map goes on top"),
			"continue_from":  jstr("instance whose state seeds the new session when resume is impossible"),
		},
	}
	schemaStop = map[string]any{
		"type": "object", "required": []string{"name"},
		"properties": map[string]any{
			"name":  jstr("instance name or state root path"),
			"force": map[string]any{"type": "boolean", "description": "stop even while a turn runs"},
		},
	}
	schemaNameOnly = map[string]any{
		"type": "object", "required": []string{"name"},
		"properties": map[string]any{"name": jstr("instance name or state root path")},
	}
	schemaNameSession = map[string]any{
		"type": "object", "required": []string{"name"},
		"properties": map[string]any{
			"name":    jstr("instance name or state root path"),
			"session": jstr("session id or unambiguous prefix; default: the newest"),
		},
	}
	schemaNameSessionText = map[string]any{
		"type": "object", "required": []string{"name", "session", "text"},
		"properties": map[string]any{
			"name":    jstr("instance name or state root path"),
			"session": jstr("session id or unambiguous prefix"),
			"text":    jstr("what to send"),
		},
	}
	schemaApprove = map[string]any{
		"type":     "object",
		"required": []string{"name", "session", "decision", "class", "summary"},
		"properties": map[string]any{
			"name":     jstr("instance name or state root path"),
			"session":  jstr("session id or unambiguous prefix"),
			"decision": jstr("yes (approve), no (deny) or always"),
			"class":    jstr("the pending approval's class, copied from junocode_status pending_approval"),
			"summary":  jstr("the pending approval's summary, copied verbatim from junocode_status pending_approval"),
			"approval": jstr("the approval id; default: the session's first pending one"),
		},
	}
	schemaNameSessionID = map[string]any{
		"type": "object", "required": []string{"name", "session", "call_id"},
		"properties": map[string]any{
			"name":    jstr("instance name or state root path"),
			"session": jstr("session id or unambiguous prefix"),
			"call_id": jstr("the tool call's id"),
		},
	}
	schemaTail = map[string]any{
		"type": "object", "required": []string{"name", "session"},
		"properties": map[string]any{
			"name":    jstr("instance name or state root path"),
			"session": jstr("session id or unambiguous prefix"),
			"n":       jnum("how many entries, default 20"),
			"kinds":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "keep only these record kinds"},
		},
	}
)

func jstr(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
func jnum(d string) map[string]any { return map[string]any{"type": "integer", "description": d} }

// toolArgs decodes a call's arguments.
func toolArgs(args json.RawMessage, v any) error {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("bad arguments: %v", err)
	}
	return nil
}

// toolList lists the instances.
func toolList(args json.RawMessage) (any, error) {
	rows, err := instanceRows()
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []instanceRow{}
	}
	return rows, nil
}

// resolveInstance loads an instance's root and record.
func resolveInstance(name string) (string, *Instance, error) {
	root, err := instancePath(name)
	if err != nil {
		return "", nil, err
	}
	in, err := loadInstance(root)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return root, nil, err
		}
		if !looksLikeRoot(root) {
			return root, nil, fmt.Errorf("no instance %q (spawn it first)", name)
		}
		// a state root passed by path, with no instance.json yet: the
		// sessions under data/ are still there
		in = nil
	}
	return root, in, nil
}

// looksLikeRoot reports whether root is laid out as an instance.
func looksLikeRoot(root string) bool {
	st, err := os.Stat(filepath.Join(root, "data", "junocode", "sessions"))
	return err == nil && st.IsDir()
}

// toolStatus computes one session's status; it never starts a daemon.
func toolStatus(args json.RawMessage) (any, error) {
	var p struct {
		Name    string `json:"name"`
		Session string `json:"session"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	root, in, err := resolveInstance(p.Name)
	if err != nil {
		return nil, err
	}
	d := dirs(root)
	id := p.Session
	if id == "" {
		if id = latestSession(d, in); id == "" {
			return nil, fmt.Errorf("instance %q has no session yet", p.Name)
		}
	} else if in != nil {
		id, err = resolveID(d, in, id)
		if err != nil {
			return nil, err
		}
	}
	st, err := sessionStatus(d, id, daemonAlive(d))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no session %q under %s", id, root)
		}
		return nil, err
	}
	st.Model = instanceModel(d)
	return st, nil
}

// resolveID maps a session id or prefix onto the instance's sessions.
func resolveID(d store.Dirs, in *Instance, s string) (string, error) {
	if store.ValidID(s) {
		return s, nil
	}
	hit := ""
	for _, id := range in.Sessions {
		if strings.HasPrefix(id, s) {
			if hit != "" {
				return "", fmt.Errorf("session %q: more than one match", s)
			}
			hit = id
		}
	}
	if hit != "" {
		return hit, nil
	}
	return "", fmt.Errorf("no session %q in instance %s", s, in.Name)
}

// instanceModel reads the instance config's model.
func instanceModel(d store.Dirs) string {
	cfg, err := store.LoadConfig(filepath.Join(d.Config, "config"))
	if err != nil {
		return ""
	}
	if cfg.DefaultModel != "" {
		return cfg.DefaultModel
	}
	return cfg.Model
}

// dialInstance dials the instance's daemon; no autostart from here either:
// a tool that finds nobody there says so.
func dialInstance(root string) (*proto.Client, error) {
	c, err := proto.Dial(dirs(root).Socket())
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("daemon not running for %s (spawn it first)", root)
		}
		return nil, err
	}
	return c, nil
}

// callDaemon runs one op on the instance's daemon and closes the connection.
func callDaemon(root string, req proto.Request) (*proto.Reply, error) {
	c, err := dialInstance(root)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	r, _, err := c.Call(req)
	return &r, err
}

// withSession resolves the session, runs f on the daemon and answers.
func withSession(name, session string, f func(root string, in *Instance, id string, c *proto.Client) (any, error)) (any, error) {
	root, in, err := resolveInstance(name)
	if err != nil {
		return nil, err
	}
	id := session
	if in != nil && session != "" && !store.ValidID(session) {
		if id, err = resolveID(dirs(root), in, session); err != nil {
			return nil, err
		}
	}
	if id == "" && in != nil {
		if id = latestSession(dirs(root), in); id == "" {
			return nil, fmt.Errorf("instance %q has no session yet", name)
		}
	}
	c, err := dialInstance(root)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return f(root, in, id, c)
}

// toolSend starts a turn.
func toolSend(args json.RawMessage) (any, error) {
	var p struct {
		Name    string `json:"name"`
		Session string `json:"session"`
		Text    string `json:"text"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	return withSession(p.Name, p.Session, func(root string, in *Instance, id string, c *proto.Client) (any, error) {
		if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: p.Text}); err != nil {
			return nil, err
		}
		return map[string]any{"session": id, "sent": true}, nil
	})
}

// toolApprove answers the pending approval; yes/no/always. Class and
// summary must name the pending action, so the answer carries what is
// approved to the host that has to judge it.
func toolApprove(args json.RawMessage) (any, error) {
	var p struct {
		Name     string `json:"name"`
		Session  string `json:"session"`
		Decision string `json:"decision"`
		Class    string `json:"class"`
		Summary  string `json:"summary"`
		Approval string `json:"approval"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	dec := map[string]string{"yes": "approve", "no": "deny", "always": "always", "approve": "approve", "deny": "deny"}[p.Decision]
	if dec == "" {
		return nil, fmt.Errorf("decision must be yes, no or always")
	}
	if p.Class == "" || p.Summary == "" {
		return nil, fmt.Errorf("class and summary are required: copy them from junocode_status pending_approval, or the call approves no action anyone can see")
	}
	return withSession(p.Name, p.Session, func(root string, in *Instance, id string, c *proto.Client) (any, error) {
		appr := p.Approval
		if appr == "" {
			r, _, err := c.Call(proto.Request{Op: "session.list"})
			if err != nil {
				return nil, err
			}
			for _, s := range r.Sessions {
				if s.ID == id && len(s.Pending) > 0 {
					appr = s.Pending[0].ID
				}
			}
			if appr == "" {
				return nil, fmt.Errorf("session %s has no pending approval", id)
			}
		}
		if _, _, err := c.Call(proto.Request{Op: "agent.approve", Session: id, Approval: appr, Decision: dec,
			Class: p.Class, Summary: p.Summary}); err != nil {
			return nil, err
		}
		return map[string]any{"session": id, "approval": appr, "decision": dec}, nil
	})
}

// toolCancel ends the turn, the session stays.
func toolCancel(args json.RawMessage) (any, error) {
	var p struct {
		Name    string `json:"name"`
		Session string `json:"session"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	return withSession(p.Name, p.Session, func(root string, in *Instance, id string, c *proto.Client) (any, error) {
		if _, _, err := c.Call(proto.Request{Op: "agent.cancel", Session: id}); err != nil {
			return nil, err
		}
		return map[string]any{"session": id, "cancelled": true}, nil
	})
}

// toolStop shuts the instance's daemon down; force overrides a running turn.
func toolStop(args json.RawMessage) (any, error) {
	var p struct {
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	root, _, err := resolveInstance(p.Name)
	if err != nil {
		return nil, err
	}
	if !p.Force {
		for _, s := range sessionsOf(root, mustLoad(root)) {
			if s.Busy {
				return nil, fmt.Errorf("a turn is running in %s; pass force to stop anyway", s.ID)
			}
		}
	}
	// an idle session still holds its cell, and the daemon only leaves with
	// none running: end every session (kept on disk, not purged) first
	for _, s := range sessionsOf(root, mustLoad(root)) {
		if _, err := callDaemon(root, proto.Request{Op: "session.kill", Session: s.ID}); err != nil {
			return nil, fmt.Errorf("ending session %s: %v", s.ID, err)
		}
	}
	if _, err := callDaemon(root, proto.Request{Op: "daemon.shutdown"}); err != nil {
		var pe *proto.Error
		if errors.As(err, &pe) && pe.Code == proto.ErrBusy && p.Force {
			return nil, fmt.Errorf("daemon refuses to leave with running sessions: %v", err)
		}
		return nil, err
	}
	return map[string]any{"stopped": true}, nil
}

func mustLoad(root string) *Instance {
	in, err := loadInstance(root)
	if err != nil {
		return &Instance{}
	}
	return in
}

// toolTail returns the last n transcript entries, trimmed.
func toolTail(args json.RawMessage) (any, error) {
	var p struct {
		Name    string   `json:"name"`
		Session string   `json:"session"`
		N       int      `json:"n"`
		Kinds   []string `json:"kinds"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	root, in, err := resolveInstance(p.Name)
	if err != nil {
		return nil, err
	}
	d := dirs(root)
	id := p.Session
	if id == "" {
		if id = latestSession(d, in); id == "" {
			return nil, fmt.Errorf("instance %q has no session yet", p.Name)
		}
	} else if in != nil {
		if id, err = resolveID(d, in, id); err != nil {
			return nil, err
		}
	}
	b, err := os.ReadFile(filepath.Join(d.Session(id), "transcript.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no session %q under %s", id, root)
		}
		return nil, err
	}
	n := p.N
	if n <= 0 {
		n = 20
	}
	keep := map[string]bool{}
	for _, k := range p.Kinds {
		keep[k] = true
	}
	var lines []string
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if ln == "" {
			continue
		}
		if len(keep) > 0 {
			var h struct {
				Kind string
			}
			if json.Unmarshal([]byte(ln), &h) != nil || !keep[h.Kind] {
				continue
			}
		}
		lines = append(lines, ln)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := make([]json.RawMessage, 0, len(lines))
	for _, ln := range lines {
		out = append(out, json.RawMessage(trimRecord(ln)))
	}
	return map[string]any{"session": id, "entries": out}, nil
}

// trimRecord cuts a transcript line for a caller watching from outside:
// assistant text capped, tool results as summaries.
func trimRecord(ln string) string {
	var r map[string]any
	if json.Unmarshal([]byte(ln), &r) != nil {
		return ln
	}
	cap := func(k string, n int) {
		if s, ok := r[k].(string); ok && len(s) > n {
			r[k] = s[:n] + "…"
		}
	}
	cap("text", 400)
	cap("summary", 200)
	cap("error", 200)
	if args, ok := r["args"].(string); ok && len(args) > 200 {
		r["args"] = args[:200] + "…"
	}
	if b, err := json.Marshal(r); err == nil {
		return string(b)
	}
	return ln
}

// toolOutputData is what junocode_output returns.
type toolOutputData struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Out  string `json:"out"`
}

// toolOutput fetches one tool call's full output through agent.tool_output.
func toolOutput(args json.RawMessage) (any, error) {
	var p struct {
		Name    string `json:"name"`
		Session string `json:"session"`
		CallID  string `json:"call_id"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	return withSession(p.Name, p.Session, func(root string, in *Instance, id string, c *proto.Client) (any, error) {
		r, _, err := c.Call(proto.Request{Op: "agent.tool_output", Session: id})
		if err != nil {
			return nil, toolOutputErr(err)
		}
		if len(r.Data) == 0 {
			return nil, fmt.Errorf("daemon answered without data: no tool has run in %s yet", id)
		}
		var d toolOutputData
		if err := json.Unmarshal(r.Data, &d); err != nil {
			return nil, fmt.Errorf("daemon: unexpected agent.tool_output reply: %v", err)
		}
		if p.CallID != "" && d.ID != p.CallID {
			return nil, fmt.Errorf("call %q is not the last tool call (its id is %s)", p.CallID, d.ID)
		}
		return d, nil
	})
}

// toolOutputErr maps a daemon refusal to a clear error.
func toolOutputErr(err error) error {
	var pe *proto.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case proto.ErrUnknownOp, proto.ErrInvalid:
			return fmt.Errorf("this daemon has no agent.tool_output (juno-shell part B missing); full tool output needs a newer daemon")
		case proto.ErrNoSession, proto.ErrNotRunning:
			return fmt.Errorf("daemon: %v", err)
		}
	}
	return err
}

// toolSpawn creates or reuses the instance and starts the run.
func toolSpawn(args json.RawMessage) (any, error) {
	var p struct {
		Name          string            `json:"name"`
		Workspace     string            `json:"workspace"`
		Prompt        string            `json:"prompt"`
		PlanFile      string            `json:"plan_file"`
		Model         string            `json:"model"`
		MaxSteps      int               `json:"max_steps"`
		ContextWindow int               `json:"context_window"`
		Approve       map[string]string `json:"approve"`
		Approvals     string            `json:"approvals"`
		ContinueFrom  string            `json:"continue_from"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if p.Name == "" || p.Workspace == "" || p.Prompt == "" {
		return nil, fmt.Errorf("name, workspace and prompt are required")
	}
	if p.Approvals == "" {
		p.Approvals = "host" // free inside the cell, the host decides at the boundary
	}
	if p.Approvals != "host" && p.Approvals != "strict" && p.Approvals != "local" {
		return nil, fmt.Errorf("approvals must be host, strict or local")
	}
	if p.Approve != nil && p.Approvals != "local" {
		// refused before anything is written
		if _, err := driverApprovals(p.Approvals, p.Approve); err != nil {
			return nil, err
		}
	}
	if p.PlanFile == "" {
		return nil, fmt.Errorf("plan_file is required: a run without a plan wastes most of its time on design")
	}
	ws, err := filepath.Abs(p.Workspace)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(ws); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("workspace %s is not a directory", ws)
	}
	if st, err := os.Stat(p.PlanFile); err != nil || st.IsDir() {
		return nil, fmt.Errorf("plan file %s missing", p.PlanFile)
	}
	plan, _ := filepath.Abs(p.PlanFile)
	// the agent's cell sees the workspace only: a plan elsewhere reads as missing
	// compare resolved paths, so a symlink pointing out of the workspace is caught too
	realWS, errWS := filepath.EvalSymlinks(ws)
	realPlan, errPlan := filepath.EvalSymlinks(plan)
	if errWS != nil || errPlan != nil {
		return nil, fmt.Errorf("plan file %s or workspace %s cannot be resolved", plan, ws)
	}
	if rel, err := filepath.Rel(realWS, realPlan); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, fmt.Errorf("plan file %s is outside the workspace %s: the agent's cell cannot read it; put the plan inside the workspace", plan, ws)
	}
	root, err := instancePath(p.Name)
	if err != nil {
		return nil, err
	}
	if !nameRe.MatchString(p.Name) { // a root given by path: list it later
		if err := recordPathRoot(root); err != nil {
			return nil, err
		}
	}
	in, err := loadInstance(root)
	if errors.Is(err, os.ErrNotExist) {
		in = &Instance{Name: p.Name, Workspace: ws, PlanFile: plan, Created: time.Now().Unix(),
			MaxSteps: p.MaxSteps, ContextWindow: p.ContextWindow, Model: p.Model}
	} else if err != nil {
		return nil, err
	}
	if in.Workspace != ws {
		return nil, fmt.Errorf("instance %q works in %s, not %s", in.Name, in.Workspace, ws)
	}
	// the juno binary must exist and be executable before anything starts
	cfgPath := filepath.Join(root, "config", "junocode", "config")
	for _, d := range []string{"config/junocode", "run", "data", "state", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			return nil, err
		}
	}
	juno, err := findJunoBin(cfgPath)
	if err != nil {
		return nil, err
	}
	fresh := false
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		if err := writeConfig(cfgPath, in, juno, p.Approve, p.Approvals); err != nil {
			return nil, err
		}
		fresh = true
	} else if err != nil {
		return nil, err
	} else {
		// a config the store refuses fails here, with its own wording,
		// before this run's keys are written over it
		if _, err := store.LoadConfig(cfgPath); err != nil {
			return nil, fmt.Errorf("%s", err)
		}
		if len(p.Approve) > 0 || p.MaxSteps > 0 || p.ContextWindow > 0 || p.Model != "" || p.Approvals != "local" {
			// the caller's values win for this run
			keys := map[string]string{}
			if p.Approvals != "local" {
				// the driver's defaults, the caller's map on top,
				// approve-always exact
				ap, err := driverApprovals(p.Approvals, p.Approve)
				if err != nil {
					return nil, err
				}
				for k, v := range ap {
					keys["approve."+k] = v
				}
				keys["approve-always"] = "exact"
			} else {
				for k, v := range p.Approve {
					keys["approve."+k] = v
				}
			}
			if p.Model != "" {
				keys["model"] = p.Model
			}
			if p.MaxSteps > 0 {
				keys["max-steps"] = fmt.Sprint(p.MaxSteps)
			}
			if p.ContextWindow > 0 {
				keys["context-window"] = fmt.Sprint(p.ContextWindow)
			}
			if err := setConfigKeys(cfgPath, keys); err != nil {
				return nil, err
			}
		}
	}
	// a config the store refuses must fail loudly, with its own wording:
	// the daemon would report exactly this at startup
	if _, err := store.LoadConfig(cfgPath); err != nil {
		return nil, fmt.Errorf("%s", err)
	}
	if fresh {
		// the defaults, written explicitly: the store's values for the
		// keys the config left out
		if cfg, err := store.LoadConfig(cfgPath); err == nil {
			in.ContextWindow = cfg.ContextWindow
			if err := setConfigKeys(cfgPath, map[string]string{"context-window": fmt.Sprint(cfg.ContextWindow)}); err != nil {
				return nil, err
			}
		}
	}
	if in.MaxSteps == 0 {
		in.MaxSteps = p.MaxSteps
	}
	if in.ContextWindow == 0 {
		in.ContextWindow = p.ContextWindow
	}
	if in.Model == "" {
		in.Model = p.Model
	}
	if err := in.save(root); err != nil {
		return nil, err
	}
	// the daemon runs with the instance's XDG_* environment
	if err := startDaemon(root, juno); err != nil {
		return nil, err
	}
	c, err := dialInstance(root)
	if err != nil {
		return nil, fmt.Errorf("daemon did not come up: %v", err)
	}
	defer c.Close()
	cwd := in.Workspace
	prompt := p.Prompt
	if p.ContinueFrom != "" {
		// resume is impossible: a fresh session whose first message is a
		// generated state summary
		prompt = stateSummary(dirs(root), p.ContinueFrom, plan, p.Prompt)
		if prompt == "" {
			return nil, fmt.Errorf("no state to continue from under %s", p.ContinueFrom)
		}
	}
	// the config is validated by the hello and the create: a bad value
	// comes back as the daemon's own error, verbatim
	r, _, err := c.Call(proto.Request{Op: "session.create", Kind: "agent", Cwd: cwd})
	if err != nil {
		return nil, err
	}
	id := r.Session.ID
	in.Sessions = append(in.Sessions, id)
	in.save(root)
	if _, _, err := c.Call(proto.Request{Op: "agent.send", Session: id, Text: prompt}); err != nil {
		return nil, err
	}
	return map[string]any{"instance": in.Name, "session": id, "workspace": cwd}, nil
}

// startDaemon launches the instance's daemon with its XDG_* environment and
// waits for the hello. A config error surfaces here.
func startDaemon(root, juno string) error {
	if c, err := proto.Dial(dirs(root).Socket()); err == nil {
		c.Close()
		return nil // somebody answers already
	}
	bin := findDaemonBin()
	if bin == "" {
		return fmt.Errorf("daemon not running and junocoded not found (set JUNOCODE_BIN)")
	}
	sock := dirs(root).Socket()
	if len(sock) > 107 {
		return fmt.Errorf("daemon socket path too long (%d bytes, the limit is 107): %s; use a shorter state root (JUNOCODE_RUNS)", len(sock), sock)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return err
	}
	os.Remove(sock) // stale socket, nobody listens
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), xdgEnv(root)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	for i := 0; i < 100; i++ {
		select {
		case <-exited:
			os.Remove(sock)
			return fmt.Errorf("daemon did not come up: %s", strings.TrimSpace(out.String()))
		case <-time.After(100 * time.Millisecond):
		}
		if c, err := proto.Dial(sock); err == nil {
			c.Close()
			return nil
		}
	}
	os.Remove(sock)
	return fmt.Errorf("daemon did not come up: %s", strings.TrimSpace(out.String()))
}

// stateSummary is the first message of a continue_from run: the plan file,
// the last turn-end reason and the files written so far.
func stateSummary(d store.Dirs, from, plan, extra string) string {
	root, err := instancePath(from)
	if err != nil {
		return ""
	}
	id := latestSession(dirs(root), nil)
	if id == "" {
		return ""
	}
	st, err := sessionStatus(dirs(root), id, false)
	if err != nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "A previous run of this task stopped: reason %s after %d steps. ", st.TurnEnd, st.Steps)
	if len(st.Files) > 0 {
		b.WriteString("Files written so far: " + strings.Join(st.Files, ", ") + ". ")
	}
	b.WriteString("The plan is in " + plan + "; re-read it, check what is already done, and continue from there. ")
	b.WriteString(extra)
	return b.String()
}
