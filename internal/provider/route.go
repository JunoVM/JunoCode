// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/JunoVM/JunoVM/go"
)

// RoutePort is where the juno egress proxy listens inside a cell.
const RoutePort = "127.0.0.1:3128"

// relay connects stdin/stdout to the proxy port; the writer is stopped when
// the response ends.
const relay = `exec 3<>/dev/tcp/127.0.0.1/3128 || exit 1
cat <&0 1>&3 2>/dev/null & w=$!
cat <&3 2>/dev/null
kill $w 2>/dev/null
exit 0`

// Route reaches an upstream API through a juno egress route with secret
// injection. A small helper cell carries `egress-route = NAME=BASE` and the
// header rule; the daemon only moves bytes into it (one exec per connection)
// and never sees the credential, which the supervisor reads from the secret
// source for every upstream connection.
type Route struct {
	Juno        *junogo.Juno
	Cell        string // helper cell name
	Name        string // route name
	Base        string // upstream base URL (https)
	Secret      string // secret file name holding the whole header value
	Header      string // header the secret goes into
	SecretsDir  string
	Policy      string
	MemFallback string
	Masks       []string // host paths hidden in the cell
	Limits      []string // juno limit options (--mem, --disk-max, --pids)
	// HeaderTimeout bounds the wait for response headers; 0 = 120 s.
	HeaderTimeout time.Duration

	mu      sync.Mutex
	started bool
}

// Options returns the juno run options of the helper cell.
func (r *Route) Options() []string {
	o := []string{"--preset", "agent", "--root", "host-ro", "--env", "HOME=/tmp"}
	if r.MemFallback == "rlimit" {
		o = append(o, "--mem-fallback", "rlimit")
	}
	for _, m := range r.Masks {
		o = append(o, "--mask-opt", m)
	}
	o = append(o, r.Limits...)
	o = append(o, "--egress-route", r.Name+"="+r.Base)
	// under a sub-broker the header and secret source are the delegating
	// cell's, copied on the host for the same route; the key never enters
	if r.Secret != "" && os.Getenv("JUNO_BROKER") == "" {
		o = append(o, "--egress-route-header", r.Name+":"+r.Header+"=secret:"+r.Secret,
			"--secret-source", "file:"+r.SecretsDir)
	}
	if r.Policy != "" {
		o = append(o, "--policy", r.Policy)
	}
	return o
}

// BaseURL is the URL the provider posts to.
func (r *Route) BaseURL() string { return "http://" + RoutePort + "/route/" + r.Name }

func (r *Route) ensure(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return nil
	}
	u, err := url.Parse(r.Base)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("route: base-url must be an https URL")
	}
	if r.Header == "" {
		r.Header = "Authorization"
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r.Juno.Remove(sctx, r.Cell, true)
	if _, err := r.Juno.Start(sctx, junogo.Spec{Name: r.Cell, Options: r.Options(), Command: []string{"sleep", "infinity"}}); err != nil {
		return fmt.Errorf("route: start %s: %w", r.Cell, err)
	}
	r.started = true
	return nil
}

// Close removes the helper cell.
func (r *Route) Close() {
	r.mu.Lock()
	was := r.started
	r.started = false
	r.mu.Unlock()
	if was {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		r.Juno.Remove(ctx, r.Cell, true)
		cancel()
	}
}

type relayConn struct {
	net.Conn
	stop context.CancelFunc
}

func (c *relayConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

func (r *Route) dial(ctx context.Context) (net.Conn, error) {
	if err := r.ensure(ctx); err != nil {
		return nil, err
	}
	cl, err := junogo.DialContext(ctx, r.Cell)
	if err != nil {
		return nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	mine := os.NewFile(uintptr(fds[0]), "relay")
	theirs := os.NewFile(uintptr(fds[1]), "relay-cell")
	nc, err := net.FileConn(mine)
	mine.Close()
	if err != nil {
		theirs.Close()
		return nil, err
	}
	ectx, cancel := context.WithCancel(context.Background())
	go func() {
		defer theirs.Close()
		cl.Exec(ectx, []string{"bash", "-c", relay}, theirs, theirs, nil)
		cancel()
	}()
	return &relayConn{Conn: nc, stop: cancel}, nil
}

// Client returns an HTTP client whose connections all go through the helper
// cell. Keep-alive is off: the proxy serves one request per connection.
func (r *Route) Client() *http.Client {
	ht := r.HeaderTimeout
	if ht <= 0 {
		ht = defaultIdle
	}
	return &http.Client{Transport: &http.Transport{
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return r.dial(ctx) },
		DisableKeepAlives:     true,
		Proxy:                 nil,
		ResponseHeaderTimeout: ht,
	}}
}
