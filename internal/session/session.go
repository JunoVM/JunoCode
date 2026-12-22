// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package session runs shell sessions: bash in a juno cell on a pty that the
// daemon owns, so the session outlives any front-end.
package session

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/shell"
	"github.com/JunoVM/junocode/internal/store"
	"github.com/JunoVM/junocode/internal/web"
)

// ContextLines is how much scrollback goes to the model with a question.
const ContextLines = 40

const (
	rcInCell    = "/run/jc-rc"
	replayBytes = 8 << 10
	writeLimit  = 5 * time.Second
)

// Env is what sessions share.
type Env struct {
	Dirs store.Dirs
	Cfg  store.Config
	Juno *junogo.Juno
	Prov provider.Provider
	// Emit publishes an event about a session.
	Emit func(sid, event string, data map[string]any)
	// Secrets is the host secret directory, hidden in every cell.
	Secrets string
	// SearchSend maps a keyed web_search backend (brave, tavily) to its
	// egress-route sender; the daemon builds it when the key file exists.
	SearchSend map[string]web.Send
	// NewSandbox replaces the juno sandbox of agent sessions (tests).
	NewSandbox func(id, cwd string) (agent.Sandbox, agent.Spawner)
	// FetchExe is the binary the fetch cell runs (default: this one); FetchHook
	// may adjust the fetcher. Both are for tests.
	FetchExe  string
	FetchHook func(*web.Fetcher)
	// NewWeb supplies the web_fetch backend when NewSandbox is set (tests).
	NewWeb func() *web.Fetcher
}

// cellOpts are the options every cell gets: the memory fallback the config
// allows (none fails closed) and the mask over the secret directory.
func (e *Env) cellOpts() []string {
	var o []string
	if e.Cfg.MemFallback == "rlimit" {
		o = append(o, "--mem-fallback", "rlimit")
	}
	if e.Secrets != "" {
		if p, err := filepath.EvalSymlinks(e.Secrets); err == nil {
			o = append(o, "--mask-opt", p)
		}
	}
	return append(o, e.nexusOpts()...)
}

// nexusDevs are the nodes libroot2 opens at startup.
var nexusDevs = []string{"/dev/nexus", "/dev/nexus_area", "/dev/nexus_node_monitor"}

// nexusOpts gives a cell the nexus IPC devices: they are shown with --dev host
// and opened to the cell's landlock one by one (the preset's landlock denies
// them otherwise). The host group stays in the cell's credentials, so DAC
// (root:nexus 0660) applies as on the host. Nothing else under /dev opens.
func (e *Env) nexusOpts() []string {
	if e.Cfg.CellNexus != "auto" || e.qemu() {
		return nil
	}
	for _, d := range nexusDevs {
		if _, err := os.Stat(d); err != nil {
			return nil
		}
	}
	o := []string{"--dev", "host"}
	for _, d := range nexusDevs {
		o = append(o, "--landlock-rw", d)
	}
	return o
}

func (e *Env) limitOpts() []string { return LimitOpts(e.Cfg) }

// LimitOpts caps a cell at cell-mem, cell-disk-max and cell-pids.
func LimitOpts(c store.Config) []string {
	var o []string
	for _, l := range []struct {
		opt string
		v   int64
	}{{"--mem", c.CellMem}, {"--disk-max", c.CellDisk}, {"--pids", c.CellPids}} {
		if l.v > 0 {
			o = append(o, l.opt, strconv.FormatInt(l.v, 10))
		}
	}
	return o
}

// qemu reports whether agent cells boot on juno's qemu backend.
func (e *Env) qemu() bool { return e.Cfg.CellBackend == "qemu" }

// ccacheDir is the shared compiler cache, created private.
func ccacheDir() (string, error) {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		h := os.Getenv("HOME")
		if h == "" {
			return "", fmt.Errorf("no cache directory")
		}
		base = filepath.Join(h, ".cache")
	}
	d := filepath.Join(base, "junocode", "ccache")
	if strings.ContainsAny(d, ":,") {
		return "", fmt.Errorf("cache path %q has a : or ,", d)
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	return d, nil
}

