// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

// Reclaiming the cells a dead daemon left behind: the fake juno records
// what the new daemon asks it to remove.

import (
	"testing"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/session"
	"github.com/JunoVM/junocode/internal/store"
)

// startReclaim starts a server over the fake juno with the given records in
// the store, so Listen runs the reclaim.
func startReclaim(t *testing.T, f *fakeJuno, cfg store.Config, metas ...store.Meta) *Server {
	t.Helper()
	dirs := isolate(t)
	for _, m := range metas {
		if err := dirs.SaveMeta(m); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	return s
}

// An orphan cell and a stale route cell are removed; the cell of a session
// in the store and cells that are not ours stay.
func TestReclaimRemovesOrphanCells(t *testing.T) {
	f := newFakeJuno(t)
	f.cells(t, "jc-deadbeef", "jc-00000000", "jc-llm", "web")
	startReclaim(t, f, routeCfg(t, f),
		store.Meta{ID: "deadbeef", Kind: "agent", Cell: "jc-deadbeef", State: "exited", Created: 1})
	for _, gone := range []string{"jc-00000000", "jc-llm"} {
		if !f.removed(t, gone) {
			t.Fatalf("%s kept: %v", gone, f.calls(t))
		}
	}
	for _, keep := range []string{"jc-deadbeef", "web"} {
		if f.removed(t, keep) {
			t.Errorf("%s removed: %v", keep, f.calls(t))
		}
	}
}

// A cell of a session the store still lists as running is left alone.
func TestReclaimLeavesRunningSessionCell(t *testing.T) {
	f := newFakeJuno(t)
	f.cells(t, "jc-deadbeef", "jc-00000000")
	dirs := isolate(t)
	if err := dirs.SaveMeta(store.Meta{ID: "deadbeef", Kind: "agent", Cell: "jc-deadbeef",
		State: "running", Created: 1}); err != nil {
		t.Fatal(err)
	}
	s := &Server{dirs: dirs, env: &session.Env{Juno: &junogo.Juno{Bin: f.bin}, Cfg: routeCfg(t, f)}}
	s.reclaim(dirs.LoadMetas())
	if !f.removed(t, "jc-00000000") {
		t.Fatalf("orphan kept: %v", f.calls(t))
	}
	if f.removed(t, "jc-deadbeef") {
		t.Fatalf("running session cell removed: %v", f.calls(t))
	}
}

// A route cell of a configuration that starts no route is an orphan too.
func TestReclaimRemovesUnconfiguredRouteCell(t *testing.T) {
	f := newFakeJuno(t)
	f.cells(t, "jc-llm")
	cfg := routeCfg(t, f)
	cfg.Provider = "mock"
	startReclaim(t, f, cfg)
	if !f.removed(t, "jc-llm") {
		t.Fatalf("unused route cell kept: %v", f.calls(t))
	}
}
