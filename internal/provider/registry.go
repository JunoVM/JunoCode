// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/JunoVM/junocode/internal/store"
)

// Validator is implemented by providers that can check a model spec.
type Validator interface{ Validate(spec string) error }

// ProfileModels is one profile and the models it offers.
type ProfileModels struct {
	Name   string   `json:"name"`
	Type   string   `json:"type"`
	Local  bool     `json:"local,omitempty"`
	Models []string `json:"models,omitempty"`
}

// Lister is implemented by providers that know their profiles.
type Lister interface {
	List(ctx context.Context) []ProfileModels
	DefaultModel() string
}

// IsLocal reports whether base is plain http to a loopback or private IPv4
// literal: such an endpoint is reached directly, with no egress route.
func IsLocal(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.To4() != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// Registry builds one provider per profile and routes each request by its
// model spec "PROFILE/MODEL"; it is itself a Provider. A bare model belongs
// to the default profile.
type Registry struct {
	Profiles map[string]store.Profile
	Default  string // default model spec, may be empty
	// NewRoute returns the egress route for a remote profile.
	NewRoute      func(p store.Profile) (*Route, error)
	Mock          Provider // provider of the mock profile
	Timeout       time.Duration
	SessionHeader string
	MaxTokens     int
	CacheTTL      string // "", 5m or 1h
	// Thinking and Effort configure the anthropic provider: "adaptive"
	// and low..max; "" omits each field.
	Thinking string
	Effort   string

	mu     sync.Mutex
	built  map[string]Provider
	routes []*Route
	closed bool // no provider may be built after Close
}

// NewRegistry returns a registry over the resolved profiles.
func NewRegistry(profiles map[string]store.Profile, def string) *Registry {
	return &Registry{Profiles: profiles, Default: def, built: map[string]Provider{}}
}

// Split resolves spec to a profile and model. A first segment naming a
// profile selects it; anything else is a model of the default profile.
func (r *Registry) Split(spec string) (store.Profile, string, error) {
	if spec == "" {
		spec = r.Default
	}
	if pn, m, ok := strings.Cut(spec, "/"); ok {
		if p, have := r.Profiles[pn]; have {
			if m == "" {
				m = firstModel(p)
			}
			return p, m, nil
		}
	}
	p, ok := r.Profiles["default"]
	if !ok {
		return p, "", fmt.Errorf("no default profile")
	}
	return p, spec, nil
}

func firstModel(p store.Profile) string {
	if len(p.Models) > 0 {
		return p.Models[0]
	}
	return ""
}

// Validate checks that spec names a known profile; a PROFILE/ prefix that is
// not a profile is an error (use PROFILE/MODEL for ids containing a slash).
func (r *Registry) Validate(spec string) error {
	if strings.TrimSpace(spec) == "" || strings.ContainsAny(spec, " \t\r\n\x00") {
		return fmt.Errorf("bad model %q", spec)
	}
	if pn, _, ok := strings.Cut(spec, "/"); ok {
		if _, have := r.Profiles[pn]; !have {
			return fmt.Errorf("unknown profile %q", pn)
		}
	}
	return nil
}

// DefaultModel is the configured default spec.
func (r *Registry) DefaultModel() string { return r.Default }

func (r *Registry) provider(p store.Profile) (Provider, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		// No provider after Close: dialing one would start a cell no
		// close path would remove any more.
		return nil, fmt.Errorf("provider: registry closed")
	}
	if x, ok := r.built[p.Name]; ok {
		return x, nil
	}
	var x Provider
	if p.Type == "mock" {
		if r.Mock == nil {
			return nil, fmt.Errorf("profile %s: no mock provider", p.Name)
		}
		r.built[p.Name] = r.Mock
		return r.Mock, nil
	}
	base, client, err := r.endpoint(p)
	if err != nil {
		return nil, err
	}
	switch p.Type {
	case "anthropic":
		a := NewAnthropic(base, "", client)
		a.MaxTokens, a.Idle, a.Headers, a.CacheTTL = r.MaxTokens, r.Timeout, p.Headers, r.CacheTTL
		a.Thinking, a.Effort = r.Thinking, r.Effort
		x = a
	default:
		o := NewOpenAI(base, "", client)
		o.SessionHeader, o.Idle, o.Headers, o.MaxTokens, o.CacheTTL = r.SessionHeader, r.Timeout, p.Headers, r.MaxTokens, r.CacheTTL
		x = o
	}
	r.built[p.Name] = x
	return x, nil
}