// poolOpts are the options of the pool-* settings. The agent cell binds the
// cache first: a delegated child may only bind below the parent's binds.
func (e *Env) poolOpts() []string {
	var o []string
	if e.Cfg.PoolCcache {
		if d, err := ccacheDir(); err == nil {
			o = append(o, "--bind", d+":"+d, "--landlock-rw", d, "--env", "CCACHE_DIR="+d)
		}
	}
	if j := e.Cfg.PoolJobs; j > 0 {
		o = append(o, "--env", "MAKEFLAGS=-j"+strconv.Itoa(j), "--env", "CMAKE_BUILD_PARALLEL_LEVEL="+strconv.Itoa(j))
	}
	return o
}

// userOpts runs a cell as the configured unprivileged user; "root" keeps root.
func (e *Env) userOpts() []string {
	if u := e.Cfg.CellUser; u != "" && u != "root" {
		return []string{"--user", u}
	}
	return nil
}

// rootOpts is the root of agent cells: host-ro (default), overlay or the
// configured image. Slots and child cells inherit it.
func (e *Env) rootOpts() []string {
	if e.Cfg.CellImage != "" {
		return []string{"--root", "image:" + e.Cfg.CellImage}
	}
	r := e.Cfg.CellRoot
	if r == "" {
		r = "host-ro"
	}
	if r == "overlay" {
		// the host root is the lower layer; mounts under it (/home, ...) are
		// not part of the layer and appear only through the cell's binds
		return []string{"--root", "overlay", "--layer", "/"}
	}
	return []string{"--root", r}
}

// idmapOpts is the idmap of the session cell; nil when unset, so juno's own
// default applies.
func (e *Env) idmapOpts() []string {
	if e.Cfg.CellIDMap == "" {
		return nil
	}
	return []string{"--idmap", e.Cfg.CellIDMap}
}

// egressOpts maps cell-egress to juno's egress proxy allowlist.
func (e *Env) egressOpts() []string {
	var o []string
	for _, a := range e.Cfg.CellEgress {
		o = append(o, "--egress-proxy-allow", a)
	}
	return o
}

func (e *Env) emit(sid, ev string, data map[string]any) {
	if e.Emit != nil {
		e.Emit(sid, ev, data)
	}
}

// CreateParams is session.create.
type CreateParams struct {
	Kind       string
	Cwd        string
	Policy     string
	Approve    map[string]string
	Env        map[string]string
	Rows, Cols int
}

// Session is one shell session.
type Session struct {
	env *Env
	ag  *agent.Agent
	sb  *junoSandbox

	mu        sync.Mutex
	meta      store.Meta
	chat      bool
	shutdown  bool
	abandoned bool
	cancel    context.CancelFunc

	tr     *shell.Tracker
	tx     *store.Transcript
	master *os.File
	tty    *junogo.TTY

	// resumeMu serializes the one-shot agent rebuild of a stored session;
	// resumeFailed stops a second attempt (the record says what happened).
	resumeMu     sync.Mutex
	resumeFailed bool

	outMu    sync.Mutex // orders output; guards att
	att      *net.UnixConn
	attached atomic.Bool
	lastAct  atomic.Int64 // unix seconds of the last client-driven activity

	readDone chan struct{}
	done     chan struct{}
}

var (
	termRe = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	langRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
)

