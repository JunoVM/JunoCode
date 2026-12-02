// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeClock struct {
	t      time.Time
	sleeps []time.Duration
}

func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.t = c.t.Add(d)
	return nil
}

// site serves pages from a map of path -> html; the harness maps every host
// name to it.
func site(pages map[string]string, robots string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			if robots == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, robots)
			return
		}
		if loc, ok := strings.CutPrefix(pages[r.URL.Path], "REDIRECT "); ok {
			http.Redirect(w, r, loc, 302)
			return
		}
		b, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, b)
	}))
}

func crawler(h *harness) (*Crawler, map[string]string, *fakeClock) {
	files := map[string]string{}
	ck := &fakeClock{t: time.Unix(1000, 0)}
	return &Crawler{Fetch: h.f, Now: ck.now, Sleep: ck.sleep,
		Write: func(n string, d []byte) error { files[n] = string(d); return nil }}, files, ck
}

func TestCrawlDepthAndSameHost(t *testing.T) {
	srv := site(map[string]string{
		"/":  `<a href="/a">a</a> <a href="/a#frag">a2</a> <a href="http://other.test/x">o</a> <a href="/logo.png">p</a> <a href="mailto:x@y.z">m</a> <a href="/r">r</a>`,
		"/a": `<a href="/b">b</a> <a href="/">home</a>`,
		"/b": `deep`,
		"/r": "REDIRECT http://other.test/z",
	}, "")
	defer srv.Close()
	h := newHarness(srv)
	c, files, ck := crawler(h)
	res, err := c.Crawl(context.Background(), "http://site.test/", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Pages != 2 || files["index.txt"] == "" || files["a.txt"] == "" || len(files) != 2 {
		t.Fatalf("pages %d files %v", res.Pages, files)
	}
	got := strings.Join(h.paths(), " ")
	if strings.Contains(got, "other.test") && !strings.Contains(got, "site.test/r") {
		t.Fatalf("paths %s", got)
	}
	if strings.Contains(got, "/b") || strings.Contains(got, "logo") {
		t.Fatalf("fetched too much: %s", got)
	}
	// /r redirects off-host: skipped with a reason, off-host cell never run
	var sawR bool
	for _, s := range res.Skipped {
		if strings.HasSuffix(s.URL, "/r") && strings.Contains(s.Why, "other.test") {
			sawR = true
		}
	}
	if !sawR {
		t.Fatalf("skipped %+v", res.Skipped)
	}
	for _, p := range h.paths() {
		if strings.HasPrefix(p, "other.test") {
			t.Fatalf("contacted off-host: %s", p)
		}
	}
	// every fetch after the first was spaced by 1 s
	for _, d := range ck.sleeps {
		if d != time.Second {
			t.Fatalf("sleeps %v", ck.sleeps)
		}
	}
	if len(ck.sleeps) < 2 {
		t.Fatalf("sleeps %v", ck.sleeps)
	}
	idx := res.Index("http://site.test/")
	if !strings.Contains(idx, "- http://site.test/a -> a.txt") || !strings.Contains(idx, "-> index.txt") {
		t.Fatalf("index %q", idx)
	}
	if strings.Contains(res.Summary("d"), "deep") {
		t.Fatal("summary carries page content")
	}
}

func TestCrawlDepth2AndMaxPages(t *testing.T) {
	srv := site(map[string]string{
		"/":  `<a href="/a">a</a><a href="/c">c</a>`,
		"/a": `<a href="/b">b</a>`,
		"/b": `<a href="/d">d</a>`,
		"/c": `c`,
		"/d": `d`,
	}, "")
	defer srv.Close()
	h := newHarness(srv)
	c, files, _ := crawler(h)
	res, err := c.Crawl(context.Background(), "http://site.test/", 2, 20)
	if err != nil || res.Pages != 4 || files["d.txt"] != "" || files["b.txt"] == "" {
		t.Fatalf("%v %+v %v", err, res, files)
	}
	c, files, _ = crawler(newHarness(srv))
	res, _ = c.Crawl(context.Background(), "http://site.test/", 2, 2)
	if res.Pages != 2 || len(files) != 2 || !strings.Contains(res.Stopped, "max_pages") {
		t.Fatalf("%+v", res)
	}
	if _, err := c.Crawl(context.Background(), "http://site.test/", 3, 2); err == nil {
		t.Fatal("depth 3 accepted")
	}
	if _, err := c.Crawl(context.Background(), "http://site.test/", 1, 51); err == nil {
		t.Fatal("51 pages accepted")
	}
}

func TestCrawlRobotsAndDelay(t *testing.T) {
	srv := site(map[string]string{
		"/":          `<a href="/a">a</a><a href="/private/x">x</a>`,
		"/a":         `a`,
		"/private/x": `x`,
	}, "User-agent: *\nDisallow: /private\nCrawl-delay: 3\n")
	defer srv.Close()
	h := newHarness(srv)
	c, files, ck := crawler(h)
	res, err := c.Crawl(context.Background(), "http://site.test/", 1, 20)
	if err != nil || len(files) != 2 {
		t.Fatalf("%v %v", err, files)
	}
	var sawRobots bool
	for _, s := range res.Skipped {
		sawRobots = sawRobots || strings.Contains(s.Why, "robots.txt")
	}
	if !sawRobots {
		t.Fatalf("skipped %+v", res.Skipped)
	}
	if len(ck.sleeps) == 0 || ck.sleeps[0] != 3*time.Second {
		t.Fatalf("sleeps %v", ck.sleeps)
	}
	// delay cap
	srv2 := site(map[string]string{"/": `<a href="/a">a</a>`, "/a": "a"}, "User-agent: *\nCrawl-delay: 99\n")
	defer srv2.Close()
	c, _, ck = crawler(newHarness(srv2))
	c.Crawl(context.Background(), "http://site.test/", 1, 20)
	if len(ck.sleeps) == 0 || ck.sleeps[0] != 10*time.Second {
		t.Fatalf("capped sleeps %v", ck.sleeps)
	}
}

func TestCrawlCancelAndWall(t *testing.T) {
	srv := site(map[string]string{"/": `<a href="/a">a</a>`, "/a": "a"}, "")
	defer srv.Close()
	c, _, _ := crawler(newHarness(srv))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := c.Crawl(ctx, "http://site.test/", 1, 20)
	if err != nil || res.Pages != 0 || res.Stopped == "" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestCrawlFileNames(t *testing.T) {
	used := map[string]bool{}
	name := func(raw string) string {
		u, _ := url.Parse(raw)
		return fileName(u, used)
	}
	if n := name("http://h.test/"); n != "index.txt" {
		t.Fatal(n)
	}
	if n := name("http://h.test/a/../b/%2e%2e/c d"); strings.ContainsAny(n, "/ ") || strings.Contains(n, "..") {
		t.Fatal(n)
	}
	a, b := name("http://h.test/p?x=1"), name("http://h.test/p?x=2")
	if a == b || a == name("http://h.test/p") {
		t.Fatalf("%s %s", a, b)
	}
	// a/b and a_b collide on the flat name: both survive
	x, y := name("http://h.test/a/b"), name("http://h.test/a_b")
	if x == y {
		t.Fatalf("%s %s", x, y)
	}
	long := name("http://h.test/" + strings.Repeat("z", 500))
	if len(long) > crawlNameCap+20 {
		t.Fatal(len(long))
	}
	if n := name("http://h.test/.."); strings.Contains(n, "..") || n == "" {
		t.Fatal(n)
	}
}

func TestNormalize(t *testing.T) {
	b, _ := url.Parse("http://H.test/dir/page")
	for in, want := range map[string]string{
		"../x#f": "http://h.test/x", "x": "http://h.test/dir/x", "https://H.test": "https://h.test/",
		"a.PDF": "", "javascript:1": "", "mailto:a@b.c": "", "//u@h.test/x": "",
	} {
		if got := Normalize(b, in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}
