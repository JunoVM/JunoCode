// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"fmt"
	"html"
	"net/url"
	"strings"
)

// ddghtml scrapes the HTML results page of DuckDuckGo (opt-in through
// web-search, never in the default list): keyless, parsed with the stdlib.
// A CAPTCHA page or a page without results fails, so the next backend runs.
type ddghtml struct {
	n int // numResults of the current search
}

func (d *ddghtml) Name() string { return "ddg-html" }

func (d *ddghtml) Build(query string, n int) Request {
	d.n = n
	return Request{
		Backend: "ddg-html",
		Method:  "POST",
		URL:     "https://html.duckduckgo.com/html/",
		Headers: map[string]string{
			"Accept":       "application/json, text/event-stream",
			"Content-Type": "application/x-www-form-urlencoded",
		},
		Body: []byte("q=" + url.QueryEscape(query)),
	}
}

func (d *ddghtml) Parse(rep Reply) (Output, error) {
	src := string(rep.Body)
	low := strings.ToLower(src)
	for _, marker := range []string{"captcha", "challenge-form", "unusual traffic", "complete the challenge"} {
		if strings.Contains(low, marker) {
			return Output{}, fmt.Errorf("captcha page")
		}
	}
	hits := parseDDGHTML(src)
	if d.n > 0 && len(hits) > d.n {
		hits = hits[:d.n]
	}
	if len(hits) == 0 {
		return Output{}, fmt.Errorf("no results")
	}
	text, err := hitsText(hits)
	if err != nil {
		return Output{}, err
	}
	return Output{Text: text}, nil
}

// parseDDGHTML walks the result links (a.result__a, with the uddg= redirect
// decoded) and their snippets (.result__snippet), skipping script and style
// blocks.
func parseDDGHTML(src string) []hit {
	src = cutBlock(src, "<script", "</script>")
	src = cutBlock(src, "<style", "</style>")
	var hits []hit
	for i := 0; i < len(src); {
		j := strings.Index(src[i:], "<a")
		if j < 0 {
			break
		}
		i += j
		end := tagEnd(src, i)
		if end < 0 {
			break
		}
		tag := src[i+1 : end]
		inner, next := "", end+1
		if k := strings.Index(src[end+1:], "</a>"); k >= 0 {
			inner = src[end+1 : end+1+k]
			next = end + 1 + k + len("</a>")
		}
		i = next
		class, _ := attr(tag, "class")
		switch {
		case hasToken(class, "result__a"):
			href, _ := attr(tag, "href")
			if link := ddgLink(href); link != "" {
				if title := plainText(inner); title != "" {
					hits = append(hits, hit{Title: title, URL: link})
				}
			}
		case hasToken(class, "result__snippet"):
			if len(hits) > 0 {
				if text := plainText(inner); text != "" {
					hits[len(hits)-1].Text = text
				}
			}
		}
	}
	return hits
}

// ddgLink unwraps DuckDuckGo's /l/?uddg= redirect; other absolute links
// pass through and relative ones (help, ads) are dropped.
func ddgLink(href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if q := u.Query().Get("uddg"); q != "" {
		if in, err := url.Parse(q); err == nil && (in.Scheme == "http" || in.Scheme == "https") {
			return in.String()
		}
		return ""
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.String()
	}
	return ""
}

// cutBlock drops every <open>…</close> block (case-insensitive).
func cutBlock(src, open, close string) string {
	for {
		i := indexFold(src, open)
		if i < 0 {
			return src
		}
		j := indexFold(src[i:], close)
		if j < 0 {
			return src[:i]
		}
		src = src[:i] + src[i+j+len(close):]
	}
}

// indexFold is strings.Index with ASCII case folded out of the way. When
// lowering cannot change the byte length the indexes map one to one; the
// slow path covers the rare rune that grows (non-ASCII, not tags).
func indexFold(s, sub string) int {
	if lo := strings.ToLower(s); len(lo) == len(s) {
		return strings.Index(lo, strings.ToLower(sub))
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

// hasToken reports whether the class attribute holds the whitespace-
// separated token.
func hasToken(class, token string) bool {
	for _, c := range strings.Fields(class) {
		if c == token {
			return true
		}
	}
	return false
}

// plainText strips the tags of one link's inner HTML and collapses the
// whitespace.
func plainText(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		j := strings.IndexByte(s[i:], '<')
		if j < 0 {
			out.WriteString(s[i:])
			break
		}
		out.WriteString(s[i : i+j])
		end := tagEnd(s, i+j)
		if end < 0 {
			break
		}
		i = end + 1
	}
	return strings.Join(strings.Fields(html.UnescapeString(out.String())), " ")
}

func init() {
	register("ddg-html", nil, func() Backend { return &ddghtml{} })
}