// Create starts a new shell session.
func Create(ctx context.Context, env *Env, p CreateParams) (*Session, error) {
	if p.Kind != "shell" && p.Kind != "agent" {
		return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "kind must be \"shell\" or \"agent\""}
	}
	cwd := filepath.Clean(p.Cwd)
	if !filepath.IsAbs(cwd) || strings.ContainsAny(cwd, ":\x00\n,") {
		return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "cwd must be an absolute path without ':' or ','"}
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "cwd is not a directory"}
	}
	policy := p.Policy
	if policy == "" {
		policy = env.Cfg.DefaultPolicy
	}
	if policy != "" {
		if !filepath.IsAbs(policy) {
			return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "policy must be an absolute path"}
		}
		if _, err := os.Stat(policy); err != nil {
			return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "policy: " + err.Error()}
		}
	}

	if p.Kind == "agent" {
		return createAgent(ctx, env, p, cwd, policy)
	}
	id := store.NewID()
	dir := env.Dirs.Session(id)
	if err := store.Private(dir); err != nil {
		return nil, err
	}
	rc := filepath.Join(dir, "bashrc")
	if err := os.WriteFile(rc, []byte(shell.RC), 0o600); err != nil {
		return nil, err
	}
	s := &Session{
		env:      env,
		tr:       shell.NewTracker(env.Cfg.ScrollbackLines),
		readDone: make(chan struct{}),
		done:     make(chan struct{}),
		meta: store.Meta{ID: id, Kind: "shell", Cwd: cwd, Policy: policy, Cell: "jc-" + id,
			State: "running", Created: time.Now().Unix()},
	}
	tx, err := env.Dirs.OpenTranscript(id)
	if err != nil {
		return nil, err
	}
	s.tx = tx

	opts := append([]string{"--preset", "agent", "--root", "host-ro",
		"--bind", cwd + ":" + cwd, "--landlock-rw", cwd, "--cwd", cwd,
		"--env", "HOME=/tmp", "--bind-ro", rc + ":" + rcInCell}, env.cellOpts()...)
	opts = append(opts, env.limitOpts()...)
	term := p.Env["TERM"]
	if !termRe.MatchString(term) {
		term = "xterm-256color"
	}
	opts = append(opts, "--env", "TERM="+term)
	if v := p.Env["COLORTERM"]; termRe.MatchString(v) {
		opts = append(opts, "--env", "COLORTERM="+v)
	}
	if v := p.Env["LANG"]; langRe.MatchString(v) {
		opts = append(opts, "--env", "LANG="+v)
	}
	if policy != "" {
		opts = append(opts, "--policy", policy)
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := env.Juno.Start(sctx, junogo.Spec{Name: s.meta.Cell, Options: opts,
		Command: []string{"sleep", "infinity"}}); err != nil {
		s.abort()
		var je *junogo.Error
		if errors.As(err, &je) && je.Code == "POLICY_DENIED" {
			return nil, &proto.Error{Code: proto.ErrPolicy, Msg: je.Msg}
		}
		return nil, &proto.Error{Code: proto.ErrIO, Msg: err.Error()}
	}
	cl, err := junogo.Dial(s.meta.Cell)
	if err != nil {
		s.abort()
		return nil, &proto.Error{Code: proto.ErrIO, Msg: err.Error()}
	}
	tty, err := cl.ExecTTY(context.Background(), []string{"bash", "--rcfile", rcInCell, "-i"})
	if err != nil {
		s.abort()
		return nil, &proto.Error{Code: proto.ErrIO, Msg: err.Error()}
	}
	m, err := pollable(tty.Master)
	if err != nil {
		tty.Close()
		s.abort()
		return nil, &proto.Error{Code: proto.ErrIO, Msg: err.Error()}
	}
	s.tty, s.master = tty, m
	rows, cols := p.Rows, p.Cols
	if rows <= 0 || cols <= 0 {
		rows, cols = 24, 80
	}
	s.setSize(rows, cols)
	if err := env.Dirs.SaveMeta(s.meta); err != nil {
		tty.Close()
		s.abort()
		return nil, err
	}
	s.transcript().Add("created", map[string]any{"cwd": cwd, "cell": s.meta.Cell, "policy": policy})
	go s.readLoop()
	go s.wait()
	env.emit(id, "session.created", nil)
	return s, nil
}

// abort removes what a failed Create left behind.
func (s *Session) abort() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.env.Juno.Remove(ctx, s.meta.Cell, true)
	s.transcript().Close()
	os.RemoveAll(s.env.Dirs.Session(s.meta.ID))
}

// pollable re-opens the master non-blocking so a Close interrupts a Read.
func pollable(f *os.File) (*os.File, error) {
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	if err := syscall.SetNonblock(fd, true); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "pty-master"), nil
}

// Load returns the record of a session no process belongs to. A record that
// says "running" is marked exited: its shell went with the previous daemon.
// An agent session is resumed lazily: its agent is rebuilt from the
// transcript (and its cell started again) on the first agent op or attach.
func Load(env *Env, m store.Meta) *Session {
	s := &Session{env: env, meta: m, done: make(chan struct{}), readDone: make(chan struct{})}
	close(s.done)
	close(s.readDone)
	if fi, err := os.Stat(filepath.Join(env.Dirs.Session(m.ID), "transcript.jsonl")); err == nil {
		s.lastAct.Store(fi.ModTime().Unix())
	}
	if m.State == "running" {
		s.meta.State = "exited"
		env.Dirs.SaveMeta(s.meta)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		env.Juno.Remove(ctx, m.Cell, true)
		cancel()
		if tx, err := env.Dirs.OpenTranscript(m.ID); err == nil {
			tx.Add("dead", map[string]any{"reason": "daemon restarted"})
			tx.Close()
		}
	}
	if m.Kind != "agent" {
		// a shell cannot be brought back: attach and the shell ops keep
		// their clear "session is not running" errors
		s.resumeFailed = true
	}
	return s
}

