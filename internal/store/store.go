// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package store holds the on-disk layout: directories, config, session
// records and the JSONL transcript.
package store

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JunoVM/junocode/internal/web"
)

// Dirs are the per-user directories.
type Dirs struct {
	Runtime string // socket directory
	Data    string // sessions
	Config  string
}

// DefaultDirs resolves the XDG locations from the environment.
func DefaultDirs() (Dirs, error) {
	var d Dirs
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
		d.Runtime = filepath.Join(x, "junocode")
	} else {
		d.Runtime = fmt.Sprintf("/tmp/junocode-%d", os.Getuid())
	}
	home := os.Getenv("HOME")
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		d.Data = filepath.Join(x, "junocode")
	} else if home != "" {
		d.Data = filepath.Join(home, ".local/share/junocode")
	} else {
		return d, fmt.Errorf("store: no data directory (set XDG_DATA_HOME or HOME)")
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		d.Config = filepath.Join(x, "junocode")
	} else if home != "" {
		d.Config = filepath.Join(home, ".config/junocode")
	}
	return d, nil
}

// Secrets is the host directory the juno secret source reads.
func (d Dirs) Secrets(c Config) string {
	if c.SecretsDir != "" {
		return c.SecretsDir
	}
	return filepath.Join(d.Config, "secrets")
}

func (d Dirs) Socket() string           { return filepath.Join(d.Runtime, "sock") }
func (d Dirs) Lock() string             { return filepath.Join(d.Runtime, "junocode.lock") }
func (d Dirs) Sessions() string         { return filepath.Join(d.Data, "sessions") }
func (d Dirs) Session(id string) string { return filepath.Join(d.Sessions(), id) }

// Private creates dir (and parents) with mode 0700 and tightens an existing one.
func Private(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("store: %s is not a directory", dir)
	}
	if st.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// Config is $XDG_CONFIG_HOME/junocode/config. It never holds secret values.
