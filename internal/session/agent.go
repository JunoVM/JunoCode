// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
	"github.com/JunoVM/junocode/internal/web"
)

// junoSandbox is the agent's cell: the project directory bound read-write at
// its own path, on the agent preset's read-only host root.
type junoSandbox struct {
	env    *Env
	cell   string
	ws     string
	policy string
	mu     sync.Mutex
	n      int
	names  []string
}

func (j *junoSandbox) opts(roWorkspace bool) []string {
	if j.env.qemu() {
		return j.qemuOpts(roWorkspace)
	}
	o := append([]string{"--preset", "agent"}, j.env.rootOpts()...)
	o = append(o, "--cwd", j.ws, "--env", "HOME=/tmp")
	if roWorkspace {
		o = append(o, "--bind-ro", j.ws+":"+j.ws, "--pids", "64")
	} else {
		o = append(o, "--bind", j.ws+":"+j.ws, "--landlock-rw", j.ws)
	}
	if !roWorkspace {
		o = append(o, j.env.poolOpts()...)
	}
	o = append(o, j.env.cellOpts()...)
	o = append(o, j.env.limitOpts()...)
	o = append(o, j.env.userOpts()...)
	if j.policy != "" {
		o = append(o, "--policy", j.policy)
	}
	return o
}

// qemuOpts is a cell on juno's qemu backend: a VM with its own kernel, the
// host root read-only and the workspace shared in. The VM is the boundary, so
// the ns-only settings (landlock, user, idmap, masks, egress proxy,
// delegation) are not passed; juno would refuse them.
func (j *junoSandbox) qemuOpts(roWorkspace bool) []string {
	root := "host-ro"
	if img := j.env.Cfg.CellImage; img != "" {
		root = "image:" + img
	}
	o := []string{"--preset", "agent", "--backend", "qemu",
		"--qemu.kernel", j.env.Cfg.CellQemuKernel, "--qemu.initrd", j.env.Cfg.CellQemuInitrd,
		"--root", root, "--cwd", j.ws, "--env", "HOME=/tmp", "--tmpfs", "/tmp"}
	if roWorkspace {
		o = append(o, "--bind-ro", j.ws+":"+j.ws)
	} else {
		o = append(o, "--bind", j.ws+":"+j.ws)
		if n := j.env.Cfg.PoolJobs; n > 0 {
			o = append(o, "--env", "MAKEFLAGS=-j"+strconv.Itoa(n), "--env", "CMAKE_BUILD_PARALLEL_LEVEL="+strconv.Itoa(n))
		}
	}
	if j.policy != "" {
		o = append(o, "--policy", j.policy)
	}
	return o
}

// sessionOpts are the session cell's own settings: the idmap and the egress
// allowlist. Child cells inherit only the root kind.
func (j *junoSandbox) sessionOpts() []string {
	if j.env.qemu() {
		return nil
	}
	return append(j.env.idmapOpts(), j.env.egressOpts()...)
}

func (j *junoSandbox) start(ctx context.Context, name string, opts []string) error {
	_, err := j.env.Juno.Start(ctx, junogo.Spec{Name: name, Options: opts, Command: []string{"sleep", "infinity"}})
	return err
}

func (j *junoSandbox) remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j.env.Juno.Remove(ctx, name, true)
}

func exitCode(st syscall.WaitStatus) int {
	if st.Signaled() {
		return 128 + int(st.Signal())
	}
	return st.ExitStatus()
}

func (j *junoSandbox) run(ctx context.Context, cell string, argv []string, out *os.File) (int, error) {
	cl, err := junogo.DialContext(ctx, cell)
	if err != nil {
		return 0, err
	}
	st, err := cl.Exec(ctx, argv, nil, out, out)
	if err != nil {
		return 0, err
	}
	return exitCode(st), nil
}

func (j *junoSandbox) Exec(ctx context.Context, argv []string, out *os.File) (int, error) {
	return j.run(ctx, j.cell, argv, out)
}

// transient runs argv in a one-off cell and removes it.
func (j *junoSandbox) transient(ctx context.Context, tag string, opts []string, argv []string, out *os.File) (int, error) {
	j.mu.Lock()
	j.n++
	name := fmt.Sprintf("%s-%s%d", j.cell, tag, j.n)
	j.names = append(j.names, name)
	j.mu.Unlock()
	defer j.remove(name)
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := j.start(sctx, name, opts); err != nil {
		return 0, err
	}
	return j.run(ctx, name, argv, out)
}

func (j *junoSandbox) ExecNet(ctx context.Context, argv []string, out *os.File) (int, error) {
	return j.transient(ctx, "n", append(j.opts(false), "--net", "nat"), argv, out)
}