// resume prepares an agent session loaded from the store: it rebuilds the
// agent from the transcript and starts the cell again, once per daemon.
func (s *Session) resume(ctx context.Context) error {
	return s.ResumeRebuild(ctx, s.env)
}

// touch records client activity now.
func (s *Session) touch() { s.lastAct.Store(time.Now().Unix()) }

// activity is the later of the last client action and the last transcript
// record (tool results and replies count as activity).
func (s *Session) activity() time.Time {
	t := time.Unix(s.lastAct.Load(), 0)
	tx := s.transcript()
	if tx != nil && tx.Last().After(t) {
		t = tx.Last()
	}
	return t
}

func (s *Session) ID() string { return s.meta.ID }

// Running reports whether the shell is alive.
func (s *Session) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.meta.State == "running"
}

// Info is the protocol description of the session.
func (s *Session) Info() proto.Info {
	s.mu.Lock()
	m, chat, ag := s.meta, s.chat, s.ag
	s.mu.Unlock()
	in := proto.Info{ID: m.ID, Kind: m.Kind, State: m.State, Cwd: m.Cwd, Dir: m.Cwd, Chat: chat,
		Attached: s.attached.Load(), Created: m.Created, LastActive: s.activity().Unix(), Cell: m.Cell, Status: m.Status}
	if ag != nil {
		in.Busy = ag.Busy()
		in.Model, in.CtxWin, in.Cells, in.MaxCells = ag.Limits()
		in.Elides, in.Compacts, in.Stalls = ag.ContextEvents()
		for k, u := range ag.Usage() {
			if in.Usage == nil {
				in.Usage = map[string]proto.ModelUsage{}
			}
			in.Usage[k] = proto.ModelUsage{Prompt: u.Prompt, Completion: u.Completion, Cached: u.Cached,
				CacheCreation: u.CacheCreation, Reasoning: u.Reasoning}
		}
		in.Project = ag.ProjectInstructions()
		for _, k := range ag.Skills() {
			in.Skills = append(in.Skills, k.Name+": "+k.Desc)
		}
		for _, p := range ag.Pending() {
			in.Pending = append(in.Pending, proto.PendingInfo{ID: p.ID, Class: p.Class, Tool: p.Tool, Summary: p.Summary})
		}
	}
	// a resumed agent session keeps the model of its record until the agent
	// is rebuilt
	if ag == nil && s.meta.Kind == "agent" {
		in.Model = s.modelSpec()
	}
	if s.tr != nil && m.State == "running" {
		st := s.tr.State()
		in.Prompt, in.Exit, in.Alt = st.Prompt.String(), st.Exit, st.Alt
		if st.Cwd != "" {
			in.Dir = st.Cwd
		}
	}
	return in
}

// Scrollback returns the last n lines of captured text.
func (s *Session) Scrollback(n int) []string {
	if s.tr == nil {
		return nil
	}
	return s.tr.Tail(n)
}

func (s *Session) readLoop() {
	defer close(s.readDone)
	buf := make([]byte, 32<<10)
	for {
		n, err := s.master.Read(buf)
		if n > 0 {
			s.outMu.Lock()
			marks := s.tr.Feed(buf[:n])
			s.writeLocked(buf[:n])
			s.outMu.Unlock()
			s.marks(marks)
		}
		if err != nil {
			return
		}
	}
}

func (s *Session) marks(ms []shell.Mark) {
	for _, m := range ms {
		data := map[string]any{"mark": string(m.Kind)}
		if m.Kind == 'D' {
			data["exit"] = m.Exit
			s.transcript().Add("command", map[string]any{"exit": m.Exit, "cwd": s.tr.State().Cwd})
		}
		s.env.emit(s.meta.ID, "prompt", data)
	}
}

// writeLocked writes to the attached client (outMu held); a client that does
// not read for writeLimit is dropped so the shell never stalls on it.
func (s *Session) writeLocked(b []byte) {
	if s.att == nil {
		return
	}
	s.att.SetWriteDeadline(time.Now().Add(writeLimit))
	if _, err := s.att.Write(b); err != nil {
		s.dropLocked(s.att)
	}
}

