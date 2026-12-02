// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

// What session.list reports as the cells of a session: the fake juno's ps
// decides what exists.

import (
	"testing"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

// The reply carries each session's own jc-<id> cells; a route cell and a
// cell of nobody belong to no session, and a session with no cells gets no
// field.
func TestListReportsSessionCells(t *testing.T) {
	f := newFakeJuno(t)
	f.cells(t, "jc-deadbeef", "jc-deadbeef-n1", "jc-llm", "web")
	cfg := store.DefaultConfig()
	cfg.JunoBin = f.bin
	s := startReclaim(t, f, cfg,
		store.Meta{ID: "deadbeef", Kind: "shell", Cwd: "/", Cell: "jc-deadbeef", State: "exited", Created: 1},
		store.Meta{ID: "00000000", Kind: "shell", Cwd: "/", Cell: "jc-00000000", State: "exited", Created: 2})
	c, err := proto.Dial(s.dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, _, err := c.Call(proto.Request{Op: "session.list"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Sessions) != 2 {
		t.Fatalf("%+v", r.Sessions)
	}
	got := r.Sessions[0].CellNames
	if len(got) != 2 || got[0] != "jc-deadbeef" || got[1] != "jc-deadbeef-n1" {
		t.Fatalf("cell_names = %v", got)
	}
	if n := r.Sessions[1].CellNames; len(n) != 0 {
		t.Fatalf("cell_names = %v", n)
	}
}
