// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
)

const (
	// DefaultSearchResults is numResults when the caller gives none.
	DefaultSearchResults = 8
	// MaxSearchResults is the numResults cap.
	MaxSearchResults = 20
)

// Request is one call to a search backend: what to send where. A keyed
// backend's URL names its host; the daemon's egress route rewrites it and
// injects the key, which this package never sees.
type Request struct {
	Backend string            // which backend built it (picks the route)
	Method  string            // GET or POST, empty is GET
	URL     string            // absolute http(s) URL
	Headers map[string]string // headers to send (Accept, Content-Type, ...)
	Body    []byte            // request body, if any
}

// Reply is a backend's HTTP answer, raw: the status, the content type and
// at most BodyCap bytes of body.
type Reply struct {
	Status int
	Type   string
	Body   []byte
	Over   bool // body was cut at BodyCap
}

// Send performs one Request. The default is the same one-off cell path as
// web_fetch (Fetcher.Do); a keyed backend gets its Send from the daemon, a
// juno egress route whose helper cell adds the key header.
type Send func(ctx context.Context, req Request) (Reply, error)

// Output is what a backend's parser makes of a reply: the display text, an
// extra note for the wrapping header, and whether the backend wants Build
// called again for the next step (Parallel lists its tools first).
type Output struct {
	Text string
	Note string
	More bool
}

// Backend is one search backend: its name, the request builder and the
// response parser. One file per backend, registered with register.
type Backend interface {
	Name() string
	Build(query string, n int) Request
	Parse(rep Reply) (Output, error)
}

// KeyedRoute says where a keyed backend's key comes from: a juno egress
// route to Base that fills Header from the key file in the secrets dir.
type KeyedRoute struct {
	Base   string
	Header string
}

var (
	backends    = map[string]func() Backend{}
	keyedRoutes = map[string]KeyedRoute{}
)

// register adds a backend under name; route is non-nil for a keyed backend.
func register(name string, route *KeyedRoute, make func() Backend) {
	backends[name] = make
	if route != nil {
		keyedRoutes[name] = *route
	}
}

// ValidBackend reports whether name is a known backend.
func ValidBackend(name string) bool {
	_, ok := backends[name]
	return ok
}