func (s *Session) clientWrite(b []byte) {
	s.outMu.Lock()
	s.writeLocked(b)
	s.outMu.Unlock()
}

func (s *Session) dropLocked(a *net.UnixConn) {
	if s.att != a {
		return
	}
	a.Close()
	s.att = nil
	s.attached.Store(false)
	s.transcript().Add("detach", nil)
	s.env.emit(s.meta.ID, "session.detached", nil)
}

func (s *Session) wait() {
	st, _ := s.tty.Wait()
	s.mu.Lock()
	gone := s.abandoned
	s.mu.Unlock()
	if gone {
		return
	}
	<-orTimeout(s.readDone, 2*time.Second)
	s.tty.Close()
	s.master.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	s.env.Juno.Remove(ctx, s.meta.Cell, true)
	cancel()
	s.mu.Lock()
	s.meta.State = "exited"
	s.meta.Status = int(st)
	m := s.meta
	cancelAsk := s.cancel
	s.mu.Unlock()
	if cancelAsk != nil {
		cancelAsk()
	}
	s.env.Dirs.SaveMeta(m)
	s.transcript().Add("exit", map[string]any{"status": int(st), "state": m.State})
	s.outMu.Lock()
	if s.att != nil {
		s.dropLocked(s.att)
	}
	s.outMu.Unlock()
	s.transcript().Close()
	close(s.done)
	s.env.emit(m.ID, "session.exited", map[string]any{"status": int(st), "state": m.State})
}

func orTimeout(c <-chan struct{}, d time.Duration) <-chan struct{} {
	out := make(chan struct{})
	go func() {
		select {
		case <-c:
		case <-time.After(d):
		}
		close(out)
	}()
	return out
}

// Kill ends the shell and its cell and waits for the record to settle. With
// shutdown the record becomes "exited" (the daemon is going away).
func (s *Session) Kill(shutdown bool) error {
	if !s.Running() {
		return nil
	}
	if s.agent() != nil {
		return s.killAgent(shutdown)
	}
	s.mu.Lock()
	s.shutdown = shutdown
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var je *junogo.Error
	if err := s.env.Juno.Remove(ctx, s.meta.Cell, true); err != nil && !(errors.As(err, &je) && je.Code == "ENOENT") {
		return err
	}
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		return errors.New("session: shell did not exit")
	}
	return nil
}

// Abandon drops the process side without touching the cell or the record, as
// a crash would. For tests.
func (s *Session) Abandon() {
	s.mu.Lock()
	s.abandoned = true
	s.mu.Unlock()
	if s.master != nil {
		s.master.Close()
	}
}

