// Copyright 2026, Dario Casalinuovo. All rights reserved.

// Resuming an agent session from its transcript: a stored agent session has
// no live agent and its cell is gone, so the agent is rebuilt from the
// transcript (a summary stands in for the earlier turns) and the cell is
// started again. The transcript is then appended to as before.
package session

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"juno.local/junocode/internal/agent"
	"juno.local/junocode/internal/proto"
	"juno.local/junocode/internal/provider"
	"juno.local/junocode/internal/store"
	"juno.local/junocode/internal/web"
	"juno.local/junogo"
)

// agentRecords are the transcript kinds that carry the conversation.
var agentRecords = map[string]bool{"user": true, "assistant": true, "tool_call": true, "tool_result": true, "turn_end": true}

// transcriptTurn is one replayed turn: its tool records belong to the
// assistant record ahead of them.
type transcriptTurn struct {
	user   *string
	assist *assistantTurn
	tools  []provider.ToolResult
}

type assistantTurn struct {
	Text  string
	Calls []provider.ToolCall
}

// transcriptHistory turns the agent records of a transcript into messages
// for the provider: one user turn each, with its assistant message and tool
// results. Elided or compacted history is fine, the last turns are intact.
func transcriptHistory(recs []json.RawMessage) []provider.Message {
	var hist []provider.Message
	var turn transcriptTurn
	flush := func() {
		if turn.user == nil {
			turn = transcriptTurn{}
			return
		}
		hist = append(hist, provider.Message{Role: "user", Content: *turn.user})
		if turn.assist != nil {
			hist = append(hist, provider.Message{Role: "assistant", Content: turn.assist.Text, ToolCalls: turn.assist.Calls})
		}
		for _, t := range turn.tools {
			hist = append(hist, provider.Message{Role: "tool", ToolCallID: t.ID, Content: t.Text})
		}
		turn = transcriptTurn{}
	}
	for _, raw := range recs {
		var m struct {
			Kind    string
			Text    string
			ID      string
			Name    string
			Args    json.RawMessage
			Error   string
			Summary string
			OK      *bool `json:"ok"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m.Kind {
		case "user":
			flush()
			u := m.Text
			turn.user = &u
		case "assistant":
			if turn.assist == nil {
				turn.assist = &assistantTurn{Text: m.Text}
			} else {
				turn.assist.Text += m.Text
			}
		case "tool_call":
			if turn.assist == nil {
				turn.assist = &assistantTurn{}
			}
			turn.assist.Calls = append(turn.assist.Calls, provider.ToolCall{ID: m.ID, Name: m.Name, Arguments: m.Args})
		case "tool_result":
			// the record keeps a one-line summary, not the full output
			content := m.Summary
			if content == "" {
				content = "ok"
			}
			if m.Error != "" {
				content = "error: " + m.Error
			} else if m.OK != nil && !*m.OK {
				content = "error: " + content
			}
			turn.tools = append(turn.tools, provider.ToolResult{ID: m.ID, Text: content})
		case "turn_end":
			flush()
		}
	}
	flush()
	return hist
}

// resumeSummary builds the summary message of the earlier turns.
func resumeSummary(hist []provider.Message) string {
	if len(hist) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Summary of the earlier conversation (resumed from disk):\n")
	for _, m := range hist {
		s := strings.TrimSpace(m.Content)
		if m.Role == "tool" {
			continue
		}
		b.WriteString("- ")
		switch {
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			names := make([]string, 0, len(m.ToolCalls))
			for _, c := range m.ToolCalls {
				names = append(names, c.Name)
			}
			b.WriteString("ran " + strings.Join(names, ", "))
			if s != "" {
				b.WriteString(": " + firstLines(s, 4))
			}
		case m.Role == "assistant":
			b.WriteString("said: " + firstLines(s, 4))
		default:
			b.WriteString("user: " + firstLines(s, 8))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// firstLines is the first n non-empty lines of s, each at most 200 bytes.
func firstLines(s string, n int) string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if len(l) > 200 {
			l = l[:200]
		}
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
		if len(out) == n {
			break
		}
	}
	return strings.Join(out, " / ")
}

// readTranscript loads a session's transcript.jsonl as raw records.
func readTranscript(dir string) ([]json.RawMessage, error) {
	f, err := os.Open(filepath.Join(dir, "transcript.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []json.RawMessage
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var h struct {
			Kind string
		}
		if json.Unmarshal(sc.Bytes(), &h) == nil && h.Kind != "" {
			out = append(out, append(json.RawMessage(nil), sc.Bytes()...))
		}
	}
	return out, sc.Err()
}

// ResumeRebuild rebuilds the agent of a stored session from its transcript
// and restarts its cell. It runs at most once per daemon, before the
// session's first agent op or attach.
func (s *Session) ResumeRebuild(ctx context.Context, env *Env) error {
	s.resumeMu.Lock()
	defer s.resumeMu.Unlock()
	if s.agent() != nil {
		return nil
	}
	if s.resumeFailed {
		if s.meta.Kind != "agent" {
			return &proto.Error{Code: proto.ErrNotRunning, Msg: "session is not running"}
		}
		return &proto.Error{Code: proto.ErrIO, Msg: "resume failed earlier; see the daemon log"}
	}
	if err := store.Private(env.Dirs.Session(s.meta.ID)); err != nil {
		s.resumeFailed = true
		return err
	}
	recs, err := readTranscript(env.Dirs.Session(s.meta.ID))
	if err != nil {
		s.resumeFailed = true
		return &proto.Error{Code: proto.ErrIO, Msg: "resume: " + err.Error()}
	}
	var conv []json.RawMessage
	for _, r := range recs {
		var h struct {
			Kind string
		}
		if json.Unmarshal(r, &h) == nil && agentRecords[h.Kind] {
			conv = append(conv, r)
		}
	}
	hist := transcriptHistory(conv)
	sum := resumeSummary(hist)

	approve, err := store.ApproveDefaults(env.Cfg.Approve)
	if err != nil {
		s.resumeFailed = true
		return &proto.Error{Code: proto.ErrInvalid, Msg: err.Error()}
	}
	tx, err := env.Dirs.OpenTranscript(s.meta.ID)
	if err != nil {
		s.resumeFailed = true
		return err
	}
	cell := "jc-" + s.meta.ID
	var sb agent.Sandbox
	var sp agent.Spawner
	var jsb *junoSandbox
	var pool agent.Pool
	if env.NewSandbox != nil {
		sb, sp = env.NewSandbox(s.meta.ID, s.meta.Cwd)
	} else {
		jsb = &junoSandbox{env: env, cell: cell, ws: s.meta.Cwd, policy: s.meta.Policy}
		sb, sp = jsb, siblingSpawner{jsb}
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var err error
		if pool, err = startAgentCell(sctx, env, jsb); err != nil {
			jsb.remove(cell)
			tx.Close()
			s.resumeFailed = true
			var je *junogo.Error
			if errors.As(err, &je) && je.Code == "POLICY_DENIED" {
				return &proto.Error{Code: proto.ErrPolicy, Msg: je.Msg}
			}
			var pe *proto.Error
			if errors.As(err, &pe) {
				return pe
			}
			return &proto.Error{Code: proto.ErrIO, Msg: "resume: " + err.Error()}
		}
	}
	wc := agent.WebConfig{Off: env.Cfg.Web == "off", Crawl: env.Cfg.WebCrawl == "ask", Allow: env.Cfg.WebAllow}
	if jsb != nil {
		wc.Fetch = &web.Fetcher{Run: jsb.ExecProxy, Exe: cellFetch}
		if env.FetchHook != nil {
			env.FetchHook(wc.Fetch)
		}
	} else if env.NewWeb != nil {
		wc.Fetch = env.NewWeb()
	}
	wc.Search = web.NewSearcher(env.Cfg.WebSearch, wc.Fetch, env.SearchSend)
	model := s.modelSpec()
	ag := agent.New(agent.Config{Web: wc, CoreTools: env.Cfg.Tools != "all",
		Workspace: s.meta.Cwd, SessionsDir: env.Dirs.Sessions(), CheckpointDir: filepath.Join(env.Dirs.Session(s.meta.ID), "checkpoints"),
		Prov: env.Prov, Model: model, SB: sb, Spawner: sp, Pool: pool, BuildDir: env.Cfg.PoolBuild,
		PoolBase: env.Cfg.PoolBase, Tx: tx,
		Emit:    func(ev string, d map[string]any) { env.emitAgent(s.meta.ID, ev, d) },
		Approve: approve, MaxSteps: env.Cfg.MaxSteps, TokenBudget: env.Cfg.TokenBudget,
		ContextWindow: env.Cfg.Window(model), ContextReserve: env.Cfg.ContextReserve, SessionID: s.meta.ID,
	})
	if sum != "" {
		ag.RestoreHistory([]provider.Message{{Role: "user", Content: sum}})
	}
	s.mu.Lock()
	s.meta.State = "running"
	m := s.meta
	s.mu.Unlock()
	s.touch()
	s.mu.Lock()
	s.sb, s.ag, s.tx = jsb, ag, tx
	s.mu.Unlock()
	if err := env.Dirs.SaveMeta(m); err != nil {
		s.resumeFailed = true
		ag.Cancel()
		ag.Close()
		if jsb != nil {
			jsb.remove(cell)
		}
		tx.Close()
		return &proto.Error{Code: proto.ErrIO, Msg: "resume: " + err.Error()}
	}
	tx.Add("resumed", map[string]any{"cwd": m.Cwd, "cell": cell, "turns": len(hist)})
	env.emit(m.ID, "session.resumed", map[string]any{"turns": len(hist)})
	return nil
}
