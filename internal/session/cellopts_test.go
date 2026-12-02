// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
)

// The juno options of the agent cell follow cell-root, cell-idmap and
// cell-egress. Off (the defaults) they are the options of before, and only
// the session cell takes the idmap and the egress allowlist: slots and
// child cells inherit the root kind alone.
func TestCellOpts(t *testing.T) {
	def := store.DefaultConfig()
	ov := def
	ov.CellRoot = "overlay"
	full := ov
	full.CellIDMap = "full"
	eg := full
	eg.CellEgress = []string{"deb.debian.org:80", "deb.debian.org:443"}

	for _, tc := range []struct {
		name string
		cfg  store.Config
		root string // the --root every agent cell gets
		// the session cell additionally gets these, in order
		want []string
		none []string // never in the session cell's own options
	}{
		{"default", def, "--root host-ro", nil,
			[]string{"--idmap", "--egress-proxy-allow"}},
		{"overlay", ov, "--root overlay --layer /", nil,
			[]string{"--idmap", "--egress-proxy-allow"}},
		{"idmap", full, "--root overlay --layer /", []string{"--idmap full"},
			[]string{"--egress-proxy-allow"}},
		{"egress", eg, "--root overlay --layer /",
			[]string{"--idmap full", "--egress-proxy-allow deb.debian.org:80",
				"--egress-proxy-allow deb.debian.org:443"}, nil},
	} {
		j := &junoSandbox{env: &Env{Cfg: tc.cfg}, ws: "/w"}
		pool := &slotPool{j: j, disk: 1 << 30}
		session := strings.Join(append(j.opts(false), j.sessionOpts()...), " ")
		child := strings.Join(j.opts(true), " ")
		fetch := strings.Join(j.proxyOpts("/bin/junocode", []string{"93.184.216.34:443"}), " ")
		slot := strings.Join(pool.slotSpec("s1"), " ")
		for _, o := range append([]string{tc.root}, tc.want...) {
			if !strings.Contains(session, o) {
				t.Errorf("%s: session cell lacks %q in %s", tc.name, o, session)
			}
		}
		for _, o := range tc.none {
			if strings.Contains(session, o) {
				t.Errorf("%s: session cell has %q in %s", tc.name, o, session)
			}
		}
		for _, pair := range [][2]string{{"child", child}, {"fetch", fetch}, {"slot", slot}} {
			if !strings.Contains(pair[1], tc.root) {
				t.Errorf("%s: %s lacks %q in %s", tc.name, pair[0], tc.root, pair[1])
			}
			if strings.Contains(pair[1], "--idmap") {
				t.Errorf("%s: %s has an idmap in %s", tc.name, pair[0], pair[1])
			}
		}
		for _, pair := range [][2]string{{"child", child}, {"slot", slot}} {
			if strings.Contains(pair[1], "--egress-proxy-allow") {
				t.Errorf("%s: %s has cell-egress in %s", tc.name, pair[0], pair[1])
			}
		}
		if !strings.Contains(fetch, "--egress-proxy-allow 93.184.216.34:443") {
			t.Errorf("%s: fetch lost its own allowlist: %s", tc.name, fetch)
		}
		if strings.Contains(fetch, "deb.debian.org") {
			t.Errorf("%s: fetch took cell-egress: %s", tc.name, fetch)
		}
	}
}

// The default options are the ones every agent cell got before the cell
// keys existed.
func TestCellOptsDefaultExact(t *testing.T) {
	j := &junoSandbox{env: &Env{Cfg: store.DefaultConfig()}, ws: "/w"}
	got := strings.Join(append(j.opts(false), j.sessionOpts()...), " ")
	want := "--preset agent --root host-ro --cwd /w --env HOME=/tmp " +
		"--bind /w:/w --landlock-rw /w --user 1000:1000"
	if got != want {
		t.Fatalf("default options:\n got %s\nwant %s", got, want)
	}
}
