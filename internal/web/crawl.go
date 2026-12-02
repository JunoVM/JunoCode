// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"context"
	"crypto/sha1"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	CrawlMaxDepth    = 2
	CrawlMaxPages    = 50
	CrawlWall        = 5 * time.Minute
	crawlMinDelay    = time.Second
	crawlMaxDelay    = 10 * time.Second
	crawlNameCap     = 80
	crawlSkipListCap = 40
)

var binExt = map[string]bool{}

func init() {
	for _, e := range strings.Fields("png jpg jpeg gif webp svg ico bmp tif tiff pdf zip gz tgz bz2 xz 7z rar tar " +
		"mp3 mp4 m4a ogg oga ogv webm avi mov mkv flac wav exe dll so iso dmg deb rpm apk msi bin woff woff2 ttf otf eot " +
		"doc docx xls xlsx ppt pptx odt ods odp css js map") {
		binExt[e] = true
	}
}

// Crawler fetches pages of one host breadth-first through Fetch.
type Crawler struct {
	Fetch *Fetcher
	// Write stores one file under the crawl dir (name relative to it).
	Write func(name string, data []byte) error
	// Now and Sleep are the clock; nil: real time.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	// Wall bounds the whole crawl; 0: CrawlWall.
	Wall time.Duration
}

// Skip is one URL that was not stored.
type Skip struct{ URL, Why string }

// CrawlResult is the summary handed to the model.
type CrawlResult struct {
	Pages   int
	Files   map[string]string // url -> file name
	Order   []string          // urls in fetch order
	Skipped []Skip
	More    int // skips beyond the listed ones
	Stopped string
}

func (c *Crawler) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Crawler) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var mdLink = regexp.MustCompile(`\]\((https?://[^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)`)

// Normalize drops the fragment and resolves ref against base; "" when it is
// not a followable http(s) page link.
func Normalize(base *url.URL, ref string) string {
	u, err := base.Parse(strings.TrimSpace(ref))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	u.Fragment = ""
	u.Host = strings.ToLower(u.Host)
	if u.Path == "" {
		u.Path = "/"
	}
	if e := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), ".")); binExt[e] {
		return ""
	}
	return u.String()
}

// Crawl fetches seed and the pages it links to on the same host, up to depth
// levels and maxPages requests.
func (c *Crawler) Crawl(ctx context.Context, seed string, depth, maxPages int) (*CrawlResult, error) {
	su, err := c.Fetch.Check(seed)
	if err != nil {
		return nil, err
	}
	if depth < 0 || depth > CrawlMaxDepth || maxPages < 1 || maxPages > CrawlMaxPages {
		return nil, fmt.Errorf("depth must be 0..%d and max_pages 1..%d", CrawlMaxDepth, CrawlMaxPages)
	}
	host := strings.ToLower(su.Hostname())
	same := func(h string) bool { return strings.EqualFold(h, host) }
	wall := c.Wall
	if wall == 0 {
		wall = CrawlWall
	}
	ctx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()

	res := &CrawlResult{Files: map[string]string{}}
	skip := func(u, why string) {
		if len(res.Skipped) < crawlSkipListCap {
			res.Skipped = append(res.Skipped, Skip{u, why})
		} else {
			res.More++
		}
	}
	type item struct {
		u string
		d int
	}
	start := Normalize(su, su.String())
	seen := map[string]bool{start: true}
	queue := []item{{start, 0}}
	names := map[string]bool{}
	var last time.Time
	attempts, offHost := 0, 0
	for len(queue) > 0 && attempts < maxPages {
		it := queue[0]
		queue = queue[1:]
		if ctx.Err() != nil {
			res.Stopped = stopWhy(ctx)
			break
		}
		pu, _ := url.Parse(it.u)
		delay := crawlMinDelay
		if d := c.Fetch.CrawlDelay(ctx, pu); d > delay {
			delay = min(d, crawlMaxDelay)
		}
		if !last.IsZero() {
			if wait := last.Add(delay).Sub(c.now()); wait > 0 {
				if c.sleep(ctx, wait) != nil {
					res.Stopped = stopWhy(ctx)
					break
				}
			}
		}
		last = c.now()
		attempts++
		fu, txt, err := c.Fetch.Page(ctx, it.u, same)
		if err != nil {
			skip(it.u, err.Error())
			continue
		}
		if f := Normalize(fu, fu.String()); f != it.u {
			if seen[f] {
				skip(it.u, "redirects to a page already seen")
				continue
			}
			seen[f] = true
		}
		name := fileName(fu, names)
		body := "source: " + fu.String() + "\n\n" + txt + "\n"
		if err := c.Write(name, []byte(body)); err != nil {
			return res, fmt.Errorf("write %s: %v", name, err)
		}
		res.Pages++
		res.Files[it.u] = name
		res.Order = append(res.Order, it.u)
		if it.d >= depth {
			continue
		}
		for _, m := range mdLink.FindAllStringSubmatch(txt, -1) {
			n := Normalize(fu, m[1])
			nu, _ := url.Parse(n)
			switch {
			case n == "" || seen[n]:
			case !same(nu.Hostname()):
				offHost++
			default:
				seen[n] = true
				queue = append(queue, item{n, it.d + 1})
			}
		}
	}
	if res.Stopped == "" && len(queue) > 0 && attempts >= maxPages {
		res.Stopped = fmt.Sprintf("max_pages reached, %d links not fetched", len(queue))
	}
	if offHost > 0 {
		skip(fmt.Sprintf("(%d links)", offHost), "other host")
	}
	return res, nil
}

func stopWhy(ctx context.Context) string {
	if ctx.Err() == context.DeadlineExceeded {
		return "time limit reached"
	}
	return "cancelled"
}

// Index renders index.md for a crawl.
func (r *CrawlResult) Index(seed string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Crawl of %s\n\n", seed)
	for _, u := range r.Order {
		fmt.Fprintf(&b, "- %s -> %s\n", u, r.Files[u])
	}
	return b.String()
}

// fileName derives a safe, unique, flat file name from u's path and query.
func fileName(u *url.URL, used map[string]bool) string {
	var segs []string
	for _, s := range strings.Split(u.Path, "/") {
		s = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
				return r
			}
			return '_'
		}, s)
		s = strings.Trim(s, ".")
		if s != "" {
			segs = append(segs, s)
		}
	}
	base := strings.Join(segs, "_")
	if base == "" {
		base = "index"
	}
	sum := fmt.Sprintf("%x", sha1.Sum([]byte(u.String())))[:8]
	if len(base) > crawlNameCap {
		base = base[:crawlNameCap] + "-" + sum
	} else if u.RawQuery != "" {
		base += "-" + sum
	}
	n := base + ".txt"
	for i := 2; used[n]; i++ {
		n = fmt.Sprintf("%s-%s-%d.txt", base, sum, i)
	}
	used[n] = true
	return n
}

// Summary is the tool result: counts and reasons, never page contents.
func (r *CrawlResult) Summary(dir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "crawled %d pages into %s (index: %s/index.md)\n", r.Pages, dir, dir)
	if r.Stopped != "" {
		fmt.Fprintf(&b, "stopped: %s\n", r.Stopped)
	}
	if len(r.Skipped) > 0 {
		fmt.Fprintf(&b, "skipped %d:\n", len(r.Skipped)+r.More)
		for _, s := range r.Skipped {
			fmt.Fprintf(&b, "- %s: %s\n", s.URL, oneLine(s.Why, 160))
		}
		if r.More > 0 {
			fmt.Fprintf(&b, "- ... and %d more\n", r.More)
		}
	}
	return b.String()
}