// cellFetch is where the fetcher binary appears in a web cell.
const cellFetch = "/run/junocode-fetch"

// ExecProxy runs argv in a one-off cell with no network but the egress proxy,
// which reaches only the allowed host:port entries.
func (j *junoSandbox) ExecProxy(ctx context.Context, allow []string, argv []string, out *os.File) (int, error) {
	exe := j.env.FetchExe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return 0, err
		}
	}
	return j.transient(ctx, "w", j.proxyOpts(exe, allow), argv, out)
}

func (j *junoSandbox) proxyOpts(exe string, allow []string) []string {
	o := append([]string{"--preset", "agent"}, j.env.rootOpts()...)
	o = append(o, "--env", "HOME=/tmp", "--net", "none", "--bind-ro", exe+":"+cellFetch)
	o = append(o, j.env.cellOpts()...)
	o = append(o, j.env.limitOpts()...)
	o = append(o, j.env.userOpts()...)
	if j.policy != "" {
		o = append(o, "--policy", j.policy)
	}
	for _, a := range allow {
		o = append(o, "--egress-proxy-allow", a)
	}
	return o
}

// siblingSpawner starts a sibling cell under the same policy.
type siblingSpawner struct{ j *junoSandbox }

func (s siblingSpawner) Spawn(ctx context.Context, argv []string, out *os.File) (int, error) {
	return s.j.transient(ctx, "c", s.j.opts(true), argv, out)
}

const cellJuno = "/run/juno/bin/juno"

// slotPool keeps the agent's cell slots as named cells of the sub-broker of
// its cell (delegate = yes), so they can never hold more than it does.
type slotPool struct {
	j    *junoSandbox
	n    int
	disk int64
}

func (p *slotPool) Size() int { return p.n }

// juno runs a juno command in the agent cell and returns its output.
func (p *slotPool) juno(ctx context.Context, args ...string) (string, int, error) {
	f, err := os.CreateTemp("", "pool")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	code, err := p.j.Exec(ctx, append([]string{cellJuno}, args...), f)
	b, _ := os.ReadFile(f.Name())
	return string(b), code, err
}

// slotSpec is the juno run argv of a slot, before its command: a slot
// inherits the root kind of the session cell.
func (p *slotPool) slotSpec(slot string) []string {
	ws := p.j.ws
	args := []string{"run", "-d", "--json", "--name", slot, "--preset", "agent"}
	args = append(args, p.j.env.rootOpts()...)
	pids := int64(64)
	if c := p.j.env.Cfg.CellPids; c > 0 && c < pids {
		pids = c
	}
	args = append(args, "--cwd", ws, "--env", "HOME=/tmp", "--bind-cow", ws+":"+ws, "--landlock-rw", ws,
		"--pids", strconv.FormatInt(pids, 10), "--disk-max", strconv.FormatInt(p.disk, 10))
	if m := p.j.env.Cfg.CellMem; m > 0 {
		args = append(args, "--mem", strconv.FormatInt(m, 10))
	}
	// the build dir is its own layer, mounted after (over) the workspace's
	if b := p.build(); b != "" {
		args = append(args, "--bind-cow", b+":"+b)
	}
	args = append(args, p.j.env.poolOpts()...)
	args = append(args, p.j.env.cellOpts()...)
	args = append(args, p.j.env.userOpts()...)
	return args
}

func (p *slotPool) create(ctx context.Context, slot string) error {
	args := append(p.slotSpec(slot), "--", "sleep", "infinity")
	out, code, err := p.juno(ctx, args...)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("start %s: exit %d: %s", slot, code, strings.TrimSpace(out))
	}
	return nil
}

// build is the absolute build dir when it is set and exists.
func (p *slotPool) build() string {
	r := p.j.env.Cfg.PoolBuild
	if r == "" {
		return ""
	}
	b := filepath.Join(p.j.ws, r)
	if fi, err := os.Stat(b); err != nil || !fi.IsDir() {
		return ""
	}
	return b
}

func (p *slotPool) Exec(ctx context.Context, slot string, create bool, argv []string, out *os.File) (int, error) {
	if create {
		if err := p.create(ctx, slot); err != nil {
			return 0, err
		}
	}
	code, err := p.j.Exec(ctx, append([]string{cellJuno, "exec", slot, "--"}, argv...), out)
	if err != nil {
		if s := err.Error(); strings.Contains(s, "is not running") || strings.Contains(s, "No such file") {
			return code, &agent.SlotDeadError{Slot: slot, Exit: -1, Detail: s}
		}
		return code, err
	}
	if code != 0 {
		// juno exec itself fails when the cell is gone: tell it from a command's exit
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		st, serr := p.Status(sctx, slot)
		if serr != nil {
			st.Exit = -1
		}
		if serr != nil || st.State != "running" {
			return code, &agent.SlotDeadError{Slot: slot, Exit: st.Exit}
		}
	}
	return code, nil
}

