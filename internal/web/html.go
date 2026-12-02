// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"bytes"
	"html"
	"net/url"
	"strings"
)

var blockTags = map[string]int{
	"p": 2, "div": 1, "br": 1, "h1": 2, "h2": 2, "h3": 2, "h4": 2, "h5": 2, "h6": 2,
	"ul": 2, "ol": 2, "li": 1, "tr": 1, "table": 2, "pre": 2, "blockquote": 2, "section": 1,
	"article": 1, "header": 1, "footer": 1, "nav": 1, "hr": 1, "dl": 1, "dt": 1, "dd": 1, "title": 2,
}

var skipTags = map[string]bool{"script": true, "style": true, "template": true, "svg": true, "noscript": true}

// HTMLToText strips markup; scripts and styles are dropped and links keep
// their target as [text](url), resolved against base.
func HTMLToText(src string, base *url.URL) string {
	var out bytes.Buffer
	type link struct {
		href string
		at   int
	}
	var links []link
	space := false
	nl := func(n int) {
		b := out.Bytes()
		t := bytes.TrimRight(b, " ")
		have := 0
		for i := len(t) - 1; i >= 0 && t[i] == '\n'; i-- {
			have++
		}
		if len(t) == 0 {
			return
		}
		out.Truncate(len(t))
		for ; have < n; have++ {
			out.WriteByte('\n')
		}
		space = false
	}
	text := func(s string) {
		for _, r := range s {
			if r == ' ' || r == '\n' || r == '\t' || r == '\r' || r == '\f' || r == 0xa0 {
				space = true
				continue
			}
			if space && out.Len() > 0 {
				if b := out.Bytes(); b[len(b)-1] != '\n' {
					out.WriteByte(' ')
				}
			}
			space = false
			out.WriteRune(r)
		}
	}
	i := 0
	for i < len(src) {
		j := strings.IndexByte(src[i:], '<')
		if j < 0 {
			text(html.UnescapeString(src[i:]))
			break
		}
		text(html.UnescapeString(src[i : i+j]))
		i += j
		if strings.HasPrefix(src[i:], "<!--") {
			e := strings.Index(src[i+4:], "-->")
			if e < 0 {
				break
			}
			i += 4 + e + 3
			continue
		}
		end := tagEnd(src, i)
		if end < 0 {
			break
		}
		tag := src[i+1 : end]
		i = end + 1
		closing := strings.HasPrefix(tag, "/")
		tag = strings.TrimPrefix(tag, "/")
		name := tag
		if k := strings.IndexAny(tag, " \t\r\n/"); k >= 0 {
			name = tag[:k]
		}
		name = strings.ToLower(name)
		if name == "" || name[0] == '!' || name[0] == '?' {
			continue
		}
		if !closing && skipTags[name] {
			low := strings.ToLower(src[i:])
			e := strings.Index(low, "</"+name)
			if e < 0 {
				break
			}
			i += e
			continue
		}
		if n, ok := blockTags[name]; ok {
			nl(n)
			if name == "li" && !closing {
				out.WriteString("- ")
			}
		}
		if name == "a" {
			if closing {
				if len(links) > 0 {
					l := links[len(links)-1]
					links = links[:len(links)-1]
					s := out.String()
					label := strings.TrimSpace(s[l.at:])
					if l.href != "" && label != "" {
						out.Truncate(l.at)
						out.WriteString("[" + label + "](" + l.href + ")")
					}
				}
			} else {
				h := ""
				if v, ok := attr(tag, "href"); ok {
					h = resolve(base, v)
				}
				if space && out.Len() > 0 && out.Bytes()[out.Len()-1] != '\n' {
					out.WriteByte(' ')
				}
				space = false
				links = append(links, link{h, out.Len()})
			}
		}
	}
	res := strings.TrimSpace(out.String())
	for strings.Contains(res, "\n\n\n") {
		res = strings.ReplaceAll(res, "\n\n\n", "\n\n")
	}
	return res
}

// tagEnd finds the '>' closing the tag at i, skipping quoted values.
func tagEnd(s string, i int) int {
	var q byte
	for k := i + 1; k < len(s); k++ {
		c := s[k]
		switch {
		case q != 0:
			if c == q {
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == '>':
			return k
		}
	}
	return -1
}

func attr(tag, name string) (string, bool) {
	low := strings.ToLower(tag)
	for from := 0; ; {
		k := strings.Index(low[from:], name)
		if k < 0 {
			return "", false
		}
		k += from
		from = k + len(name)
		if k == 0 || !strings.ContainsRune(" \t\r\n", rune(low[k-1])) {
			continue
		}
		rest := strings.TrimLeft(tag[k+len(name):], " \t\r\n")
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		rest = strings.TrimLeft(rest[1:], " \t\r\n")
		if rest == "" {
			return "", true
		}
		if rest[0] == '"' || rest[0] == '\'' {
			e := strings.IndexByte(rest[1:], rest[0])
			if e < 0 {
				return html.UnescapeString(rest[1:]), true
			}
			return html.UnescapeString(rest[1 : 1+e]), true
		}
		if e := strings.IndexAny(rest, " \t\r\n"); e >= 0 {
			rest = rest[:e]
		}
		return html.UnescapeString(rest), true
	}
}

func resolve(base *url.URL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "#") {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.String()
}
