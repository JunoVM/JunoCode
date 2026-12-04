// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package daemon serves the junocode protocol on a per-user unix socket.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/session"
	"github.com/JunoVM/junocode/internal/store"
)

// Server is the daemon.
type Server struct {
	dirs store.Dirs
	env  *session.Env
	reg  *provider.Registry
	// searchRoutes are the egress routes of the keyed web_search backends.
	searchRoutes []*provider.Route
	ln           *net.UnixListener
	lock         *os.File
	// IdleExit, when > 0, ends the daemon after that long with no clients
	// and no running sessions.
	IdleExit time.Duration

	// SessionIdleStop, when > 0, stops the cell of agent sessions idle that
	// long (see session.StopIdle).
	SessionIdleStop time.Duration
	// Build is the id sent in the hello reply.
	Build string
	bus   *bus
	// AllowUID is the only peer uid served; New sets it to our own.
	AllowUID uint32

	mu       sync.Mutex
	sessions map[string]*session.Session
	conns    map[*net.UnixConn]struct{}
	closed   bool
	wg       sync.WaitGroup
	ctx      context.Context
	stop     context.CancelFunc
	// closeOnce runs the shutdown once and done closes when it is over, so
	// every Close caller waits for the cells to be gone before the process
	// may exit.
	closeOnce sync.Once
	done      chan struct{}
}

// New loads the session records (a record left "running" by a previous
// daemon becomes "exited") and prepares the server; Listen binds the socket.
func New(dirs store.Dirs, cfg store.Config) (*Server, error) {
	if err := store.Private(dirs.Sessions()); err != nil {
		return nil, err
	}
	secrets := dirs.Secrets(cfg)
	// under a sub-broker the secrets stay on the host, outside the cell
	if err := store.Private(secrets); err != nil && os.Getenv("JUNO_BROKER") == "" {
		return nil, err
	}
	jn := &junogo.Juno{Bin: cfg.JunoBin}
	if cfg.CellBackend == "qemu" {
		// configuring the qemu backend is the opt-in juno's boot guard asks for
		jn.Env = append(os.Environ(), "JUNO_QEMU_BOOT=1")
	}
	profiles, err := cfg.ResolvedProfiles()
	if err != nil {
		return nil, err
	}
	var mock provider.Provider
	if d := profiles["default"]; d.Type == "mock" {
		if mock, err = provider.New(d.MockSpec); err != nil {
			return nil, err
		}
	}
	reg := provider.NewRegistry(profiles, cfg.StartModel())
	reg.Mock, reg.SessionHeader, reg.MaxTokens, reg.CacheTTL = mock, cfg.SessionHeader, cfg.MaxTokens, cfg.CacheTTL
	reg.Thinking, reg.Effort = cfg.Thinking, cfg.Effort
	if cfg.ProviderTimeout > 0 {
		reg.Timeout = time.Duration(cfg.ProviderTimeout) * time.Second
	}
	reg.NewRoute = func(p store.Profile) (*provider.Route, error) {
		cell, name := "jc-llm", "llm"
		if p.Name != "default" {
			cell, name = "jc-llm-"+p.Name, "llm-"+p.Name
		}
		hdr := "Authorization"
		if p.Type == "anthropic" {
			hdr = "x-api-key"
		}
		rt := &provider.Route{Juno: jn, Cell: cell, Name: name, Base: p.BaseURL, Secret: p.Secret,
			Header: hdr, SecretsDir: secrets, Policy: cfg.DefaultPolicy, MemFallback: cfg.MemFallback,
			Limits: session.LimitOpts(cfg)}
		if sp, e := filepath.EvalSymlinks(secrets); e == nil {
			rt.Masks = []string{sp}
		}
		return rt, nil
	}
	var prov provider.Provider = reg
	searchSend, sroutes := keyedSearchRoutes(jn, cfg, secrets)
	s := &Server{dirs: dirs, bus: newBus(), AllowUID: uint32(os.Getuid()),
		sessions: map[string]*session.Session{}, conns: map[*net.UnixConn]struct{}{},
		searchRoutes: sroutes, done: make(chan struct{})}
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.reg = reg
	s.Build = proto.ExeBuild("")
	s.env = &session.Env{Dirs: dirs, Cfg: cfg, Juno: jn, Prov: prov, Emit: s.bus.publish, Secrets: secrets,
		SearchSend: searchSend}
	for _, m := range dirs.LoadMetas() {
		s.sessions[m.ID] = session.Load(s.env, m)
	}
	return s, nil
}