type Config struct {
	Provider     string // "mock" or "mock:SCRIPT"; default mock
	Model        string
	DefaultModel string // PROFILE/MODEL
	Profiles     map[string]*Profile
	MaxTokens    int    // reply cap; 0 = provider default
	CacheTTL     string // prompt cache lifetime asked of the provider: "" (provider default), 5m or 1h
	// Thinking is the anthropic provider's thinking mode: "" ("off", the
	// default, nothing sent) or "adaptive".
	Thinking string
	// Effort is the anthropic provider's output effort: "" (unset, the
	// default, nothing sent) or low, medium, high, xhigh or max.
	Effort          string
	ScrollbackLines int
	JunoBin         string
	DefaultPolicy   string

	MemFallback string // "none" (fail closed) or "rlimit"
	CellUser    string // "UID[:GID]" for agent cells, or "root"
	// CellRoot is the root of agent cells: "host-ro" (default) or "overlay"
	// (upper dir in the cell's data dir, removed with the cell). Slots and
	// child cells inherit it.
	CellRoot string
	// CellImage is a juno image name: agent cells boot on root = image:NAME
	// (its layers under a private upper) instead of the host root.
	CellImage string
	// CellBackend is juno's backend for agent cells: "ns" (default) or
	// "qemu", a VM per cell booted from CellQemuKernel and CellQemuInitrd.
	CellBackend    string
	CellQemuKernel string
	CellQemuInitrd string
	// CellIDMap is the idmap of the agent session cell: "" (juno's default,
	// no --idmap), "single" or "full" (needs a subuid range).
	CellIDMap string
	// CellNexus is "no" (default: cells get no nexus devices) or "auto"
	// (cells get the nexus devices when the host has them).
	CellNexus string
	// CellEgress are the HOST:PORT pairs an agent cell may reach through
	// juno's egress proxy; empty means no egress.
	CellEgress  []string
	BaseURL     string // openai provider: upstream base URL (https)
	LLMSecret   string // secret name of the Authorization header value
	SecretsDir  string // host secret source; default CONFIG/secrets
	MaxSteps    int    // agent steps per turn
	TokenBudget int    // prompt+completion tokens per agent session, children included; 0 = unlimited
	Pool        int    // cell slots per agent session
	PoolDisk    int64  // per-slot layer cap in bytes
	// CellMem, CellDisk and CellPids cap every cell the daemon starts (0 =
	// juno's default); a delegating parent with quotas needs them set.
	CellMem, CellDisk, CellPids int64
	PoolBuild                   string // build dir relative to the workspace, own cow layer per slot
	PoolBase                    string // command that prepares the build dir (pool_prepare)
	PoolCcache                  bool   // share a compiler cache between slots
	PoolJobs                    int    // parallel jobs hint for slots; 0 = unset
	// ContextWindow is the model's context in tokens; ContextReserve is kept
	// free for the reply.
	ContextWindow  int
	ContextReserve int
	// ModelWindow overrides ContextWindow for one model, named as in
	// default-model ("m" or "profile/m"); model.NAME.context-window = N.
	ModelWindow map[string]int
	// SessionHeader names a header carrying a per-session random id (some
	// endpoints require one).
	SessionHeader string
	// ProviderTimeout is the response-header and stream-idle timeout in
	// seconds; 0 = 120.
	ProviderTimeout int
	// DaemonIdleExit is the minutes an auto-started daemon lives with no
	// sessions and no clients; 0 = never.
	DaemonIdleExit int
	// SessionIdleStop stops the cell of an idle agent session after that
	// long with no activity; 0 = off.
	SessionIdleStop time.Duration
	ShowReasoning   string // off, summary (default) or full: what events carry
	Spawn           string // "broker" (default, delegated children) or "sibling"
	// Web is "ask" (default) or "off" (no web_fetch, web_search or
	// web_crawl); WebAllow lists domains (and their subdomains) fetched
	// without asking.
	Web      string
	WebAllow []string
	// WebCrawl is "off" (default, no web_crawl) or "ask".
	WebCrawl string
	// WebSearch is the ordered web_search backend list (default exa, then
	// parallel); "off" (an empty list) removes the tool.
	WebSearch []string
	// Tools is "core" (default: shell, files, search, skills, web) or "all"
	// (adds the cell slot, snapshot and subagent tools).
	Tools string
	// Approve are the agent approval defaults: run, write, network, spawn.
	Approve map[string]string
	// ApproveAlways is what an "always" answer grants: "class" (default,
	// the whole approval class) or "exact" (only that exact action).
	ApproveAlways string
}

// ApproveKeys lists the approval keys and the values each accepts; the first
// is the default. "auto" is the fixed-rule mode on every key: the agent
// approves what its rules cover and asks for the rest (see agent.autoAllow).
var ApproveKeys = map[string][]string{
	"run":     {"ask", "allow", "auto"},
	"write":   {"ask", "allow-workspace", "auto"},
	"network": {"ask", "deny", "auto"},
	"spawn":   {"ask", "allow", "auto"},
}

// CheckApprove validates one approval key and value.
func CheckApprove(k, v string) error {
	vals, ok := ApproveKeys[k]
	if !ok {
		return fmt.Errorf("unknown approval key %q", k)
	}
	for _, x := range vals {
		if x == v {
			return nil
		}
	}
	return fmt.Errorf("approve.%s must be one of %s", k, strings.Join(vals, ", "))
}

