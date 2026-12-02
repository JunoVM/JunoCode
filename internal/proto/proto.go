// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package proto is the junocode daemon protocol v1: u32 length (host byte
// order) + JSON frames over a unix socket, descriptors as SCM_RIGHTS.
package proto

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
)

const (
	Version    = 1
	MaxRequest = 64 << 10
	MaxReply   = 1 << 20
	maxFDs     = 4
)

// Caps the daemon advertises in its hello reply.
var Caps = []string{"fd_passing", "session", "ask", "events", "agent"}

// Error codes.
const (
	ErrBadFrame   = "BAD_FRAME"
	ErrBadVersion = "BAD_VERSION"
	ErrNoHello    = "NO_HELLO"
	ErrUnknownOp  = "UNKNOWN_OP"
	ErrTooBig     = "TOO_BIG"
	ErrNoSession  = "NO_SESSION"
	ErrInvalid    = "EINVAL"
	ErrBusy       = "EBUSY"
	ErrIO         = "EIO"
	ErrNotRunning = "NOT_RUNNING"
	ErrProvider   = "PROVIDER"
	ErrPolicy     = "POLICY_DENIED"
)

// Error is a protocol error.
type Error struct {
	Code string `json:"code"`
	Msg  string `json:"msg"`
}

func (e *Error) Error() string { return "junocode: " + e.Code + ": " + e.Msg }

// Hello is the first frame of a connection, in both directions.
type Hello struct {
	OK   bool     `json:"ok,omitempty"`
	V    int      `json:"v"`
	Caps []string `json:"caps"`
}

// Request is one client frame; unused members are omitted.
type Request struct {
	ID      int64             `json:"id"`
	Op      string            `json:"op"`
	Session string            `json:"session,omitempty"`
	Kind    string            `json:"kind,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Policy  string            `json:"policy,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Rows    int               `json:"rows,omitempty"`
	Cols    int               `json:"cols,omitempty"`
	Text    string            `json:"text,omitempty"`
	Lines   int               `json:"lines,omitempty"`
	On      *bool             `json:"on,omitempty"`
	Purge   bool              `json:"purge,omitempty"`
	// agent sessions
	Approve  map[string]string `json:"approve,omitempty"`
	Approval string            `json:"approval,omitempty"`
	Decision string            `json:"decision,omitempty"`
	Class    string            `json:"class,omitempty"`
	Summary  string            `json:"summary,omitempty"`
	Since    int64             `json:"since,omitempty"`
	Model    string            `json:"model,omitempty"` // session.set_model: PROFILE/MODEL
}

// PendingInfo is an approval waiting for an answer.
type PendingInfo struct {
	ID      string `json:"id"`
	Class   string `json:"class"`
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
}

// ModelUsage is the token total of one model.
type ModelUsage struct {
	Prompt        int `json:"prompt"`
	Completion    int `json:"completion"`
	Cached        int `json:"cached,omitempty"`
	CacheCreation int `json:"cache_creation,omitempty"`
	Reasoning     int `json:"reasoning,omitempty"`
}

// ProfileModels is one provider profile in a models.list reply.
type ProfileModels struct {
	Name   string   `json:"name"`
	Type   string   `json:"type"`
	Local  bool     `json:"local,omitempty"`
	Models []string `json:"models,omitempty"`
}

// Info describes a session.
type Info struct {
	ID         string                `json:"id"`
	Kind       string                `json:"kind"`
	State      string                `json:"state"` // running, exited
	Cwd        string                `json:"cwd"`   // start directory
	Dir        string                `json:"dir,omitempty"`
	Prompt     string                `json:"prompt,omitempty"` // none, prompt, input, running
	Exit       int                   `json:"exit"`             // last command status
	Alt        bool                  `json:"alt"`
	Chat       bool                  `json:"chat"`
	Attached   bool                  `json:"attached"`
	Created    int64                 `json:"created"`
	LastActive int64                 `json:"last_active,omitempty"` // unix seconds of the last activity
	Cell       string                `json:"cell,omitempty"`
	CellNames  []string              `json:"cell_names,omitempty"` // session.list: the session's cells that exist now
	Status     int                   `json:"status"`               // shell wait status once exited
	Busy       bool                  `json:"busy,omitempty"`       // agent: a turn runs
	Pending    []PendingInfo         `json:"pending,omitempty"`
	Model      string                `json:"model,omitempty"`      // agent: model name
	CtxWin     int                   `json:"ctx_window,omitempty"` // agent: context window (tokens)
	Elides     int                   `json:"elides,omitempty"`     // agent: old tool results elided
	Compacts   int                   `json:"compacts,omitempty"`   // agent: history compactions
	Stalls     int                   `json:"stalls,omitempty"`     // agent: streams resent after a stall
	Cells      int                   `json:"cells,omitempty"`      // agent: child cells spawned
	MaxCells   int                   `json:"max_cells,omitempty"`  // agent: child cell quota
	Project    string                `json:"project,omitempty"`    // agent: instruction file loaded
	Skills     []string              `json:"skills,omitempty"`     // agent: loaded skills, "name: description"
	Usage      map[string]ModelUsage `json:"usage,omitempty"`      // agent: tokens per model
}

