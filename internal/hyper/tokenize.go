// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package hyper is a deterministic recall index over a workspace: BM25 on
// its files and on past session turns, boosted by PageRank over the
// references between them. No model and no embeddings.
package hyper

import (
	"strings"
	"unicode"
)

var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be but by for from has have if in into is it its no not of on or
		so such that the their then there these this to was were will with you your we our can do does did`) {
		stopwords[w] = true
	}
}

func identRune(r rune) bool {
	return r == '_' || r == '.' || r == '/' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// splitCamel splits at lower->Upper and at the end of an upper run
// (HTTPServer -> HTTP, Server).
func splitCamel(s string) []string {
	rs := []rune(s)
	var out []string
	start := 0
	for i := 1; i < len(rs); i++ {
		cut := unicode.IsLower(rs[i-1]) && unicode.IsUpper(rs[i]) ||
			unicode.IsUpper(rs[i-1]) && unicode.IsUpper(rs[i]) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
		if cut {
			out = append(out, string(rs[start:i]))
			start = i
		}
	}
	return append(out, string(rs[start:]))
}

// Tokenize lowercases s, keeps each identifier whole and also splits it on
// _ . / and camelCase; stopwords and single characters are dropped.
func Tokenize(s string) []string {
	var out []string
	emit := func(t string) {
		if len([]rune(t)) < 2 || stopwords[t] {
			return
		}
		out = append(out, t)
	}
	run := func(r string) {
		r = strings.Trim(r, "._/")
		if r == "" {
			return
		}
		var parts []string
		for _, seg := range strings.FieldsFunc(r, func(c rune) bool { return c == '_' || c == '.' || c == '/' }) {
			for _, p := range splitCamel(seg) {
				parts = append(parts, strings.ToLower(p))
			}
		}
		whole := strings.ToLower(r)
		if len(parts) != 1 || parts[0] != whole {
			emit(whole)
		}
		for _, p := range parts {
			emit(p)
		}
	}
	start := -1
	for i, c := range s {
		if identRune(c) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			run(s[start:i])
			start = -1
		}
	}
	if start >= 0 {
		run(s[start:])
	}
	return out
}