func (p *slotPool) Status(ctx context.Context, slot string) (agent.SlotStatus, error) {
	out, code, err := p.juno(ctx, "status", slot)
	if err != nil || code != 0 {
		return agent.SlotStatus{}, fmt.Errorf("status %s: %v %s", slot, err, out)
	}
	st := agent.SlotStatus{State: "unknown", Disk: "?", Exit: -1}
	for _, f := range strings.Fields(out) {
		if v, ok := strings.CutPrefix(f, "state="); ok {
			st.State = v
		} else if v, ok := strings.CutPrefix(f, "disk="); ok {
			st.Disk = v
		} else if v, ok := strings.CutPrefix(f, "exit="); ok {
			if n, e := strconv.Atoi(v); e == nil {
				st.Exit = n
			}
		}
	}
	return st, nil
}

func (p *slotPool) Stop(ctx context.Context, slot string) error {
	out, code, err := p.juno(ctx, "stop", slot)
	if err == nil && code != 0 {
		err = fmt.Errorf("stop: exit %d: %s", code, strings.TrimSpace(out))
	}
	return err
}

func (p *slotPool) Reset(ctx context.Context, slot string) error {
	_, _, err := p.juno(ctx, "rm", "-f", slot)
	return err
}

// Upper finds the slot's overlay upper. The cell is a child of the agent cell,
// started by the host supervisor, so its data dir is <data>/<cell>.<slot>
// with the data root resolved as juno does.
func (p *slotPool) Upper(ctx context.Context, slot string) (agent.Layer, error) {
	root := ""
	switch {
	case os.Getenv("JUNO_DATA_DIR") != "":
		root = os.Getenv("JUNO_DATA_DIR")
	case os.Getenv("XDG_DATA_HOME") != "":
		root = filepath.Join(os.Getenv("XDG_DATA_HOME"), "juno")
	case os.Getenv("HOME") != "":
		root = filepath.Join(os.Getenv("HOME"), ".local/share/juno")
	default:
		return agent.Layer{}, fmt.Errorf("no juno data directory")
	}
	m, _ := filepath.Glob(filepath.Join(root, p.j.cell+"."+slot, "cow", "*", "upper"))
	u, err := workspaceUpper(m, p.build() != "")
	if err != nil {
		return agent.Layer{}, err
	}
	return agent.Layer{Dir: u}, nil
}

// workspaceUpper picks the workspace's layer among the cow uppers, named by
// their mount index: the workspace is mounted first, the build dir second.
func workspaceUpper(m []string, withBuild bool) (string, error) {
	want := 1
	if withBuild {
		want = 2
	}
	if len(m) != want {
		return "", fmt.Errorf("slot layer not found (%d candidates)", len(m))
	}
	idx := func(p string) int {
		n, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
		return n
	}
	sort.Slice(m, func(i, j int) bool { return idx(m[i]) < idx(m[j]) })
	return m[0], nil
}

func (s *Session) killAgent(shutdown bool) error {
	return s.stopAgent(shutdown, "exited")
}

// StopIdle stops the cell of an agent session that has no client, no turn,
// no pending approval and no activity for idle, keeping the record and the
// transcript; the next agent op resumes it. It reports whether it stopped.
func (s *Session) StopIdle(idle time.Duration) bool {
	s.resumeMu.Lock()
	defer s.resumeMu.Unlock()
	if s.agent() == nil || !s.Running() || s.attached.Load() || s.agent().Busy() || len(s.agent().Pending()) > 0 ||
		time.Since(s.activity()) < idle {
		return false
	}
	s.stopAgent(false, "idle")
	// back to the stored shape: the next op rebuilds the agent
	s.touch()
	s.mu.Lock()
	s.ag, s.sb, s.tx = nil, nil, nil
	s.mu.Unlock()
	return true
}

func (s *Session) stopAgent(shutdown bool, state string) error {
	s.mu.Lock()
	s.shutdown = shutdown
	s.meta.State = state
	m := s.meta
	s.mu.Unlock()
	s.agent().Cancel()
	s.agent().Wait()
	s.agent().Close()
	if s.sandbox() != nil {
		s.sandbox().mu.Lock()
		names := append([]string{s.sandbox().cell}, s.sandbox().names...)
		s.sandbox().mu.Unlock()
		for _, n := range names {
			s.sandbox().remove(n)
		}
	}
	s.env.Dirs.SaveMeta(m)
	s.transcript().Add("exit", map[string]any{"state": m.State})
	s.transcript().Close()
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	ev := "session.exited"
	if state == "idle" {
		ev = "session.idle_stopped"
	}
	s.env.emit(m.ID, ev, map[string]any{"status": 0, "state": m.State})
	return nil
}