// Reply is one daemon frame: a reply (ok/err) or an event.
type Reply struct {
	ID       int64             `json:"id,omitempty"`
	OK       bool              `json:"ok,omitempty"`
	Err      *Error            `json:"err,omitempty"`
	V        int               `json:"v,omitempty"`
	Caps     []string          `json:"caps,omitempty"`
	Build    string            `json:"build,omitempty"` // hello: build id of the daemon binary
	Stream   string            `json:"stream,omitempty"`
	Event    string            `json:"event,omitempty"`
	Session  *Info             `json:"session,omitempty"`
	Sessions []Info            `json:"sessions,omitempty"`
	Models   []ProfileModels   `json:"models,omitempty"`  // models.list
	Default  string            `json:"default,omitempty"` // models.list: default model
	Text     string            `json:"text,omitempty"`
	Command  string            `json:"command,omitempty"`
	Lines    []string          `json:"lines,omitempty"`
	Chat     *bool             `json:"chat,omitempty"`
	Dropped  int               `json:"dropped,omitempty"`
	Ts       int64             `json:"ts,omitempty"`
	ID2      string            `json:"sid,omitempty"` // session id carried by events
	FDs      map[string]int    `json:"fds,omitempty"`
	Data     json.RawMessage   `json:"data,omitempty"`
	Records  []json.RawMessage `json:"records,omitempty"`
}

// Conn is a framed unix connection; writes are serialised.
type Conn struct {
	*net.UnixConn
	wmu sync.Mutex
}

func NewConn(c *net.UnixConn) *Conn { return &Conn{UnixConn: c} }

// WriteFrame sends one JSON-encoded value, with fds attached to the frame.
func (c *Conn) WriteJSON(v any, fds ...int) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteFrame(body, fds...)
}

func (c *Conn) WriteFrame(body []byte, fds ...int) error {
	buf := make([]byte, 4+len(body))
	binary.NativeEndian.PutUint32(buf, uint32(len(body)))
	copy(buf[4:], body)
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	n, _, err := c.WriteMsgUnix(buf, oob, nil)
	if err != nil {
		return err
	}
	for n < len(buf) {
		m, err := c.Write(buf[n:])
		if err != nil {
			return err
		}
		n += m
	}
	return nil
}

// ErrTooLong is returned by ReadFrame for a length outside 2..max.
var ErrTooLong = errors.New("junocode: frame length out of range")

// ReadFrame reads one frame no larger than max; passed descriptors are returned.
func (c *Conn) ReadFrame(max uint32) ([]byte, []*os.File, error) {
	var hdr [4]byte
	var files []*os.File
	oob := make([]byte, syscall.CmsgSpace(4*maxFDs))
	got := 0
	for got < 4 {
		n, oobn, flags, _, err := c.ReadMsgUnix(hdr[got:], oob)
		if oobn > 0 {
			files = append(files, parseFDs(oob[:oobn])...)
		}
		got += n
		if flags&syscall.MSG_CTRUNC != 0 {
			closeAll(files)
			return nil, nil, errors.New("junocode: ancillary data truncated")
		}
		if err != nil {
			closeAll(files)
			return nil, nil, err
		}
		if n == 0 && oobn == 0 {
			closeAll(files)
			return nil, nil, io.EOF
		}
	}
	length := binary.NativeEndian.Uint32(hdr[:])
	if length < 2 || length > max {
		closeAll(files)
		return nil, nil, fmt.Errorf("%w: %d", ErrTooLong, length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(c.UnixConn, body); err != nil {
		closeAll(files)
		return nil, nil, err
	}
	return body, files, nil
}

func parseFDs(oob []byte) []*os.File {
	var out []*os.File
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	for _, m := range msgs {
		fds, err := syscall.ParseUnixRights(&m)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			syscall.CloseOnExec(fd)
			out = append(out, os.NewFile(uintptr(fd), "junocode-fd"))
		}
	}
	return out
}

func closeAll(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}

// PeerUID returns the uid of the process on the other end of c (SO_PEERCRED).
func PeerUID(c *net.UnixConn) (uint32, error) {
	sc, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uc *syscall.Ucred
	var serr error
	if err := sc.Control(func(fd uintptr) {
		uc, serr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return uc.Uid, nil
}

var buildCache sync.Map

// ExeBuild is the build id of the binary at path (own executable when
// empty): a hash of its contents, "" when unreadable.
func ExeBuild(path string) string {
	if path == "" {
		p, err := os.Executable()
		if err != nil {
			return ""
		}
		path = p
	}
	if v, ok := buildCache.Load(path); ok {
		return v.(string)
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	id := hex.EncodeToString(h.Sum(nil)[:8])
	buildCache.Store(path, id)
	return id
}
