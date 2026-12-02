// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// The instance layout: a run is one state root holding config/ run/ data/
// state/ cache/ plus a workspace, as junocode-mcp lays it out, with
// an instance.json recording what the run was spawned with.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/JunoVM/junocode/internal/store"
)

// Instance is one run's record, instance.json in its state root.
type Instance struct {
	Name          string   `json:"name"`
	Workspace     string   `json:"workspace"`
	PlanFile      string   `json:"plan_file"`
	Model         string   `json:"model,omitempty"`
	MaxSteps      int      `json:"max_steps,omitempty"`
	ContextWindow int      `json:"context_window,omitempty"`
	Sessions      []string `json:"sessions"`
	Created       int64    `json:"created"`
}

// Spawn defaults, written explicitly into the config.
const (
	defaultMaxSteps = 400
	// approve.network takes whatever junocode accepts for "no": never
	// leave it unanswerable.
	networkPolicy = "deny"
)

// runsDir is where named instances live.
func runsDir() string {
	if d := os.Getenv("JUNOCODE_RUNS"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "junocode-runs")
	}
	return filepath.Join(os.Getenv("HOME"), ".local/share/junocode-runs")
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// instancePath resolves a bare name (under runsDir) or a path given at
// spawn time to the instance's state root.
func instancePath(name string) (string, error) {
	if strings.ContainsRune(name, '/') || name == "." || name == ".." ||
		strings.HasPrefix(name, "~") {
		root, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		return filepath.Clean(root), nil
	}
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("bad instance name %q", name)
	}

	return filepath.Join(runsDir(), name), nil
}

func instanceFile(root string) string { return filepath.Join(root, "instance.json") }

// loadInstance reads instance.json; os.ErrNotExist for an unknown name.
func loadInstance(root string) (*Instance, error) {
	b, err := os.ReadFile(instanceFile(root))
	if err != nil {
		return nil, err
	}
	var in Instance
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("%s: %v", instanceFile(root), err)
	}
	return &in, nil
}

func (in *Instance) save(root string) error {
	b, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return err
	}
	p := instanceFile(root)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// dirs maps the state root onto the store directories.
func dirs(root string) store.Dirs {
	return store.Dirs{
		Runtime: filepath.Join(root, "run", "junocode"),
		Data:    filepath.Join(root, "data", "junocode"),
		Config:  filepath.Join(root, "config", "junocode"),
	}
}