// startAgentCell starts j's cell with delegation (and returns its slot pool),
// or plain when spawn is sibling or the host cannot delegate.
func startAgentCell(ctx context.Context, env *Env, j *junoSandbox) (agent.Pool, error) {
	if err := checkCellIDMap(ctx, env.Cfg); err != nil {
		return nil, err
	}
	var err error
	var pool agent.Pool
	if env.qemu() {
		if env.Cfg.CellQemuKernel == "" || env.Cfg.CellQemuInitrd == "" {
			return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "cell-backend = qemu needs cell-qemu-kernel and cell-qemu-initrd"}
		}
	} else if env.Cfg.Spawn != "sibling" {
		args := append(j.opts(false), j.sessionOpts()...)
		args = append(args, "--delegate", "--delegate-max-cells", strconv.Itoa(env.Cfg.Pool),
			"--delegate-max-disk", strconv.FormatInt(int64(env.Cfg.Pool)*env.Cfg.PoolDisk, 10))
		err = j.start(ctx, j.cell, args)
		var je *junogo.Error
		if err == nil {
			pool = &slotPool{j: j, n: env.Cfg.Pool, disk: env.Cfg.PoolDisk}
		} else if !errors.As(err, &je) || je.Code != "POLICY_DENIED" {
			j.remove(j.cell) // no delegation here: fall back to siblings
			err = nil
		}
	}
	if pool == nil && err == nil {
		err = j.start(ctx, j.cell, append(j.opts(false), j.sessionOpts()...))
	}
	return pool, err
}

func createAgent(ctx context.Context, env *Env, p CreateParams, cwd, policy string) (*Session, error) {
	approve, err := store.ApproveDefaults(mergeApprove(env.Cfg.Approve, p.Approve))
	if err != nil {
		return nil, &proto.Error{Code: proto.ErrInvalid, Msg: err.Error()}
	}
	id := store.NewID()
	dir := env.Dirs.Session(id)
	if err := store.Private(dir); err != nil {
		return nil, err
	}
	tx, err := env.Dirs.OpenTranscript(id)
	if err != nil {
		return nil, err
	}
	s := &Session{env: env, tx: tx, done: make(chan struct{}), readDone: make(chan struct{}),
		meta: store.Meta{ID: id, Kind: "agent", Cwd: cwd, Policy: policy, Cell: "jc-" + id,
			State: "running", Created: time.Now().Unix()}}
	close(s.readDone)
	var sb agent.Sandbox
	var sp agent.Spawner
	var pool agent.Pool
	if env.NewSandbox != nil {
		sb, sp = env.NewSandbox(id, cwd)
	} else {
		j := &junoSandbox{env: env, cell: s.meta.Cell, ws: cwd, policy: policy}
		s.sb, sb = j, j
		sp = siblingSpawner{j}
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var err error
		pool, err = startAgentCell(sctx, env, j)
		if err != nil {
			j.remove(j.cell)
			tx.Close()
			os.RemoveAll(dir)
			var je *junogo.Error
			if errors.As(err, &je) && je.Code == "POLICY_DENIED" {
				return nil, &proto.Error{Code: proto.ErrPolicy, Msg: je.Msg}
			}
			var pe *proto.Error
			if errors.As(err, &pe) {
				return nil, pe
			}
			return nil, &proto.Error{Code: proto.ErrIO, Msg: err.Error()}
		}
	}
	wc := agent.WebConfig{Off: env.Cfg.Web == "off", Crawl: env.Cfg.WebCrawl == "ask", Allow: env.Cfg.WebAllow}
	if j, ok := sb.(*junoSandbox); ok {
		wc.Fetch = &web.Fetcher{Run: j.ExecProxy, Exe: cellFetch}
		if env.FetchHook != nil {
			env.FetchHook(wc.Fetch)
		}
	} else if env.NewWeb != nil {
		wc.Fetch = env.NewWeb()
	}
	wc.Search = web.NewSearcher(env.Cfg.WebSearch, wc.Fetch, env.SearchSend)
	s.ag = agent.New(agent.Config{Web: wc, CoreTools: env.Cfg.Tools != "all",
		Workspace: cwd, SessionsDir: env.Dirs.Sessions(), CheckpointDir: filepath.Join(dir, "checkpoints"),
		Prov: env.Prov, Model: env.Cfg.StartModel(), SB: sb, Spawner: sp, Pool: pool, BuildDir: env.Cfg.PoolBuild, PoolBase: env.Cfg.PoolBase, Tx: tx,
		Emit:    func(ev string, d map[string]any) { env.emitAgent(id, ev, d) },
		Approve: approve, ApproveAlways: env.Cfg.ApproveAlways, MaxSteps: env.Cfg.MaxSteps, TokenBudget: env.Cfg.TokenBudget,
		ContextWindow: env.Cfg.Window(env.Cfg.StartModel()), ContextReserve: env.Cfg.ContextReserve, SessionID: id,
	})
	if err := env.Dirs.SaveMeta(s.meta); err != nil {
		s.killAgent(false)
		return nil, err
	}
	tx.Add("created", map[string]any{"cwd": cwd, "cell": s.meta.Cell, "policy": policy, "kind": "agent", "approve": approve})
	env.emit(id, "session.created", nil)
	return s, nil
}