func (s *Session) setSize(rows, cols int) error {
	ws := struct{ r, c, x, y uint16 }{uint16(rows), uint16(cols), 0, 0}
	rc, err := s.master.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// Resize sets the pty size.
func (s *Session) Resize(rows, cols int) error {
	if !s.Running() {
		return &proto.Error{Code: proto.ErrNotRunning, Msg: "session is not running"}
	}
	if rows <= 0 || cols <= 0 || rows > 1000 || cols > 1000 {
		return &proto.Error{Code: proto.ErrInvalid, Msg: "bad size"}
	}
	return s.setSize(rows, cols)
}

// Attach connects a front-end: the returned file is one end of a socketpair
// that carries the shell's bytes both ways. A previous attachment is closed.
// The recent output is replayed first.
func (s *Session) Attach(rows, cols int) (*os.File, error) {
	if !s.Running() {
		return nil, &proto.Error{Code: proto.ErrNotRunning, Msg: "session is not running"}
	}
	if s.meta.Kind == "agent" || s.tr == nil {
		// an agent session has no terminal to attach to; the chat
		// (junocode ID) talks to it through the agent ops
		return nil, &proto.Error{Code: proto.ErrInvalid, Msg: "an agent session has no terminal: use junocode " + s.meta.ID}
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	mine := os.NewFile(uintptr(fds[0]), "att")
	theirs := os.NewFile(uintptr(fds[1]), "att-peer")
	nc, err := net.FileConn(mine)
	mine.Close()
	if err != nil {
		theirs.Close()
		return nil, err
	}
	uc := nc.(*net.UnixConn)
	if rows > 0 && cols > 0 {
		s.Resize(rows, cols)
	}

	s.touch()
	s.outMu.Lock()
	if s.att != nil {
		s.dropLocked(s.att)
	}
	s.att = uc
	s.attached.Store(true)
	st := s.tr.State()
	if st.Alt {
		uc.SetWriteDeadline(time.Now().Add(writeLimit))
		uc.Write([]byte("\x1b[?1049h"))
	} else if raw := s.tr.RawTail(); len(raw) > 0 {
		if len(raw) > replayBytes {
			raw = raw[len(raw)-replayBytes:]
			if i := indexByte(raw, '\n'); i >= 0 {
				raw = raw[i+1:]
			}
		}
		uc.SetWriteDeadline(time.Now().Add(writeLimit))
		uc.Write(append([]byte("\x1b[0m"), raw...))
	}
	s.outMu.Unlock()
	if st.Alt && rows > 0 && cols > 0 {
		s.setSize(rows, cols+1) // make the program repaint
		s.setSize(rows, cols)
	}
	s.transcript().Add("attach", nil)
	s.env.emit(s.meta.ID, "session.attached", nil)
	go s.inputLoop(uc)
	return theirs, nil
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func (s *Session) inputLoop(c *net.UnixConn) {
	buf := make([]byte, 16<<10)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			s.handleInput(buf[:n])
		}
		if err != nil {
			s.outMu.Lock()
			s.dropLocked(c)
			s.outMu.Unlock()
			return
		}
	}
}

// Detach closes the current attachment; the shell keeps running.
func (s *Session) Detach() {
	s.touch()
	s.outMu.Lock()
	if s.att != nil {
		s.dropLocked(s.att)
	}
	s.outMu.Unlock()
}

// SetChat sets or, with nil, toggles chat mode and tells the user.
func (s *Session) SetChat(on *bool) bool {
	s.mu.Lock()
	if on == nil {
		s.chat = !s.chat
	} else {
		s.chat = *on
	}
	c := s.chat
	s.mu.Unlock()
	msg := "chat mode off"
	if c {
		msg = "chat mode on: lines typed at an empty prompt go to the model (Ctrl-] ? to leave)"
	}
	s.clientWrite([]byte("\r\n\x1b[2m[" + msg + "]\x1b[0m\r\n"))
	if s.tr != nil && s.Running() {
		if st := s.tr.State(); st.Prompt == shell.PromptInput {
			s.master.Write([]byte(shell.RedrawKeys))
		}
	}
	s.env.emit(s.meta.ID, "session.chat", map[string]any{"on": c})
	return c
}

func (s *Session) chatOn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chat
}

func (s *Session) handleInput(p []byte) {
	if !s.Running() {
		return
	}
	o := s.tr.Input(p, s.chatOn())
	if len(o.Forward) > 0 {
		s.master.Write(o.Forward)
	}
	if len(o.Echo) > 0 {
		s.clientWrite(o.Echo)
	}
	if o.Redraw {
		s.master.Write([]byte(shell.RedrawKeys))
	}
	if o.Cancel {
		s.mu.Lock()
		c := s.cancel
		s.mu.Unlock()
		if c != nil {
			c()
		}
	}
	for _, q := range o.Asks {
		go s.interceptAsk(q)
	}
}

// Reply is the outcome of Ask.
type Reply struct {
	Text    string
	Command string
}

const systemPrompt = "You help a user working in a bash shell inside a sandboxed cell. " +
	"Answer briefly. When one shell command answers the question, call " + provider.ProposeCommand +
	"; the user reviews and edits it and it is never run for them."

