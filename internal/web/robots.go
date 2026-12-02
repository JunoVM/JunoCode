// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"strconv"
	"strings"
	"time"
)

// UserAgent is sent with every request and matched in robots.txt.
const UserAgent = "junocode-fetch"

type rule struct {
	allow bool
	pat   string
}

// Robots is the rule set that applies to UserAgent.
type Robots struct {
	rules []rule
	delay time.Duration // Crawl-delay
}

// ParseRobots picks the group naming UserAgent, else the "*" group.
func ParseRobots(body string) *Robots {
	type group struct {
		agents []string
		rules  []rule
		delay  time.Duration
	}
	var groups []*group
	var cur *group
	inRules := false
	for _, line := range strings.Split(body, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if cur == nil || inRules {
				cur = &group{}
				groups = append(groups, cur)
				inRules = false
			}
			cur.agents = append(cur.agents, strings.ToLower(v))
		case "crawl-delay":
			if cur != nil {
				if d, err := strconv.ParseFloat(v, 64); err == nil && d > 0 && d < 3600 {
					cur.delay = time.Duration(d * float64(time.Second))
				}
				inRules = true
			}
		case "allow", "disallow":
			if cur == nil {
				continue
			}
			inRules = true
			if v != "" {
				cur.rules = append(cur.rules, rule{k == "allow", v})
			}
		}
	}
	var star, own *group
	for _, g := range groups {
		for _, a := range g.agents {
			if a == "*" {
				star = g
			} else if a != "" && strings.Contains(UserAgent, a) {
				own = g
			}
		}
	}
	if own == nil {
		own = star
	}
	if own == nil {
		return &Robots{}
	}
	return &Robots{rules: own.rules, delay: own.delay}
}

// Allowed reports whether path (with query) may be fetched: the longest
// matching rule wins, allow on a tie.
func (r *Robots) Allowed(path string) bool {
	best, ok := -1, true
	for _, ru := range r.rules {
		if !match(ru.pat, path) {
			continue
		}
		if n := len(ru.pat); n > best || n == best && ru.allow {
			best, ok = n, ru.allow
		}
	}
	return ok
}

// match: pattern is a prefix; * is any run, a trailing $ anchors the end.
func match(pat, s string) bool {
	end := strings.HasSuffix(pat, "$")
	if end {
		pat = pat[:len(pat)-1]
	}
	parts := strings.Split(pat, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i, p := range parts[1:] {
		last := i == len(parts)-2
		if last && end {
			return strings.HasSuffix(s, p) || p == ""
		}
		j := strings.Index(s, p)
		if j < 0 {
			return false
		}
		s = s[j+len(p):]
	}
	return !end || s == ""
}