// ApproveDefaults returns the effective approvals: defaults, then over.
func ApproveDefaults(over map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range ApproveKeys {
		out[k] = v[0]
	}
	for k, v := range over {
		if err := CheckApprove(k, v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

// DefaultConfig has the values used when a key is absent.
func DefaultConfig() Config {
	return Config{Provider: "mock", ScrollbackLines: 2000, MemFallback: "none", CellUser: "1000:1000", CellRoot: "host-ro", Spawn: "broker", ShowReasoning: "summary", DaemonIdleExit: 10, Web: "ask", WebCrawl: "off", WebSearch: []string{"exa", "parallel"}, Tools: "core", LLMSecret: "llm-key",
		MaxSteps: 100, Pool: 4, PoolDisk: 2 << 30, ContextWindow: 128000, ContextReserve: 16000, Approve: map[string]string{}, ApproveAlways: "class"}
}

// LoadConfig reads the file at path; a missing file gives the defaults.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	defer f.Close()
	return ParseConfig(f, path)
}

// ParseConfig reads key = value lines from r on top of the defaults; name
// labels errors.
func ParseConfig(r io.Reader, name string) (Config, error) {
	c := DefaultConfig()
	path := name
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return c, fmt.Errorf("%s:%d: expected key = value", path, n)
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "provider":
			c.Provider = v
		case "model":
			c.Model = v
		case "default-model":
			if !strings.Contains(v, "/") {
				return c, fmt.Errorf("%s:%d: default-model must be PROFILE/MODEL", path, n)
			}
			c.DefaultModel = v
		case "max-tokens":
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 || i > 1<<20 {
				return c, fmt.Errorf("%s:%d: bad max-tokens", path, n)
			}
			c.MaxTokens = i
		case "cache-ttl":
			if v != "5m" && v != "1h" && v != "default" {
				return c, fmt.Errorf("%s:%d: cache-ttl must be 5m, 1h or default", path, n)
			}
			if v != "default" {
				c.CacheTTL = v
			}
		case "thinking":
			if v != "off" && v != "adaptive" {
				return c, fmt.Errorf("%s:%d: thinking must be off or adaptive", path, n)
			}
			if v != "off" {
				c.Thinking = v
			}
		case "effort":
			switch v {
			case "low", "medium", "high", "xhigh", "max":
				c.Effort = v
			default:
				return c, fmt.Errorf("%s:%d: effort must be low, medium, high, xhigh or max", path, n)
			}
		case "scrollback-lines":
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 || i > 1<<20 {
				return c, fmt.Errorf("%s:%d: bad scrollback-lines", path, n)
			}
			c.ScrollbackLines = i
		case "juno-bin":
			c.JunoBin = v
		case "default-policy":
			c.DefaultPolicy = v
		case "mem-fallback":
			if v != "none" && v != "rlimit" {
				return c, fmt.Errorf("%s:%d: mem-fallback must be none or rlimit", path, n)
			}
			c.MemFallback = v
		case "cell-user":
			if v != "root" && !validCellUser(v) {
				return c, fmt.Errorf("%s:%d: cell-user must be root or UID[:GID]", path, n)
			}
			c.CellUser = v
		case "cell-root":
			if v != "host-ro" && v != "overlay" {
				return c, fmt.Errorf("%s:%d: cell-root must be host-ro or overlay", path, n)
			}
			c.CellRoot = v
		case "cell-image":
			if !validImageName(v) {
				return c, fmt.Errorf("%s:%d: cell-image must be an image name ([A-Za-z0-9._:-], not starting with a dot)", path, n)
			}
			c.CellImage = v
		case "cell-backend":
			if v != "ns" && v != "qemu" {
				return c, fmt.Errorf("%s:%d: cell-backend must be ns or qemu", path, n)
			}
			c.CellBackend = v
		case "cell-qemu-kernel", "cell-qemu-initrd":
			if !filepath.IsAbs(v) {
				return c, fmt.Errorf("%s:%d: %s must be an absolute path", path, n, k)
			}
			if k == "cell-qemu-kernel" {
				c.CellQemuKernel = v
			} else {
				c.CellQemuInitrd = v
			}
		case "cell-nexus":
			if v != "auto" && v != "no" {
				return c, fmt.Errorf("%s:%d: cell-nexus must be auto or no", path, n)
			}
			c.CellNexus = v
		case "cell-idmap":
			if v != "single" && v != "full" {
				return c, fmt.Errorf("%s:%d: cell-idmap must be single or full", path, n)
			}
			c.CellIDMap = v
		case "cell-egress":
			c.CellEgress = nil
			for _, a := range strings.Split(v, ",") {
				a = strings.ToLower(strings.TrimSpace(a))
				if a == "" {
					continue
				}
				if !validEgress(a) {
					return c, fmt.Errorf("%s:%d: cell-egress takes HOST:PORT entries", path, n)
				}
				c.CellEgress = append(c.CellEgress, a)
			}
		case "session-header":
			if !validHeader(v) {
				return c, fmt.Errorf("%s:%d: bad session-header", path, n)
			}
			c.SessionHeader = v
		case "provider-timeout":
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 || i > 86400 {
				return c, fmt.Errorf("%s:%d: bad provider-timeout", path, n)
			}
			c.ProviderTimeout = i
		case "daemon-idle-exit":
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 || i > 1440 {
				return c, fmt.Errorf("%s:%d: bad daemon-idle-exit", path, n)
			}
			c.DaemonIdleExit = i
		case "session-idle-stop":
			d := time.Duration(0)
			if v != "" {
				var err error
				if d, err = time.ParseDuration(v); err != nil || d < 0 {
					return c, fmt.Errorf("%s:%d: bad session-idle-stop", path, n)
				}
			}
			c.SessionIdleStop = d
		case "show-reasoning":
			if v != "off" && v != "summary" && v != "full" {
				return c, fmt.Errorf("%s:%d: show-reasoning must be off, summary or full", path, n)
			}
			c.ShowReasoning = v
		case "web":
			if v != "ask" && v != "off" {
				return c, fmt.Errorf("%s:%d: web must be ask or off", path, n)
			}
			c.Web = v
		case "tools":
			if v != "core" && v != "all" {
				return c, fmt.Errorf("%s:%d: tools must be core or all", path, n)
			}
			c.Tools = v
		case "web-crawl":
			if v != "ask" && v != "off" {
				return c, fmt.Errorf("%s:%d: web-crawl must be ask or off", path, n)
			}
			c.WebCrawl = v
		case "web-allow":
			c.WebAllow = nil
			for _, d := range strings.Split(v, ",") {
				d = strings.ToLower(strings.TrimSpace(d))
				if d == "" {
					continue
				}
				if strings.ContainsAny(d, "/:@ ") {
					return c, fmt.Errorf("%s:%d: web-allow takes bare domain names", path, n)
				}
				c.WebAllow = append(c.WebAllow, d)
			}
		case "web-search":
			c.WebSearch = nil
			if v == "off" {
				break
			}
			for _, b := range strings.Split(v, ",") {
				b = strings.ToLower(strings.TrimSpace(b))
				if b == "" {
					continue
				}
				if !web.ValidBackend(b) {
					return c, fmt.Errorf("%s:%d: web-search: unknown backend %q (have %s)",
						path, n, b, strings.Join(web.Backends(), ", "))
				}
				c.WebSearch = append(c.WebSearch, b)
			}
		case "spawn":
			if v != "broker" && v != "sibling" {
				return c, fmt.Errorf("%s:%d: spawn must be broker or sibling", path, n)
			}
			c.Spawn = v
		case "base-url":
			c.BaseURL = v
		case "llm-secret":
			c.LLMSecret = v
		case "secrets-dir":
			c.SecretsDir = v
		case "max-steps":
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 || i > 1000 {
				return c, fmt.Errorf("%s:%d: bad max-steps", path, n)
			}
			c.MaxSteps = i
		case "token-budget":
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 {
				return c, fmt.Errorf("%s:%d: bad token-budget", path, n)
			}
			c.TokenBudget = i
		case "pool":
			i, err := strconv.Atoi(v)
			if err != nil || i < 1 || i > 64 {
				return c, fmt.Errorf("%s:%d: bad pool", path, n)
			}
			c.Pool = i
		case "pool-disk":
			i, err := strconv.ParseInt(v, 10, 64)
			if err != nil || i < 1<<20 {
				return c, fmt.Errorf("%s:%d: bad pool-disk", path, n)
			}
			c.PoolDisk = i
		case "cell-mem", "cell-disk-max", "cell-pids":
			i, err := strconv.ParseInt(v, 10, 64)
			if err != nil || i < 1 {
				return c, fmt.Errorf("%s:%d: bad %s", path, n, k)
			}
			switch k {
			case "cell-mem":
				c.CellMem = i
			case "cell-disk-max":
				c.CellDisk = i
			default:
				c.CellPids = i
			}
		case "pool-build-dir":
			r, err := CleanBuildDir(v)
			if err != nil {
				return c, fmt.Errorf("%s:%d: bad pool-build-dir: %v", path, n, err)
			}
			c.PoolBuild = r
		case "pool-base":
			c.PoolBase = v
		case "pool-ccache":
			switch v {
			case "yes", "true", "on":
				c.PoolCcache = true
			case "no", "false", "off":
				c.PoolCcache = false
			default:
				return c, fmt.Errorf("%s:%d: pool-ccache must be yes or no", path, n)
			}
		case "pool-jobs":
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 || i > 1024 {
				return c, fmt.Errorf("%s:%d: bad pool-jobs", path, n)
			}
			c.PoolJobs = i
		case "context-window", "context-reserve":
			i, err := strconv.Atoi(v)
			if err != nil || i < 0 || i > 100<<20 {
				return c, fmt.Errorf("%s:%d: bad %s", path, n, k)
			}
			if k == "context-window" {
				c.ContextWindow = i
			} else {
				c.ContextReserve = i
			}
		default:
			if name, ok := strings.CutPrefix(k, "model."); ok {
				if !strings.HasSuffix(name, ".context-window") {
					return c, fmt.Errorf("%s:%d: unknown key %q", path, n, k)
				}
				m := strings.TrimSuffix(name, ".context-window")
				if m == "" {
					return c, fmt.Errorf("%s:%d: bad key %q", path, n, k)
				}
				i, err := strconv.Atoi(v)
				if err != nil || i < 1 || i > 100<<20 {
					return c, fmt.Errorf("%s:%d: bad %s", path, n, k)
				}
				if c.ModelWindow == nil {
					c.ModelWindow = map[string]int{}
				}
				c.ModelWindow[m] = i
				continue
			}
			if a, ok := strings.CutPrefix(k, "approve."); ok {
				if err := CheckApprove(a, v); err != nil {
					return c, fmt.Errorf("%s:%d: %v", path, n, err)
				}
				c.Approve[a] = v
				continue
			}
			if k == "approve-always" {
				if v != "class" && v != "exact" {
					return c, fmt.Errorf("%s:%d: approve-always must be class or exact", path, n)
				}
				c.ApproveAlways = v
				continue
			}
			if r, ok := strings.CutPrefix(k, "profile."); ok {
				if err := c.setProfile(r, v); err != nil {
					return c, fmt.Errorf("%s:%d: %v", path, n, err)
				}
				continue
			}
			return c, fmt.Errorf("%s:%d: unknown key %q", path, n, k)
		}
	}
	if err := sc.Err(); err != nil {
		return c, err
	}
	c.SetCellLimits(0, 0, 0)
	if _, err := c.ResolvedProfiles(); err != nil {
		return c, fmt.Errorf("%s: %v", path, err)
	}
	return c, nil
}