// Ask sends a question with the shell context to the provider; emit gets the
// chunks as they arrive.
func (s *Session) Ask(ctx context.Context, text string, emit func(provider.Chunk)) (Reply, error) {
	var lines []string
	var st shell.State
	if s.tr != nil {
		lines, st = s.tr.Tail(ContextLines), s.tr.State()
	}
	cwd := st.Cwd
	if cwd == "" {
		cwd = s.meta.Cwd
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cwd: %s\nlast exit code: %d\nrecent terminal output:\n%s\n\nquestion: %s",
		cwd, st.Exit, strings.Join(lines, "\n"), text)
	req := provider.Request{
		Model:    s.modelSpec(),
		Messages: []provider.Message{{Role: "system", Content: systemPrompt}, {Role: "user", Content: b.String()}},
		Tools:    []provider.Tool{provider.ProposeTool},
		Session:  s.meta.ID,
	}
	tx := s.transcript()
	if tx == nil {
		if t, err := s.env.Dirs.OpenTranscript(s.meta.ID); err == nil {
			defer t.Close()
			tx = t
		}
	}
	if tx != nil {
		tx.Add("ask", map[string]any{"text": text, "cwd": cwd, "exit": st.Exit, "lines": lines})
	}
	ch, err := s.env.Prov.Stream(ctx, req)
	if err != nil {
		return Reply{}, err
	}
	var r Reply
	var calls []provider.ToolCall
	var ferr error
	for c := range ch {
		if c.Err != nil {
			ferr = c.Err
			continue
		}
		if c.Restart {
			r.Text, calls = "", nil
			if emit != nil {
				emit(c)
			}
			continue
		}
		r.Text += c.Delta
		if c.ToolCall != nil {
			calls = append(calls, *c.ToolCall)
		}
		if emit != nil {
			emit(c)
		}
	}
	if ferr == nil {
		ferr = ctx.Err()
	}
	r.Command = provider.Command(calls)
	if tx != nil {
		f := map[string]any{"text": r.Text, "command": r.Command}
		if ferr != nil {
			f["error"] = ferr.Error()
		}
		tx.Add("reply", f)
	}
	return r, ferr
}

func sanitizeCommand(c string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, c))
}

// interceptAsk answers a question typed at the prompt: the reply is printed
// in a distinct style and a proposed command is typed, not run, at the prompt.
func (s *Session) interceptAsk(q string) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.tr.AskDone()
	}()
	s.clientWrite([]byte("\r\n\x1b[36m"))
	rep, err := s.Ask(ctx, q, func(c provider.Chunk) {
		if c.Restart {
			s.clientWrite([]byte("\x1b[0m\r\n\x1b[2m[" + sanitizeCommand(c.Note) + "]\x1b[0m\r\n\x1b[36m"))
		}
		if c.Delta != "" {
			s.clientWrite([]byte(strings.ReplaceAll(strings.ReplaceAll(c.Delta, "\r\n", "\n"), "\n", "\r\n")))
		}
	})
	s.clientWrite([]byte("\x1b[0m\r\n"))
	if err != nil {
		s.clientWrite([]byte("\x1b[31m[ask failed: " + sanitizeCommand(err.Error()) + "]\x1b[0m\r\n"))
	}
	s.env.emit(s.meta.ID, "ask.done", map[string]any{"text": rep.Text, "command": rep.Command})
	if !s.Running() {
		return
	}
	s.master.Write([]byte(shell.RedrawKeys))
	if cmd := sanitizeCommand(rep.Command); cmd != "" && err == nil {
		s.tr.MarkDirty()
		s.master.Write([]byte(cmd))
	}
}

// modelSpec is the session's model: the one set with SetModel, else the config's.
func (s *Session) modelSpec() string {
	s.mu.Lock()
	m := s.meta.Model
	s.mu.Unlock()
	if m == "" {
		m = s.env.Cfg.StartModel()
	}
	return m
}

// SetModel switches the model of the session; an agent keeps its history.
func (s *Session) SetModel(spec string) error {
	if v, ok := s.env.Prov.(provider.Validator); ok {
		if err := v.Validate(spec); err != nil {
			return &proto.Error{Code: proto.ErrInvalid, Msg: err.Error()}
		}
	} else if spec == "" {
		return &proto.Error{Code: proto.ErrInvalid, Msg: "empty model"}
	}
	s.mu.Lock()
	if s.meta.State != "running" {
		s.mu.Unlock()
		return &proto.Error{Code: proto.ErrNotRunning, Msg: "session is not running"}
	}
	s.meta.Model = spec
	m := s.meta
	s.mu.Unlock()
	if s.agent() != nil {
		s.agent().SetModel(spec)
		s.agent().SetWindow(s.env.Cfg.Window(spec))
	}
	if err := s.env.Dirs.SaveMeta(m); err != nil {
		return &proto.Error{Code: proto.ErrIO, Msg: err.Error()}
	}
	s.env.emit(m.ID, "session.model", map[string]any{"model": spec})
	return nil
}

// agent, sandbox and transcript read the resume-swapped fields under s.mu.
func (s *Session) agent() *agent.Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ag
}

func (s *Session) sandbox() *junoSandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sb
}

func (s *Session) transcript() *store.Transcript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tx
}
