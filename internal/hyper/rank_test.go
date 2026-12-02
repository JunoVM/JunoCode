// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package hyper

import (
	"math"
	"reflect"
	"testing"
)

func TestTokenize(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"parseHTTPRequest", []string{"parsehttprequest", "parse", "http", "request"}},
		{"internal/agent/tools.go", []string{"internal/agent/tools.go", "internal", "agent", "tools", "go"}},
		{"snake_case_name", []string{"snake_case_name", "snake", "case", "name"}},
		{"The quick fox, and a dog.", []string{"quick", "fox", "dog"}},
		{"Index", []string{"index"}},
	}
	for _, c := range cases {
		if got := Tokenize(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Tokenize(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestBM25Order(t *testing.T) {
	texts := []string{
		"alpha beta gamma",
		"alpha alpha alpha delta",
		"gamma delta epsilon zeta eta theta iota kappa",
		"beta beta unrelated words here",
		"nothing relevant at all",
	}
	var docs []bmDoc
	for _, s := range texts {
		d := bmDoc{tf: map[string]float64{}}
		for _, tk := range Tokenize(s) {
			d.tf[tk]++
			d.len++
		}
		docs = append(docs, d)
	}
	sc := bm25(docs, Tokenize("alpha gamma"))
	if !(sc[0] > sc[1] && sc[1] > sc[2] && sc[2] > 0 && sc[3] == 0 && sc[4] == 0) {
		t.Fatalf("order wrong: %v", sc)
	}
}

func TestPageRank(t *testing.T) {
	out := [][]int{{1, 2}, {2}, {0}, {2}}
	want := []float64{0.37252675565859483, 0.19582394538294912, 0.39414929895845585, 0.0375}
	got := PageRank(4, out, 0.85, 30)
	sum := 0.0
	for i := range want {
		sum += got[i]
		if math.Abs(got[i]-want[i]) > 1e-6 {
			t.Errorf("node %d: %v want %v", i, got[i], want[i])
		}
	}
	if math.Abs(sum-1) > 1e-9 {
		t.Errorf("sum %v", sum)
	}
	cyc := PageRank(4, [][]int{{1}, {2}, {3}, {0}}, 0.85, 30)
	for _, v := range cyc {
		if math.Abs(v-0.25) > 1e-6 {
			t.Errorf("cycle: %v", cyc)
		}
	}
}
