package main

import (
	"strings"
	"testing"
)

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestCtxMeter(t *testing.T) {
	for pct, want := range map[int]string{0: "▯▯▯▯▯▯▯▯▯▯", 50: "▮▮▮▮▮▯▯▯▯▯", 100: "▮▮▮▮▮▮▮▮▮▮", 30: "▮▮▮▯▯▯▯▯▯▯"} {
		if g := ctxMeter(pct); g != want {
			t.Fatalf("%d%%: %q", pct, g)
		}
	}
}

func TestBarText(t *testing.T) {
	b := barInfo{Model: "m1", Dir: "/w/proj", Branch: "main", Prompt: 6000, Window: 20000, Cells: 1, MaxCells: 4, Approve: "write"}
	want := "m1 · proj (main) · ctx ▮▮▮▯▯▯▯▯▯▯ 30% · slots 1/4 · approve? y/n/a · auto off · :help"
	if g := barText(b, 200); g != want {
		t.Fatalf("got %q", g)
	}
	if g := barText(b, 10); g != string([]rune(want)[:10]) {
		t.Fatalf("trunc %q", g)
	}
	if g := barText(barInfo{Dir: "/x"}, 80); g != "x · auto off · :help" {
		t.Fatalf("min %q", g)
	}
	// narrow: plain percentage
	if g := barText(b, 59); !contains(g, "ctx 30%") || contains(g, "▮") {
		t.Fatalf("narrow %q", g)
	}
	// no approval, no hint; cost only when known
	b.Approve = ""
	if g := barText(b, 200); contains(g, "approve") || contains(g, "$") {
		t.Fatalf("plain %q", g)
	}
	b.Cost = 1.5
	if g := barText(b, 200); !contains(g, "$1.50") {
		t.Fatalf("cost %q", g)
	}
	b.Auto = "on"
	if g := barText(b, 200); !contains(g, "auto on") {
		t.Fatalf("auto %q", g)
	}
}

// e·c carries ·s only when a stream was resent; stalls alone still show.
func TestBarTextStalls(t *testing.T) {
	b := barInfo{Dir: "/x", Window: 20000, Prompt: 10000, Elides: 2, Compacts: 1, Stalls: 3}
	if g := barText(b, 200); !contains(g, "e2·c1·s3") {
		t.Fatalf("wide %q", g)
	}
	if g := barText(b, 50); !contains(g, "ctx 50% e2·c1·s3") {
		t.Fatalf("narrow %q", g)
	}
	b.Stalls = 0
	if g := barText(b, 200); !contains(g, "e2·c1") || contains(g, "·s") {
		t.Fatalf("no stalls %q", g)
	}
	if g := barText(b, 50); !contains(g, "ctx 50% e2·c1") || contains(g, "·s") {
		t.Fatalf("narrow no stalls %q", g)
	}
	b.Elides, b.Compacts, b.Stalls = 0, 0, 4
	if g := barText(b, 200); !contains(g, "e0·c0·s4") {
		t.Fatalf("stalls alone %q", g)
	}
	if g := barText(barInfo{Dir: "/x", Window: 100, Prompt: 50}, 200); contains(g, "e0") || contains(g, "s0") {
		t.Fatalf("all zero %q", g)
	}
}
