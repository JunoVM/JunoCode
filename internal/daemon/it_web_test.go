// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
	"github.com/JunoVM/junocode/internal/web"
)

// web_fetch through a real cell and the juno egress proxy, against a local
// server (the private-address refusal is lifted for the test only).
func TestITWebFetch(t *testing.T) {
	needIT(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /no\n")
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<p>CELLPAGE <a href="/l">link</a></p>`)
		default:
			fmt.Fprint(w, "x")
		}
	}))
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "junocoded")
	if out, err := exec.Command("go", "build", "-o", exe, "github.com/JunoVM/junocode/cmd/junocoded").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	script := steps([]string{
		tc("ok", "web_fetch", map[string]any{"url": srv.URL + "/page"}),
		tc("no", "web_fetch", map[string]any{"url": srv.URL + "/no"}),
	})
	e := newITCfg(t, script, func(c *store.Config) { c.Web = "ask" })
	e.s.env.FetchExe = exe
	e.s.env.FetchHook = func(f *web.Fetcher) { f.AllowPrivate = true }
	res, _ := e.agentRun("", "approve")
	if !ok(res["ok"]) || !strings.Contains(summary(res["ok"]), "CELLPAGE [link](") {
		t.Fatalf("fetch: %v", res["ok"])
	}
	if ok(res["no"]) || !strings.Contains(summary(res["no"]), "robots.txt") {
		t.Fatalf("robots: %v", res["no"])
	}
}

// web_crawl through real cells against a local server: two pages and the
// index land in the workspace; the result is only a summary.
func TestITWebCrawl(t *testing.T) {
	needIT(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<p>CRAWLROOT <a href="/two">two</a></p>`)
		case "/two":
			fmt.Fprint(w, `<p>CRAWLTWO</p>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "junocoded")
	if out, err := exec.Command("go", "build", "-o", exe, "github.com/JunoVM/junocode/cmd/junocoded").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	script := steps([]string{
		tc("c", "web_crawl", map[string]any{"seed": srv.URL + "/", "dir": "crawl"}),
	})
	e := newITCfg(t, script, func(c *store.Config) { c.Web = "ask"; c.WebCrawl = "ask" })
	e.s.env.FetchExe = exe
	e.s.env.FetchHook = func(f *web.Fetcher) { f.AllowPrivate = true }
	res, _ := e.agentRun("", "approve")
	sum := summary(res["c"])
	if !ok(res["c"]) || !strings.Contains(sum, "crawled 2 pages") || strings.Contains(sum, "CRAWLTWO") {
		t.Fatalf("crawl: %v", res["c"])
	}
}
