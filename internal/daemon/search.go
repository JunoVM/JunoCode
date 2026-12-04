// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/session"
	"github.com/JunoVM/junocode/internal/store"
	"github.com/JunoVM/junocode/internal/web"
)

// keyedSearchRoutes builds the senders of the keyed web_search backends
// (brave, tavily) whose key file exists in the secrets dir: each becomes a
// juno egress route whose helper cell reads the key file and fills the
// header on every upstream connection. The daemon only names the file; it
// and the agent never read the key.
func keyedSearchRoutes(jn *junogo.Juno, cfg store.Config, secrets string) (map[string]web.Send, []*provider.Route) {
	var sends map[string]web.Send
	var routes []*provider.Route
	for _, name := range cfg.WebSearch {
		rt, ok := web.KeyedRouteOf(name)
		if !ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(secrets, name)); err != nil {
			continue // no key file: the searcher skips it with a note
		}
		helper := &provider.Route{
			Juno: jn, Cell: "jc-web-" + name, Name: "web-" + name,
			Base: rt.Base, Header: rt.Header, Secret: name, SecretsDir: secrets,
			Policy: cfg.DefaultPolicy, MemFallback: cfg.MemFallback, Limits: session.LimitOpts(cfg),
		}
		if sp, e := filepath.EvalSymlinks(secrets); e == nil {
			helper.Masks = []string{sp}
		}
		if sends == nil {
			sends = map[string]web.Send{}
		}
		sends[name] = routeSend(helper)
		routes = append(routes, helper)
	}
	return sends, routes
}

// routeSend sends one backend request through the egress route: the URL is
// rewritten to the route's base and the helper cell adds the key header.
func routeSend(rt *provider.Route) web.Send {
	return func(ctx context.Context, req web.Request) (web.Reply, error) {
		u, err := url.Parse(req.URL)
		if err != nil {
			return web.Reply{}, err
		}
		hr, err := http.NewRequestWithContext(ctx, req.Method, rt.BaseURL()+u.RequestURI(), bytes.NewReader(req.Body))
		if err != nil {
			return web.Reply{}, err
		}
		for k, v := range req.Headers {
			hr.Header.Set(k, v)
		}
		resp, err := rt.Client().Do(hr)
		if err != nil {
			return web.Reply{}, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, web.BodyCap+1))
		if err != nil {
			return web.Reply{}, err
		}
		over := len(b) > web.BodyCap
		if over {
			b = b[:web.BodyCap]
		}
		return web.Reply{Status: resp.StatusCode, Type: resp.Header.Get("Content-Type"), Body: b, Over: over}, nil
	}
}
