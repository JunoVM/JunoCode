// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/JunoVM/go"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

// fakeJuno is a juno stand-in: it logs every call and answers probe with
// line, anything else with an ok reply.
func fakeJuno(t *testing.T, line string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "juno"), filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_JUNO_LOG"
case "$1" in
probe) printf '%s\n' "$FAKE_JUNO_PROBE" ;;
*) printf '{"ok":true}\n' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_JUNO_LOG", log)
	t.Setenv("FAKE_JUNO_PROBE", line)
	return bin, log
}

// cellIDMapCfg is the config of a full-idmap session against bin.
func cellIDMapCfg(bin string) store.Config {
	cfg := store.DefaultConfig()
	cfg.CellIDMap = "full"
	cfg.JunoBin = bin
	return cfg
}

// cellIDMapEnv is the session environment of that config.
func cellIDMapEnv(t *testing.T, cfg store.Config, bin string) *Env {
	return &Env{Dirs: store.Dirs{Data: t.TempDir()}, Cfg: cfg, Juno: &junogo.Juno{Bin: bin}}
}

// checkCellIDMap follows juno probe's multi-id line: only "available" is
// accepted, an absent line is refused too.
func TestCheckCellIDMap(t *testing.T) {
	for _, tc := range []struct {
		line string
		err  string // "" = accepted
	}{
		{"multi-id maps (idmap = full): available (subuid 100000+65536)", ""},
		{"multi-id maps (idmap = full): unavailable (no subuid range for uid 1000 in /etc/subuid)", "unavailable"},
		{"", "no multi-id maps line"},
	} {
		bin, _ := fakeJuno(t, tc.line)
		err := checkCellIDMap(context.Background(), cellIDMapCfg(bin))
		if tc.err == "" {
			if err != nil {
				t.Errorf("probe %q: %v", tc.line, err)
			}
			continue
		}
		var pe *proto.Error
		if !errors.As(err, &pe) || pe.Code != proto.ErrInvalid || !strings.Contains(pe.Msg, tc.err) {
			t.Errorf("probe %q: err = %v", tc.line, err)
		}
	}
}

// cell-idmap = full runs the probe at session start and the cell is never
// started when the probe reports no subuid range.
func TestCellIDMapFullRefusedAtStart(t *testing.T) {
	bin, log := fakeJuno(t, "multi-id maps (idmap = full): unavailable (no subuid range for uid 1000 in /etc/subuid)")
	cfg := cellIDMapCfg(bin)
	_, err := Create(context.Background(), cellIDMapEnv(t, cfg, bin),
		CreateParams{Kind: "agent", Cwd: t.TempDir()})
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.ErrInvalid ||
		!strings.Contains(pe.Msg, "cell-idmap = full") || !strings.Contains(pe.Msg, "unavailable") {
		t.Fatalf("err = %v", err)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "probe") {
		t.Fatalf("probe not run: %s", b)
	}
	if strings.Contains(string(b), "run ") {
		t.Fatalf("cell started anyway: %s", b)
	}
}

// With a subuid range the session starts, and the cell gets the configured
// root, idmap and egress options.
func TestCellIDMapFullStarts(t *testing.T) {
	bin, log := fakeJuno(t, "multi-id maps (idmap = full): available (subuid 100000+65536)")
	cfg := cellIDMapCfg(bin)
	cfg.CellRoot = "overlay"
	cfg.CellEgress = []string{"deb.debian.org:443"}
	s, err := Create(context.Background(), cellIDMapEnv(t, cfg, bin),
		CreateParams{Kind: "agent", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill(true)
	b, _ := os.ReadFile(log)
	var run string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "run ") {
			run = l
		}
	}
	for _, want := range []string{"--root overlay", "--idmap full", "--egress-proxy-allow deb.debian.org:443"} {
		if !strings.Contains(run, want) {
			t.Errorf("run line lacks %q: %s", want, run)
		}
	}
}

// A juno that cannot be probed is a clear error at session start, not a
// cell that starts anyway.
func TestCellIDMapFullProbeMissing(t *testing.T) {
	cfg := cellIDMapCfg("/nonexistent/juno")
	err := checkCellIDMap(context.Background(), cfg)
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.ErrInvalid || !strings.Contains(pe.Msg, "probe") {
		t.Fatalf("err = %v", err)
	}
}