// Meta is the session record, meta.json in the session directory.
type Meta struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Cwd     string `json:"cwd"`
	Policy  string `json:"policy,omitempty"`
	Cell    string `json:"cell"`
	State   string `json:"state"` // running, exited, idle (cell stopped for idleness)
	Created int64  `json:"created"`
	Status  int    `json:"status"`
	Model   string `json:"model,omitempty"` // PROFILE/MODEL set by session.set_model
}

// NewID returns a fresh 8-hex-digit session id.
func NewID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ValidID reports whether id has the shape NewID produces.
func ValidID(id string) bool {
	if len(id) != 8 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Window returns the context window a session with the given model uses:
// the model's own override when set, else the default ContextWindow.
func (c Config) Window(model string) int {
	if n, ok := c.ModelWindow[model]; ok {
		return n
	}
	if _, m, ok := strings.Cut(model, "/"); ok {
		if n, ok := c.ModelWindow[m]; ok {
			return n
		}
	}
	return c.ContextWindow
}

// SaveMeta writes the record atomically with mode 0600.
func (d Dirs) SaveMeta(m Meta) error {
	dir := d.Session(m.ID)
	if err := Private(dir); err != nil {
		return err
	}
	b, _ := json.Marshal(m)
	tmp := filepath.Join(dir, ".meta.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "meta.json"))
}

// LoadMetas returns every readable record, oldest first.
func (d Dirs) LoadMetas() []Meta {
	ents, _ := os.ReadDir(d.Sessions())
	var out []Meta
	for _, e := range ents {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.Session(e.Name()), "meta.json"))
		if err != nil {
			continue
		}
		var m Meta
		if json.Unmarshal(b, &m) != nil || m.ID != e.Name() {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created < out[j].Created })
	return out
}