// Listen creates the socket: directory 0700, socket 0600.
func (s *Server) Listen() error {
	if err := store.Private(s.dirs.Runtime); err != nil {
		return err
	}
	if err := s.lockDir(); err != nil {
		return err
	}
	path := s.dirs.Socket()
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		s.unlock()
		return fmt.Errorf("daemon: already running on %s", path)
	}
	os.Remove(path)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		s.unlock()
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		s.unlock()
		return err
	}
	s.ln = ln
	s.reclaim(s.dirs.LoadMetas())
	return nil
}

// reclaim drops the cells a dead daemon left behind: every jc-* cell no
// session in the store owns, and all route cells (stateless, restarted on
// demand). It runs once the lock is held, so a losing starter cannot touch
// the cells of the serving daemon.
func (s *Server) reclaim(metas []store.Meta) {
	keep := make(map[string]bool, len(metas)+1)
	for _, m := range metas {
		if m.Cell != "" {
			keep[m.Cell] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cells, err := s.env.Juno.List(ctx)
	if err != nil {
		return // no juno: nothing to reclaim
	}
	for _, c := range cells {
		if strings.HasPrefix(c.Name, "jc-") && !keep[c.Name] {
			s.env.Juno.Remove(ctx, c.Name, true)
		}
	}
}

// lockDir takes the exclusive daemon lock next to the socket; a previous
// holder that is shutting down gets a moment to let go.
func (s *Server) lockDir() error {
	f, err := os.OpenFile(s.dirs.Lock(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	for i := 0; ; i++ {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK || i >= 25 {
			f.Close()
			return fmt.Errorf("daemon: another daemon holds %s", s.dirs.Lock())
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.lock = f
	return nil
}

func (s *Server) unlock() {
	if s.lock != nil {
		s.lock.Close()
		s.lock = nil
	}
}

// idleLoop closes the server once it has had no clients and no running
// session for IdleExit.
func (s *Server) idleLoop() {
	tick := s.IdleExit / 10
	if tick < 5*time.Millisecond {
		tick = 5 * time.Millisecond
	}
	if tick > 5*time.Second {
		tick = 5 * time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	var since time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		s.mu.Lock()
		busy := len(s.conns) > 0
		for _, x := range s.sessions {
			if x.Running() {
				busy = true
			}
		}
		s.mu.Unlock()
		if busy {
			since = time.Time{}
			continue
		}
		if since.IsZero() {
			since = time.Now()
		} else if time.Since(since) >= s.IdleExit {
			go s.Close()
			return
		}
	}
}

// stopIdleLoop periodically stops the cells of idle agent sessions.
func (s *Server) stopIdleLoop() {
	tick := s.SessionIdleStop / 4
	if tick < 5*time.Millisecond {
		tick = 5 * time.Millisecond
	}
	if tick > 30*time.Second {
		tick = 30 * time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		s.mu.Lock()
		all := make([]*session.Session, 0, len(s.sessions))
		for _, x := range s.sessions {
			all = append(all, x)
		}
		s.mu.Unlock()
		for _, x := range all {
			if x.Ready() {
				x.StopIdle(s.SessionIdleStop)
			}
		}
	}
}

// shutdownOp ends the daemon when no session runs.
func (s *Server) shutdownOp(c *proto.Conn, req proto.Request) bool {
	s.mu.Lock()
	for _, x := range s.sessions {
		if x.Running() {
			s.mu.Unlock()
			return fail(c, req.ID, perr(proto.ErrBusy, "sessions are running"))
		}
	}
	s.mu.Unlock()
	ok := c.WriteJSON(proto.Reply{ID: req.ID, OK: true}) == nil
	go s.Close()
	return ok
}

// Serve accepts connections until Close.
func (s *Server) Serve() error {
	if s.IdleExit > 0 {
		go s.idleLoop()
	}
	if s.SessionIdleStop > 0 {
		go s.stopIdleLoop()
	}
	for {
		uc, err := s.ln.AcceptUnix()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			uc.Close()
			return nil
		}
		s.conns[uc] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.handleConn(uc)
			s.mu.Lock()
			delete(s.conns, uc)
			s.mu.Unlock()
		}()
	}
}

// Serve1 serves one already connected socket; used by tests.
func (s *Server) Serve1(uc *net.UnixConn) { s.handleConn(uc) }

// Close stops serving and ends every running session (their records become
// "exited"). It runs once; a second caller returns only when the first is
// done, so the cells it removes are gone before the caller exits.
func (s *Server) Close() {
	s.closeOnce.Do(s.shutdown)
	<-s.done
}

// shutdown is the one Close body; it never runs twice.
func (s *Server) shutdown() {
	defer close(s.done)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	var live []*session.Session
	for _, x := range s.sessions {
		live = append(live, x)
	}
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.stop()
	if s.ln != nil {
		s.ln.Close()
		os.Remove(s.dirs.Socket())
	}
	for _, x := range live {
		x.Kill(true)
	}
	if s.reg != nil {
		s.reg.Close()
	}
	for _, rt := range s.searchRoutes {
		rt.Close()
	}
	s.wg.Wait()
	s.unlock()
}

// Crash closes the socket and drops the pty sides without touching records
// or cells. For tests.
func (s *Server) Crash() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	live := make([]*session.Session, 0, len(s.sessions))
	for _, x := range s.sessions {
		live = append(live, x)
	}
	s.mu.Unlock()
	s.stop()
	if s.ln != nil {
		s.ln.Close()
		os.Remove(s.dirs.Socket())
	}
	for _, x := range live {
		x.Abandon()
	}
	s.unlock()
}

func perr(code, msg string) *proto.Error { return &proto.Error{Code: code, Msg: msg} }

func (s *Server) lookup(id string) *session.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// prepare resumes a stored agent session before the op that needs it; the
// rebuilt agent joins the map, so the next op finds it ready.
func (s *Server) prepare(sess *session.Session) error {
	ctx, cancel := context.WithTimeout(s.ctx, 60*time.Second)
	defer cancel()
	if err := sess.ResumeRebuild(ctx, s.env); err != nil {
		return err
	}
	s.mu.Lock()
	s.sessions[sess.ID()] = sess
	s.mu.Unlock()
	return nil
}

func (s *Server) list() []proto.Info {
	s.mu.Lock()
	all := make([]*session.Session, 0, len(s.sessions))
	for _, x := range s.sessions {
		all = append(all, x)
	}
	s.mu.Unlock()
	out := make([]proto.Info, 0, len(all))
	for _, x := range all {
		out = append(out, x.Info())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created < out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	s.cellNames(out)
	return out
}

// cellNames fills each session's cell_names with the cells juno reports for
// its jc-<id> now; a juno that cannot be asked leaves the field out.
func (s *Server) cellNames(out []proto.Info) {
	if s.env == nil || len(out) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	live, err := s.env.Juno.List(ctx)
	if err != nil {
		return
	}
	for i := range out {
		p := "jc-" + out[i].ID
		for _, c := range live {
			if c.Name == p || strings.HasPrefix(c.Name, p+"-") {
				out[i].CellNames = append(out[i].CellNames, c.Name)
			}
		}
		sort.Strings(out[i].CellNames)
	}
}

func (s *Server) handleConn(uc *net.UnixConn) {
	defer uc.Close()
	uid, err := proto.PeerUID(uc)
	if err != nil || uid != s.AllowUID {
		return // no frame is answered to a foreign peer
	}
	c := proto.NewConn(uc)
	uc.SetReadDeadline(time.Now().Add(10 * time.Second))
	body, files, err := c.ReadFrame(proto.MaxRequest)
	closeFiles(files)
	if err != nil {
		return
	}
	uc.SetReadDeadline(time.Time{})
	var h map[string]json.RawMessage
	if json.Unmarshal(body, &h) != nil || h == nil {
		c.WriteJSON(proto.Reply{Err: perr(proto.ErrBadFrame, "not a JSON object")})
		return
	}
	if _, ok := h["op"]; ok {
		c.WriteJSON(proto.Reply{Err: perr(proto.ErrNoHello, "the first frame must be a hello")})
		return
	}
	var v int
	if json.Unmarshal(h["v"], &v) != nil || v != proto.Version {
		c.WriteJSON(proto.Reply{Err: perr(proto.ErrBadVersion, "this daemon speaks v1")})
		return
	}
	if c.WriteJSON(proto.Reply{OK: true, V: proto.Version, Caps: proto.Caps, Build: s.Build}) != nil {
		return
	}
	for {
		body, files, err := c.ReadFrame(proto.MaxRequest)
		closeFiles(files)
		if err != nil {
			if errors.Is(err, proto.ErrTooLong) {
				c.WriteJSON(proto.Reply{Err: perr(proto.ErrTooBig, "frame length out of range")})
			}
			return
		}
		var req proto.Request
		if err := json.Unmarshal(body, &req); err != nil || req.Op == "" || req.ID <= 0 {
			c.WriteJSON(proto.Reply{Err: perr(proto.ErrBadFrame, "need a JSON object with id and op")})
			return
		}
		if !s.dispatch(c, req) {
			return
		}
	}
}

func closeFiles(fs []*os.File) {
	for _, f := range fs {
		f.Close()
	}
}

func fail(c *proto.Conn, id int64, e *proto.Error) bool {
	return c.WriteJSON(proto.Reply{ID: id, Err: e}) == nil
}

func failErr(c *proto.Conn, id int64, err error) bool {
	var pe *proto.Error
	if !errors.As(err, &pe) {
		pe = perr(proto.ErrIO, err.Error())
	}
	return fail(c, id, pe)
}

// dispatch runs one request; false ends the connection.
func (s *Server) dispatch(c *proto.Conn, req proto.Request) bool {
	switch req.Op {
	case "session.create":
		sess, err := session.Create(s.ctx, s.env, session.CreateParams{Kind: req.Kind, Cwd: req.Cwd,
			Policy: req.Policy, Approve: req.Approve, Env: req.Env, Rows: req.Rows, Cols: req.Cols})
		if err != nil {
			return failErr(c, req.ID, err)
		}
		s.mu.Lock()
		s.sessions[sess.ID()] = sess
		s.mu.Unlock()
		in := sess.Info()
		return c.WriteJSON(proto.Reply{ID: req.ID, OK: true, Session: &in}) == nil
	case "agent.send", "agent.compact", "agent.cancel", "agent.approve", "agent.transcript", "agent.tool_output":
		sess := s.lookup(req.Session)
		if sess == nil {
			return fail(c, req.ID, perr(proto.ErrNoSession, "no such session"))
		}
		if !sess.Ready() {
			// a stored agent session: rebuild the agent from the
			// transcript before the op runs
			if err := s.prepare(sess); err != nil {
				return failErr(c, req.ID, err)
			}
		}
		return s.agentOp(c, req, sess)
	case "session.set_model":
		sess := s.lookup(req.Session)
		if sess == nil {
			return fail(c, req.ID, perr(proto.ErrNoSession, "no such session"))
		}
		if err := sess.SetModel(req.Model); err != nil {
			return failErr(c, req.ID, err)
		}
		in := sess.Info()
		return c.WriteJSON(proto.Reply{ID: req.ID, OK: true, Session: &in}) == nil
	case "models.list":
		r := proto.Reply{ID: req.ID, OK: true}
		for _, p := range s.reg.List(s.ctx) {
			r.Models = append(r.Models, proto.ProfileModels(p))
		}
		r.Default = s.reg.DefaultModel()
		return c.WriteJSON(r) == nil
	case "daemon.shutdown":
		return s.shutdownOp(c, req)
	case "session.list":
		return c.WriteJSON(proto.Reply{ID: req.ID, OK: true, Sessions: s.list()}) == nil
	case "ask":
		return s.opAsk(c, req)
	case "events":
		return s.opEvents(c, req)
	case "session.attach", "session.detach", "session.resize", "session.chat", "session.kill", "session.scrollback":
		sess := s.lookup(req.Session)
		if sess == nil {
			return fail(c, req.ID, perr(proto.ErrNoSession, "no such session"))
		}
		return s.sessionOp(c, req, sess)
	}
	return fail(c, req.ID, perr(proto.ErrUnknownOp, "unknown op "+req.Op))
}

func (s *Server) sessionOp(c *proto.Conn, req proto.Request, sess *session.Session) bool {
	ok := func(r proto.Reply) bool {
		r.ID, r.OK = req.ID, true
		return c.WriteJSON(r) == nil
	}
	switch req.Op {
	case "session.attach":
		f, err := sess.Attach(req.Rows, req.Cols)
		if err != nil {
			return failErr(c, req.ID, err)
		}
		in := sess.Info()
		err = c.WriteJSON(proto.Reply{ID: req.ID, OK: true, Session: &in, FDs: map[string]int{"pty": 0}}, int(f.Fd()))
		f.Close()
		return err == nil
	case "session.detach":
		sess.Detach()
		return ok(proto.Reply{})
	case "session.resize":
		if err := sess.Resize(req.Rows, req.Cols); err != nil {
			return failErr(c, req.ID, err)
		}
		return ok(proto.Reply{})
	case "session.chat":
		if !sess.Running() {
			return fail(c, req.ID, perr(proto.ErrNotRunning, "session is not running"))
		}
		on := sess.SetChat(req.On)
		return ok(proto.Reply{Chat: &on})
	case "session.scrollback":
		n := req.Lines
		if n <= 0 || n > 100000 {
			n = 100
		}
		return ok(proto.Reply{Lines: sess.Scrollback(n)})
	case "session.kill":
		if sess.Running() {
			if err := sess.Kill(false); err != nil {
				return failErr(c, req.ID, err)
			}
		} else if req.Purge {
			s.mu.Lock()
			delete(s.sessions, sess.ID())
			s.mu.Unlock()
			os.RemoveAll(s.dirs.Session(sess.ID()))
			return ok(proto.Reply{})
		}
		in := sess.Info()
		return ok(proto.Reply{Session: &in})
	}
	return false
}

// watch cancels ctx when the peer closes the connection or sends anything:
// a streaming op is the last one of its connection.
func watch(c *proto.Conn, cancel context.CancelFunc) {
	go func() {
		c.ReadFrame(proto.MaxRequest)
		cancel()
	}()
}

func (s *Server) opAsk(c *proto.Conn, req proto.Request) bool {
	sess := s.lookup(req.Session)
	if sess == nil {
		return fail(c, req.ID, perr(proto.ErrNoSession, "no such session"))
	}
	if req.Text == "" || len(req.Text) > 32<<10 {
		return fail(c, req.ID, perr(proto.ErrInvalid, "text must be 1..32768 bytes"))
	}
	if c.WriteJSON(proto.Reply{ID: req.ID, OK: true, Stream: "ask"}) != nil {
		return false
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	watch(c, cancel)
	rep, err := sess.Ask(ctx, req.Text, func(ch provider.Chunk) {
		if ch.Restart {
			c.WriteJSON(proto.Reply{ID: req.ID, Event: "ask.restart", Text: ch.Note})
		}
		if ch.Delta != "" {
			c.WriteJSON(proto.Reply{ID: req.ID, Event: "ask.delta", Text: ch.Delta})
		}
	})
	if err != nil {
		fail(c, req.ID, perr(proto.ErrProvider, err.Error()))
	} else {
		c.WriteJSON(proto.Reply{ID: req.ID, Event: "ask.done", Text: rep.Text, Command: rep.Command})
	}
	return false
}

func (s *Server) opEvents(c *proto.Conn, req proto.Request) bool {
	sub := s.bus.subscribe(req.Session)
	if sub == nil {
		return fail(c, req.ID, perr(proto.ErrBusy, "too many subscribers"))
	}
	defer s.bus.unsubscribe(sub)
	if c.WriteJSON(proto.Reply{ID: req.ID, OK: true, Stream: "events"}) != nil {
		return false
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	watch(c, cancel)
	for {
		select {
		case <-ctx.Done():
			return false
		case e := <-sub.ch:
			r := proto.Reply{Event: e.name, ID2: e.sid, Ts: e.ts, Dropped: e.dropped}
			if e.data != nil {
				r.Data, _ = json.Marshal(e.data)
			}
			if c.WriteJSON(r) != nil {
				return false
			}
		}
	}
}

func (s *Server) agentOp(c *proto.Conn, req proto.Request, sess *session.Session) bool {
	var err error
	r := proto.Reply{ID: req.ID, OK: true}
	switch req.Op {
	case "agent.send":
		if req.Text == "" || len(req.Text) > 32<<10 {
			return fail(c, req.ID, perr(proto.ErrInvalid, "text must be 1..32768 bytes"))
		}
		err = sess.Send(req.Text)
	case "agent.compact":
		err = sess.Compact()
	case "agent.cancel":
		err = sess.Cancel()
	case "agent.approve":
		err = sess.Answer(req.Approval, req.Decision, req.Class, req.Summary)
	case "agent.transcript":
		r.Records, err = sess.Records(req.Since)
	case "agent.tool_output":
		id, name, out, oerr := sess.LastOutput()
		if oerr != nil {
			err = oerr
		} else {
			r.Data, _ = json.Marshal(map[string]any{"id": id, "name": name, "out": out})
		}
	}
	if err != nil {
		return failErr(c, req.ID, err)
	}
	return c.WriteJSON(r) == nil
}