// Backends lists the known backend names, sorted.
func Backends() []string {
	out := make([]string, 0, len(backends))
	for n := range backends {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// hit is one result line of a list-style backend (brave, tavily, ddg-html).
type hit struct {
	Title string
	URL   string
	Text  string
}

// hitsText numbers the hits as "1. title / url / snippet".
func hitsText(hits []hit) (string, error) {
	if len(hits) == 0 {
		return "", fmt.Errorf("no results")
	}
	var sb strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&sb, "%d. %s\n   %s", i+1, h.Title, h.URL)
		if h.Text != "" {
			sb.WriteString("\n   " + h.Text)
		}
		sb.WriteString("\n")
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// KeyedRouteOf gives the egress-route spec of a keyed backend (brave,
// tavily); ok is false for a keyless one.
func KeyedRouteOf(name string) (KeyedRoute, bool) {
	rt, ok := keyedRoutes[name]
	return rt, ok
}

// Searcher runs the configured backends in order until one answers.
type Searcher struct {
	// Order is the backend names in the order they are tried.
	Order []string
	fetch *Fetcher
	sends map[string]Send
	// instances keep per-searcher state (Parallel caches its tool name).
	instances map[string]Backend
}

// NewSearcher builds a searcher for the ordered backend names; sends maps a
// keyed backend to its route sender. It returns nil for an empty order (the
// tool is off).
func NewSearcher(order []string, fetch *Fetcher, sends map[string]Send) *Searcher {
	if len(order) == 0 {
		return nil
	}
	return &Searcher{
		Order:     append([]string(nil), order...),
		fetch:     fetch,
		sends:     sends,
		instances: map[string]Backend{},
	}
}

// runnable returns the backend of name and why it cannot run ("" when it
// can): a keyed backend without its key file is skipped with that note.
func (s *Searcher) runnable(name string) (Backend, string) {
	make, ok := backends[name]
	if !ok {
		return nil, "unknown backend"
	}
	if _, keyed := keyedRoutes[name]; keyed && s.sends[name] == nil {
		return nil, "no key file"
	}
	b, ok := s.instances[name]
	if !ok {
		b = make()
		s.instances[name] = b
	}
	return b, ""
}

// Hosts lists the hosts a search may talk to: every backend that would run,
// in order; a skipped one contributes nothing.
func (s *Searcher) Hosts() []string {
	var out []string
	for _, name := range s.Order {
		b, why := s.runnable(name)
		if why != "" {
			continue
		}
		u, err := url.Parse(b.Build("x", 1).URL)
		if err == nil {
			out = append(out, u.Hostname())
		}
	}
	return out
}

// Search tries the backends in order and returns the first answer wrapped as
// untrusted data. Skipped and failed backends are listed in the result; when
// none answers the error names every reason.
func (s *Searcher) Search(ctx context.Context, query string, n int) (string, error) {
	if len(s.Order) == 0 {
		return "", fmt.Errorf("no search backends configured")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("empty query")
	}
	if n <= 0 {
		n = DefaultSearchResults
	}
	if n > MaxSearchResults {
		n = MaxSearchResults
	}
	var notes, reasons []string
	for _, name := range s.Order {
		b, why := s.runnable(name)
		if why != "" {
			notes = append(notes, fmt.Sprintf("[skipped %s: %s]", name, why))
			reasons = append(reasons, name+": "+why)
			continue
		}
		out, err := s.run(ctx, b, query, n)
		if err != nil {
			notes = append(notes, fmt.Sprintf("[%s: %s]", name, err))
			reasons = append(reasons, name+": "+err.Error())
			continue
		}
		body := strings.TrimSpace(strings.Join(notes, "\n") + "\n" + out.Text)
		label := "web search results from " + b.Name()
		if out.Note != "" {
			label += " (" + out.Note + ")"
		}
		return wrapLabel(label, body), nil
	}
	return "", fmt.Errorf("web search failed: %s", strings.Join(reasons, "; "))
}

// run sends a backend's requests (twice at most, for the list step) until it
// has text. Any failure or empty answer moves the search to the next backend.
func (s *Searcher) run(ctx context.Context, b Backend, query string, n int) (Output, error) {
	for step := 0; step < 2; step++ {
		req := b.Build(query, n)
		rep, err := s.send(ctx, req)
		if err != nil {
			return Output{}, err
		}
		if rep.Status == 429 {
			return Output{}, fmt.Errorf("HTTP 429 (rate limited)")
		}
		if rep.Status < 200 || rep.Status >= 300 {
			return Output{}, fmt.Errorf("HTTP %d", rep.Status)
		}
		out, err := b.Parse(rep)
		if err != nil {
			return Output{}, err
		}
		if out.More {
			continue
		}
		if strings.TrimSpace(out.Text) == "" {
			return Output{}, fmt.Errorf("no results")
		}
		return out, nil
	}
	return Output{}, fmt.Errorf("backend did not finish its steps")
}

// send routes one request: the backend's own sender (an egress route) if it
// has one, else the same one-off cell path web_fetch uses.
func (s *Searcher) send(ctx context.Context, req Request) (Reply, error) {
	if f, ok := s.sends[req.Backend]; ok {
		return f(ctx, req)
	}
	if s.fetch != nil {
		return s.fetch.Do(ctx, req)
	}
	return Reply{}, fmt.Errorf("no path to the backend")
}

// Do runs one request (method, headers, body) the way Get fetches a page:
// the name is resolved first and refused when private, the cell is then
// allowed the resolved addresses only. No robots.txt check and no redirects:
// the status, content type and body come back as they are.
func (f *Fetcher) Do(ctx context.Context, req Request) (Reply, error) {
	u, err := f.Check(req.URL)
	if err != nil {
		return Reply{}, err
	}
	ips, err := f.public(ctx, u.Hostname())
	if err != nil {
		return Reply{}, err
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	var allow, lit []string
	for _, ip := range ips {
		allow = append(allow, ip.String()+":"+port)
		lit = append(lit, ip.String())
	}
	method := req.Method
	if method == "" {
		method = "GET"
	}
	hdr, err := json.Marshal(req.Headers)
	if err != nil {
		return Reply{}, err
	}
	argv := []string{f.Exe, "__req", strings.Join(lit, ","), method, u.String(),
		string(hdr), base64.StdEncoding.EncodeToString(req.Body)}
	out, code, err := capture(BodyCap+8<<10, func(w *os.File) (int, error) { return f.Run(ctx, allow, argv, w) })
	if err != nil {
		return Reply{}, err
	}
	nl := bytes.IndexByte(out, '\n')
	var h Head
	if code != 0 || nl < 0 || json.Unmarshal(out[:nl], &h) != nil {
		return Reply{}, fmt.Errorf("request failed: %s", oneLine(string(out), 300))
	}
	return Reply{Status: h.Status, Type: h.Type, Body: out[nl+1:], Over: h.Over}, nil
}
