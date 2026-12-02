// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package hyper

import (
	"math"
	"sort"
)

const (
	bm25K1 = 1.2
	bm25B  = 0.75
	damp   = 0.85
	prIter = 30
	alpha  = 0.5
)

// PageRank runs iters rounds of power iteration; out[i] lists the targets of
// node i. Dangling nodes spread their rank evenly. The result sums to 1.
func PageRank(n int, out [][]int, d float64, iters int) []float64 {
	p := make([]float64, n)
	if n == 0 {
		return p
	}
	for i := range p {
		p[i] = 1 / float64(n)
	}
	for it := 0; it < iters; it++ {
		q := make([]float64, n)
		dang := 0.0
		for i := 0; i < n; i++ {
			if len(out[i]) == 0 {
				dang += p[i]
				continue
			}
			share := d * p[i] / float64(len(out[i]))
			for _, j := range out[i] {
				q[j] += share
			}
		}
		base := (1-d)/float64(n) + d*dang/float64(n)
		for i := range q {
			q[i] += base
		}
		p = q
	}
	return p
}

// bmDoc is one document as the scorer sees it.
type bmDoc struct {
	tf  map[string]float64
	len float64
}

// bm25 scores every document that holds at least one query term.
func bm25(docs []bmDoc, query []string) []float64 {
	n := float64(len(docs))
	scores := make([]float64, len(docs))
	if n == 0 {
		return scores
	}
	avg := 0.0
	for _, d := range docs {
		avg += d.len
	}
	avg /= n
	if avg == 0 {
		avg = 1
	}
	seen := map[string]bool{}
	for _, t := range query {
		if seen[t] {
			continue
		}
		seen[t] = true
		df := 0.0
		for _, d := range docs {
			if d.tf[t] > 0 {
				df++
			}
		}
		if df == 0 {
			continue
		}
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for i, d := range docs {
			f := d.tf[t]
			if f == 0 {
				continue
			}
			scores[i] += idf * f * (bm25K1 + 1) / (f + bm25K1*(1-bm25B+bm25B*d.len/avg))
		}
	}
	return scores
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