// Transcript appends JSONL records to a session's transcript.jsonl.
type Transcript struct {
	mu   sync.Mutex
	f    *os.File
	last atomic.Int64 // unix seconds of the last record
}

// Last is the time of the last record added through t.
func (t *Transcript) Last() time.Time { return time.Unix(t.last.Load(), 0) }

// OpenTranscript opens (creating, 0600) the transcript of session id.
func (d Dirs) OpenTranscript(id string) (*Transcript, error) {
	dir := d.Session(id)
	if err := Private(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "transcript.jsonl"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return &Transcript{f: f}, nil
}

// Add appends one record {"ts":ms,"kind":kind,...fields}.
func (t *Transcript) Add(kind string, fields map[string]any) {
	rec := map[string]any{"ts": time.Now().UnixMilli(), "kind": kind}
	for k, v := range fields {
		rec[k] = v
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	t.last.Store(time.Now().Unix())
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, err := t.f.Write(append(b, '\n')); err != nil {
		log.Printf("junocode: transcript write: %v", err)
	}
}

func (t *Transcript) Close() error { return t.f.Close() }

func validHeader(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, r := range v {
		if !(r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func validCellUser(v string) bool {
	for _, part := range strings.SplitN(v, ":", 2) {
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

// validEgress is a HOST:PORT pair: one colon, a plain host name and a port
// of 1..65535.
func validEgress(v string) bool {
	host, port, ok := strings.Cut(v, ":")
	if !ok || host == "" || strings.Contains(port, ":") {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return false
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-') {
			return false
		}
	}
	return true
}

// CleanBuildDir checks a build dir given relative to the workspace and
// returns it cleaned; empty means unset.
func CleanBuildDir(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	r := filepath.Clean(v)
	if filepath.IsAbs(r) || r == "." || r == ".." || strings.HasPrefix(r, "../") || strings.ContainsAny(r, ":,\n") {
		return "", fmt.Errorf("%q must be a plain path below the workspace", v)
	}
	return r, nil
}

// SetCellLimits overrides the cell caps that are > 0; a slot never gets more
// disk than any cell.
func (c *Config) SetCellLimits(mem, disk, pids int64) {
	for _, l := range []struct {
		dst *int64
		v   int64
	}{{&c.CellMem, mem}, {&c.CellDisk, disk}, {&c.CellPids, pids}} {
		if l.v > 0 {
			*l.dst = l.v
		}
	}
	if c.CellDisk > 0 && c.PoolDisk > c.CellDisk {
		c.PoolDisk = c.CellDisk
	}
}

// validImageName is juno's image name rule.
func validImageName(s string) bool {
	if s == "" || s[0] == '.' || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:-", r)) {
			return false
		}
	}
	return true
}