// xdgEnv is the per-instance environment.
func xdgEnv(root string) []string {
	return []string{
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"XDG_RUNTIME_DIR=" + filepath.Join(root, "run"),
		"XDG_DATA_HOME=" + filepath.Join(root, "data"),
		"XDG_STATE_HOME=" + filepath.Join(root, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(root, "cache"),
	}
}

// hostConfigPath is the caller's own junocode config: provider settings are
// inherited from it. It never holds secret values.
func hostConfigPath() string {
	d := os.Getenv("XDG_CONFIG_HOME")
	if d == "" {
		d = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(d, "junocode", "config")
}

// hostSecrets is the host secret directory; its path is configured into the
// instance, the key itself is never read here.
func hostSecrets() string {
	if c, err := store.LoadConfig(hostConfigPath()); err == nil && c.SecretsDir != "" {
		return c.SecretsDir
	}
	d := os.Getenv("XDG_CONFIG_HOME")
	if d == "" {
		d = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(d, "junocode", "secrets")
}

// findJunoBin resolves the juno binary: JUNO_BIN, then the instance config,
// then juno next to the MCP executable (where `make juno` puts it), then
// PATH. It must exist and be executable, or spawn fails before anything
// starts.
func findJunoBin(cfgPath string) (string, error) {
	var cfg store.Config
	if b, err := os.ReadFile(cfgPath); err == nil {
		cfg, _ = parseConfigLines(string(b))
	}
	for _, b := range []string{os.Getenv("JUNO_BIN"), cfg.JunoBin} {
		if b == "" {
			continue
		}
		if isExecutable(b) {
			return b, nil
		}
		return "", fmt.Errorf("juno-bin %s is missing or not executable (set JUNO_BIN)", b)
	}
	if exe, err := os.Executable(); err == nil {
		if b := filepath.Join(filepath.Dir(exe), "juno"); isExecutable(b) {
			return b, nil
		}
	}
	if b, err := exec.LookPath("juno"); err == nil {
		return b, nil
	}
	return "", fmt.Errorf("juno-bin not found (set JUNO_BIN)")
}

func isExecutable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// parseConfigLines reads a config file's key = value lines (the same layout
// store.LoadConfig accepts); parse errors are reported, unknown keys kept.
func parseConfigLines(s string) (store.Config, error) {
	p := filepath.Join(os.TempDir(), "jcmcp-cfg")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		return store.Config{}, err
	}
	defer os.Remove(p)
	return store.LoadConfig(p)
}

// driverApprovals is the approvals of a run driven through this server.
// host (the default): the cell is the boundary, so what stays inside it runs
// freely (run allow, write allow-workspace) and only what crosses it asks the
// host (network ask, spawn auto: a sub-agent asks). strict: every class goes
// through the fixed auto rules and the host answers the rest; allow modes are
// refused there because they would bypass the host. The caller's map goes on
// top in both.
func driverApprovals(mode string, approve map[string]string) (map[string]string, error) {
	out := map[string]string{"run": "allow", "write": "allow-workspace", "network": "ask", "spawn": "auto"}
	if mode == "strict" {
		for k := range out {
			out[k] = "auto"
		}
	}
	for k, v := range approve {
		if mode == "strict" && (v == "allow" || v == "allow-workspace") {
			return nil, fmt.Errorf("approvals=strict: allow modes would bypass the host; use approvals=host or local")
		}
		if err := store.CheckApprove(k, v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

// writeConfig writes the instance config: the provider settings inherited
// from the host config, then the instance's own defaults, explicitly.
// approvals is "host" or "strict" (driverApprovals, approve-always = exact)
// or "local" (the store's defaults, approve-always untouched).
func writeConfig(path string, in *Instance, juno string, approve map[string]string, approvals string) error {
	host, err := store.LoadConfig(hostConfigPath())
	if err != nil {
		return fmt.Errorf("%s: %v", hostConfigPath(), err)
	}
	var ap map[string]string
	always := ""
	switch approvals {
	case "host", "strict":
		if ap, err = driverApprovals(approvals, approve); err != nil {
			return err
		}
		always = "exact"
	case "local":
		if ap, err = store.ApproveDefaults(approve); err != nil {
			return err
		}
	default:
		return fmt.Errorf("approvals must be host, strict or local")
	}
	var b strings.Builder
	w := func(k, v string) {
		if v != "" {
			b.WriteString(k + " = " + v + "\n")
		}
	}
	if host.Provider != "" && host.Provider != "mock" {
		w("provider", host.Provider)
		w("base-url", host.BaseURL)
		w("llm-secret", host.LLMSecret)
		w("session-header", host.SessionHeader)
	}
	if in.Model != "" {
		w("model", in.Model)
	} else if host.DefaultModel != "" {
		w("default-model", host.DefaultModel)
	} else {
		w("model", host.Model)
	}
	for _, p := range sortedProfiles(host) {
		fmt.Fprintf(&b, "profile.%s.type = %s\n", p.Name, p.Type)
		if p.Preset != "" {
			fmt.Fprintf(&b, "profile.%s.preset = %s\n", p.Name, p.Preset)
		}
		if p.BaseURL != "" {
			fmt.Fprintf(&b, "profile.%s.base-url = %s\n", p.Name, p.BaseURL)
		}
		if p.Secret != "" {
			fmt.Fprintf(&b, "profile.%s.secret = %s\n", p.Name, p.Secret)
		}
		if len(p.Models) > 0 {
			fmt.Fprintf(&b, "profile.%s.models = %s\n", p.Name, strings.Join(p.Models, ","))
		}
	}
	w("secrets-dir", hostSecrets())
	w("juno-bin", juno)
	if host.MemFallback != "" {
		w("mem-fallback", host.MemFallback)
	}
	if host.ShowReasoning != "" {
		w("show-reasoning", host.ShowReasoning)
	}
	steps := in.MaxSteps
	if steps <= 0 {
		steps = defaultMaxSteps
	}
	fmt.Fprintf(&b, "max-steps = %d\n", steps)
	if in.ContextWindow > 0 {
		fmt.Fprintf(&b, "context-window = %d\n", in.ContextWindow)
	}
	for _, k := range []string{"run", "write", "network", "spawn"} {
		w("approve."+k, ap[k])
	}
	w("approve-always", always)
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// setConfigKeys rewrites the given keys in the config file, leaving the
// rest (the caller's tuning) alone.
func setConfigKeys(path string, keys map[string]string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	for i, ln := range lines {
		k, _, ok := strings.Cut(strings.TrimSpace(ln), "=")
		if !ok {
			continue
		}
		if v, ok := keys[strings.TrimSpace(k)]; ok {
			lines[i] = strings.TrimSpace(k) + " = " + v
			delete(keys, strings.TrimSpace(k))
		}
	}
	for k, v := range keys { // keys the file did not have yet
		lines = append(lines, k+" = "+v)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600)
}

// findDaemonBin locates the junocoded binary, as cmd/junocode does.
func findDaemonBin() string {
	if b := os.Getenv("JUNOCODE_BIN"); b != "" {
		return b
	}
	if exe, err := os.Executable(); err == nil {
		b := filepath.Join(filepath.Dir(exe), "junocoded")
		if _, err := os.Stat(b); err == nil {
			return b
		}
	}
	b, _ := exec.LookPath("junocoded")
	return b
}