func mergeApprove(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// Ready reports whether the agent exists (a stored session resumes lazily).
func (s *Session) Ready() bool { return s.agent() != nil }

// needAgent checks the session; a stored agent session is resumed first.
func (s *Session) needAgent() error {
	if s.agent() == nil {
		if err := s.resume(context.Background()); err != nil {
			return err
		}
	}
	if !s.Running() {
		return &proto.Error{Code: proto.ErrNotRunning, Msg: "session is not running"}
	}
	return nil
}

// Send starts an agent turn.
func (s *Session) Send(text string) error {
	s.touch()
	if err := s.needAgent(); err != nil {
		return err
	}
	if err := s.agent().Send(text); err != nil {
		return &proto.Error{Code: proto.ErrBusy, Msg: err.Error()}
	}
	return nil
}

// Compact summarizes the conversation now.
func (s *Session) Compact() error {
	if err := s.needAgent(); err != nil {
		return err
	}
	if err := s.agent().Compact(); err != nil {
		return &proto.Error{Code: proto.ErrBusy, Msg: err.Error()}
	}
	return nil
}

// Cancel stops the running turn.
func (s *Session) Cancel() error {
	if err := s.needAgent(); err != nil {
		return err
	}
	s.agent().Cancel()
	return nil
}

// Answer resolves a pending approval; class and summary name the action
// (empty: whatever is pending).
func (s *Session) Answer(id, decision, class, summary string) error {
	s.touch()
	if err := s.needAgent(); err != nil {
		return err
	}
	if err := s.agent().Answer(id, decision, class, summary); err != nil {
		return &proto.Error{Code: proto.ErrInvalid, Msg: err.Error()}
	}
	return nil
}

// Wait blocks until the running turn has ended (tests).
func (s *Session) Wait() {
	if s.agent() != nil {
		s.agent().Wait()
	}
}

// LastOutput is the full output of the last tool the model ran (agent
// sessions only): its id, its name and up to 256 KiB of output.
func (s *Session) LastOutput() (string, string, string, error) {
	if s.agent() == nil {
		if err := s.resume(context.Background()); err != nil {
			return "", "", "", err
		}
	}
	id, name, out := s.agent().LastOutput()
	return id, name, out, nil
}

// Records returns the transcript records with seq > since (last 1000).
func (s *Session) Records(since int64) ([]json.RawMessage, error) {
	f, err := os.Open(filepath.Join(s.env.Dirs.Session(s.meta.ID), "transcript.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []json.RawMessage
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var h struct{ Seq int64 }
		if json.Unmarshal(sc.Bytes(), &h) != nil || h.Seq <= since {
			continue
		}
		out = append(out, append(json.RawMessage(nil), sc.Bytes()...))
	}
	size := 0
	for i := len(out) - 1; i >= 0; i-- {
		size += len(out[i]) + 1
		if size > 700<<10 || len(out)-i > 1000 {
			out = out[i+1:]
			break
		}
	}
	return out, sc.Err()
}

// emitAgent publishes an agent event. Reasoning is always in the transcript;
// the event carries its text only with show-reasoning = full, and not at all
// with off.
func (e *Env) emitAgent(id, ev string, d map[string]any) {
	if ev == "reasoning" || ev == "thinking" {
		switch e.Cfg.ShowReasoning {
		case "off":
			return
		case "full":
		default:
			if t, ok := d["text"].(string); ok {
				c := map[string]any{"bytes": len(t)}
				for k, v := range d {
					if k != "text" {
						c[k] = v
					}
				}
				d = c
			}
		}
	}
	e.emit(id, "agent."+ev, d)
}
