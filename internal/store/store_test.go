// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("# c\nprovider = mock:/x.json\nmodel=m1\nscrollback-lines = 50\njuno-bin = /b/juno\ndefault-policy = /p\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.Provider != "mock:/x.json" || c.Model != "m1" || c.ScrollbackLines != 50 ||
		c.JunoBin != "/b/juno" || c.DefaultPolicy != "/p" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"api-key = x\n", "nonsense\n", "scrollback-lines = 0\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if c, err := LoadConfig(filepath.Join(t.TempDir(), "none")); err != nil || c.Provider != "mock" {
		t.Fatal("missing file must give defaults")
	}
}

func TestConfigCellBackend(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("cell-backend = qemu\ncell-qemu-kernel = /boot/k\ncell-qemu-initrd = /i/initrd.img\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.CellBackend != "qemu" || c.CellQemuKernel != "/boot/k" || c.CellQemuInitrd != "/i/initrd.img" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"cell-backend = docker\n", "cell-qemu-kernel = boot/k\n", "cell-qemu-initrd = i.img\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestConfigCellImage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("cell-image = debian:12-slim\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.CellImage != "debian:12-slim" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"cell-image = ../x\n", "cell-image = a/b\n", "cell-image = .hidden\n", "cell-image = a b\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestMetaAndTranscript(t *testing.T) {
	d := Dirs{Data: t.TempDir()}
	id := NewID()
	if !ValidID(id) || ValidID("../etc") {
		t.Fatal("ValidID")
	}
	if err := d.SaveMeta(Meta{ID: id, Kind: "shell", Created: 1}); err != nil {
		t.Fatal(err)
	}
	tx, _ := d.OpenTranscript(id)
	tx.Add("x", map[string]any{"a": 1})
	tx.Close()
	for _, f := range []string{"meta.json", "transcript.jsonl"} {
		st, err := os.Stat(filepath.Join(d.Session(id), f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	if st, _ := os.Stat(d.Session(id)); st.Mode().Perm() != 0o700 {
		t.Fatal("session dir mode")
	}
	if ms := d.LoadMetas(); len(ms) != 1 || ms[0].ID != id {
		t.Fatal(ms)
	}
}

// The cell keys are off by default and take only their own values.
func TestCellConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	if c, err := LoadConfig(p); err != nil || c.CellRoot != "host-ro" || c.CellIDMap != "" || len(c.CellEgress) != 0 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	if c := DefaultConfig(); c.CellRoot != "host-ro" || c.CellIDMap != "" || len(c.CellEgress) != 0 {
		t.Fatalf("DefaultConfig: %+v", c)
	}
	os.WriteFile(p, []byte("cell-root = overlay\ncell-idmap = full\ncell-egress = deb.debian.org:80, DEB.debian.org:443\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.CellRoot != "overlay" || c.CellIDMap != "full" {
		t.Fatalf("%+v %v", c, err)
	}
	if len(c.CellEgress) != 2 || c.CellEgress[0] != "deb.debian.org:80" || c.CellEgress[1] != "deb.debian.org:443" {
		t.Fatalf("cell-egress: %q", c.CellEgress)
	}
	os.WriteFile(p, []byte("cell-root = host-ro\ncell-idmap = single\ncell-egress =\n"), 0o600)
	if c, err := LoadConfig(p); err != nil || c.CellRoot != "host-ro" || c.CellIDMap != "single" || len(c.CellEgress) != 0 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"cell-root = rw\n", "cell-root = overlayfs\n", "cell-idmap = none\n",
		"cell-idmap = full2\n", "cell-egress = deb.debian.org\n", "cell-egress = deb.debian.org:0\n",
		"cell-egress = deb.debian.org:99999\n", "cell-egress = deb.debian.org:http\n",
		"cell-egress = http://deb.debian.org:80\n", "cell-egress = :80\n", "cell-egress = a.b:1:2\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestPoolConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("pool-build-dir = build/./out\npool-base = make -j4\npool-ccache = yes\npool-jobs = 8\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.PoolBuild != "build/out" || c.PoolBase != "make -j4" || !c.PoolCcache || c.PoolJobs != 8 {
		t.Fatalf("%+v %v", c, err)
	}
	if c, _ := LoadConfig(filepath.Join(t.TempDir(), "none")); c.PoolCcache || c.PoolJobs != 0 || c.PoolBuild != "" {
		t.Fatalf("defaults: %+v", c)
	}
	for _, bad := range []string{"pool-build-dir = /abs\n", "pool-build-dir = ../x\n", "pool-build-dir = .\n",
		"pool-ccache = maybe\n", "pool-jobs = -1\n", "pool-jobs = x\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestWebConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	c, _ := LoadConfig(p)
	if c.Web != "ask" || len(c.WebAllow) != 0 || c.WebCrawl != "off" {
		t.Fatalf("defaults %+v", c)
	}
	if len(c.WebSearch) != 2 || c.WebSearch[0] != "exa" || c.WebSearch[1] != "parallel" {
		t.Fatalf("web-search defaults %+v", c.WebSearch)
	}
	os.WriteFile(p, []byte("web = off\nweb-allow = Example.org, docs.python.org\nweb-search = ddg, ddg-html\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.Web != "off" || len(c.WebAllow) != 2 || c.WebAllow[0] != "example.org" {
		t.Fatalf("%+v %v", c, err)
	}
	if len(c.WebSearch) != 2 || c.WebSearch[0] != "ddg" || c.WebSearch[1] != "ddg-html" {
		t.Fatalf("web-search %+v", c.WebSearch)
	}
	os.WriteFile(p, []byte("web-search = off\n"), 0o600)
	c, err = LoadConfig(p)
	if err != nil || c.WebSearch != nil {
		t.Fatalf("web-search off: %+v %v", c.WebSearch, err)
	}
	for _, bad := range []string{"web = on\n", "web-crawl = on\n", "web-allow = http://x.org\n", "web-allow = a.org:80\n",
		"web-search = bogus\n", "web-search = exa, bogus\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// The agent's step cap defaults to 100, set or not.
func TestDefaultMaxSteps(t *testing.T) {
	if c := DefaultConfig(); c.MaxSteps != 100 {
		t.Fatalf("DefaultConfig MaxSteps %d, want 100", c.MaxSteps)
	}
	c, err := LoadConfig(filepath.Join(t.TempDir(), "absent"))
	if err != nil || c.MaxSteps != 100 {
		t.Fatalf("LoadConfig MaxSteps %d, want 100 (%v)", c.MaxSteps, err)
	}
}

func TestWindowLookupOrder(t *testing.T) {
	c := DefaultConfig()
	c.ModelWindow = map[string]int{"openai": 1, "openai/big": 2, "small": 3}
	for model, want := range map[string]int{"openai/big": 2, "openai/x": c.ContextWindow, "p/small": 3, "small": 3, "openai": 1} {
		if n := c.Window(model); n != want {
			t.Fatalf("%s: %d want %d", model, n, want)
		}
	}
}

func TestModelWindow(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("context-window = 128000\ncontext-reserve = 16000\nmodel.big.context-window = 400000\nmodel.small.context-window = 8000\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if n := c.Window("big"); n != 400000 {
		t.Fatalf("big: %d", n)
	}
	if n := c.Window("small"); n != 8000 {
		t.Fatalf("small: %d", n)
	}
	if n := c.Window("other"); n != 128000 {
		t.Fatalf("other: %d", n)
	}
	if n := c.Window("p/m"); n != 128000 { // profile models fall back
		t.Fatalf("p/m: %d", n)
	}
	if n := c.Window("default"); n != 128000 {
		t.Fatalf("default: %d", n)
	}
	for _, bad := range []string{"model.x.context-window = 0\n", "model.x.context-window = q\n", "model.x.foo = 1\n", "model..context-window = 5\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if c := DefaultConfig(); c.Window("x") != 128000 {
		t.Fatalf("default window %d", c.Window("x"))
	}
}

func TestCheckApproveNetwork(t *testing.T) {
	if err := CheckApprove("network", "deny"); err != nil {
		t.Fatal(err)
	}
	if err := CheckApprove("network", "ask"); err != nil {
		t.Fatal(err)
	}
	if err := CheckApprove("network", "allow"); err == nil {
		t.Fatal("network allow accepted")
	}
}

func TestCheckApproveAuto(t *testing.T) {
	for _, k := range []string{"run", "write", "network", "spawn"} {
		if err := CheckApprove(k, "auto"); err != nil {
			t.Errorf("approve.%s auto: %v", k, err)
		}
	}
	if err := CheckApprove("bogus", "auto"); err == nil {
		t.Fatal("unknown approve key accepted")
	}
	// "auto" is opt-in: the defaults keep their own first value
	d, err := ApproveDefaults(map[string]string{"run": "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if d["run"] != "auto" || d["write"] != "ask" {
		t.Fatalf("defaults = %v", d)
	}
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte("approve.spawn = auto\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Approve["spawn"] != "auto" {
		t.Fatalf("approve.spawn = %q", c.Approve["spawn"])
	}
}

// approve-always takes class (the default) and exact, nothing else: what an
// "always" answer grants.
func TestApproveAlwaysConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	for _, v := range []string{"class", "exact"} {
		if err := os.WriteFile(p, []byte("approve-always = "+v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := LoadConfig(p)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if c.ApproveAlways != v {
			t.Errorf("approve-always = %q, want %q", c.ApproveAlways, v)
		}
	}
	// absent: the default
	c, err := LoadConfig(filepath.Join(t.TempDir(), "none"))
	if err != nil || c.ApproveAlways != "class" {
		t.Fatalf("defaults: approve-always = %q, %v", c.ApproveAlways, err)
	}
	for _, bad := range []string{"always", "ALWAYS", ""} {
		if err := os.WriteFile(p, []byte("approve-always = "+bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("approve-always = %q accepted", bad)
		}
	}
}

// thinking and effort are anthropic-only keys: off/adaptive and the effort
// levels, absent by default, refused otherwise.
func TestThinkingEffortConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	if c := DefaultConfig(); c.Thinking != "" || c.Effort != "" {
		t.Fatalf("defaults: %+v", c)
	}
	os.WriteFile(p, []byte("thinking = adaptive\neffort = xhigh\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.Thinking != "adaptive" || c.Effort != "xhigh" {
		t.Fatalf("%+v %v", c, err)
	}
	os.WriteFile(p, []byte("thinking = off\n"), 0o600)
	if c, err := LoadConfig(p); err != nil || c.Thinking != "" || c.Effort != "" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"thinking = enabled\n", "effort = ultrasoft\n"} {
		os.WriteFile(p, []byte(bad), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSessionIdleStopConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	for in, want := range map[string]time.Duration{"": 0, "0": 0, "30m": 30 * time.Minute, "90s": 90 * time.Second} {
		os.WriteFile(p, []byte("session-idle-stop = "+in+"\n"), 0o600)
		c, err := LoadConfig(p)
		if err != nil || c.SessionIdleStop != want {
			t.Fatalf("%q: %v %v", in, c.SessionIdleStop, err)
		}
	}
	for _, bad := range []string{"soon", "-5m", "10"} {
		os.WriteFile(p, []byte("session-idle-stop = "+bad+"\n"), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestConfigCellLimits(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("cell-mem = 1073741824\ncell-disk-max = 1048576\ncell-pids = 32\n"), 0o600)
	c, err := LoadConfig(p)
	if err != nil || c.CellMem != 1<<30 || c.CellDisk != 1<<20 || c.CellPids != 32 || c.PoolDisk != 1<<20 {
		t.Fatalf("%+v %v", c, err)
	}
	os.WriteFile(p, []byte("cell-pids = 0\n"), 0o600)
	if _, err := LoadConfig(p); err == nil {
		t.Fatal("accepted cell-pids = 0")
	}
}