// endpoint returns the URL and client for p: direct for a local endpoint,
// through the egress route otherwise.
func (r *Registry) endpoint(p store.Profile) (string, *http.Client, error) {
	if IsLocal(p.BaseURL) {
		return p.BaseURL, &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true,
			ResponseHeaderTimeout: nz(r.Timeout)}}, nil
	}
	if r.NewRoute == nil {
		return "", nil, fmt.Errorf("profile %s: no route for %s", p.Name, p.BaseURL)
	}
	rt, err := r.NewRoute(p)
	if err != nil {
		return "", nil, err
	}
	rt.HeaderTimeout = r.Timeout
	r.routes = append(r.routes, rt)
	return rt.BaseURL(), rt.Client(), nil
}

func nz(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultIdle
	}
	return d
}

func (r *Registry) pick(req Request) (Provider, Request, error) {
	p, m, err := r.Split(req.Model)
	if err != nil {
		return nil, req, err
	}
	x, err := r.provider(p)
	if err != nil {
		return nil, req, err
	}
	req.Model = m
	return x, req, nil
}

// Complete implements Provider.
func (r *Registry) Complete(ctx context.Context, req Request) (Response, error) {
	x, req, err := r.pick(req)
	if err != nil {
		return Response{}, err
	}
	return x.Complete(ctx, req)
}

// Stream implements Provider.
func (r *Registry) Stream(ctx context.Context, req Request) (<-chan Chunk, error) {
	x, req, err := r.pick(req)
	if err != nil {
		return nil, err
	}
	return x.Stream(ctx, req)
}

// Close removes the helper cells of the routes; a later provider is an
// error, so no close path can be raced into starting a new cell.
func (r *Registry) Close() {
	r.mu.Lock()
	rs := r.routes
	r.routes = nil
	r.closed = true
	r.mu.Unlock()
	for _, rt := range rs {
		rt.Close()
	}
}

// List returns the profiles with their models: the configured list, plus the
// endpoint's own for an openai-type profile (3 s; a failure keeps the list).
func (r *Registry) List(ctx context.Context) []ProfileModels {
	names := make([]string, 0, len(r.Profiles))
	for n := range r.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]ProfileModels, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		p := r.Profiles[n]
		out[i] = ProfileModels{Name: n, Type: p.Type, Local: IsLocal(p.BaseURL), Models: append([]string(nil), p.Models...)}
		if p.Type != "openai" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ms := r.fetchModels(ctx, p); len(ms) > 0 {
				out[i].Models = mergeModels(out[i].Models, ms)
			}
		}()
	}
	wg.Wait()
	return out
}

func mergeModels(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range append(append([]string(nil), a...), b...) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func (r *Registry) fetchModels(ctx context.Context, p store.Profile) []string {
	x, err := r.provider(p)
	if err != nil {
		return nil
	}
	o, ok := x.(*OpenAI)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	hr, err := http.NewRequestWithContext(ctx, "GET", o.URL+"/models", nil)
	if err != nil {
		return nil
	}
	for k, v := range o.Headers {
		hr.Header.Set(k, v)
	}
	resp, err := o.Client.Do(hr)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil
	}
	var d struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&d) != nil {
		return nil
	}
	var ids []string
	for _, m := range d.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	return ids
}
