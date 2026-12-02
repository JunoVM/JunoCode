// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package store

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Profile is one provider endpoint: profile.NAME.* in the config. The flat
// keys (provider, base-url, llm-secret, model) make the implicit "default".
type Profile struct {
	Name    string
	Type    string // openai, anthropic or mock
	Preset  string
	BaseURL string
	Secret  string // secret file name in secrets-dir; empty = none
	Models  []string
	Headers map[string]string
	// MockSpec is the mock provider spec of the implicit default profile.
	MockSpec string
}

type preset struct {
	typ, url string
	local    bool // no secret by default
}

// Presets are the built-in endpoints. Only the URLs of openai, anthropic and
// the two opencode ones are checked; the rest are from memory (unverified).
var presets = map[string]preset{
	"openai":       {"openai", "https://api.openai.com/v1", false},
	"anthropic":    {"anthropic", "https://api.anthropic.com", false},
	"opencode-zen": {"openai", "https://opencode.ai/zen/v1", false},
	"opencode-go":  {"openai", "https://opencode.ai/zen/go/v1", false},
	// unverified from here
	"openrouter": {"openai", "https://openrouter.ai/api/v1", false},
	"deepseek":   {"openai", "https://api.deepseek.com", false},
	"mistral":    {"openai", "https://api.mistral.ai/v1", false},
	"groq":       {"openai", "https://api.groq.com/openai/v1", false},
	"gemini":     {"openai", "https://generativelanguage.googleapis.com/v1beta/openai", false},
	"xai":        {"openai", "https://api.x.ai/v1", false},
	"ollama":     {"openai", "http://127.0.0.1:11434/v1", true},
	"llamacpp":   {"openai", "http://127.0.0.1:8080/v1", true}, // common --port; built-in default varies
	"vllm":       {"openai", "http://127.0.0.1:8000/v1", true},
	"lmstudio":   {"openai", "http://127.0.0.1:1234/v1", true},
}

// PresetNames lists the built-in preset names.
func PresetNames() []string {
	var n []string
	for k := range presets {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

var profNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// ValidProfileName reports whether s can name a profile.
func ValidProfileName(s string) bool { return profNameRe.MatchString(s) }

// setProfile applies one profile.NAME.FIELD key.
func (c *Config) setProfile(rest, v string) error {
	name, field, ok := strings.Cut(rest, ".")
	if !ok || !ValidProfileName(name) {
		return fmt.Errorf("bad profile key profile.%s", rest)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]*Profile{}
	}
	p := c.Profiles[name]
	if p == nil {
		p = &Profile{Name: name}
		c.Profiles[name] = p
	}
	switch {
	case field == "type":
		if v != "openai" && v != "anthropic" {
			return fmt.Errorf("profile.%s.type must be openai or anthropic", name)
		}
		p.Type = v
	case field == "preset":
		if _, ok := presets[v]; !ok {
			return fmt.Errorf("profile.%s.preset: unknown preset %q", name, v)
		}
		p.Preset = v
	case field == "base-url":
		p.BaseURL = v
	case field == "secret":
		p.Secret = v
	case field == "models":
		p.Models = nil
		for _, m := range strings.Split(v, ",") {
			if m = strings.TrimSpace(m); m != "" {
				p.Models = append(p.Models, m)
			}
		}
	case strings.HasPrefix(field, "header."):
		h := field[len("header."):]
		if !validHeader(h) {
			return fmt.Errorf("profile.%s: bad header name", name)
		}
		if p.Headers == nil {
			p.Headers = map[string]string{}
		}
		p.Headers[h] = v
	default:
		return fmt.Errorf("unknown profile key profile.%s", rest)
	}
	return nil
}

// ResolvedProfiles returns the profiles with presets applied and the
// implicit "default" added from the flat keys (an explicit profile.default.*
// wins). Mock gets a "default" profile of type mock.
func (c Config) ResolvedProfiles() (map[string]Profile, error) {
	out := map[string]Profile{}
	for n, p := range c.Profiles {
		q := *p
		if q.Preset != "" {
			ps := presets[q.Preset]
			if q.Type == "" {
				q.Type = ps.typ
			}
			if q.BaseURL == "" {
				q.BaseURL = ps.url
			}
			if q.Secret == "" && !ps.local {
				q.Secret = q.Preset
			}
		}
		if q.Type == "" {
			return nil, fmt.Errorf("profile %s: needs type or preset", n)
		}
		if q.BaseURL == "" {
			return nil, fmt.Errorf("profile %s: needs base-url or preset", n)
		}
		out[n] = q
	}
	if _, ok := out["default"]; !ok {
		switch c.Provider {
		case "openai", "anthropic":
			if c.BaseURL == "" {
				if c.Provider == "openai" {
					return nil, fmt.Errorf("provider openai needs base-url")
				}
				c.BaseURL = presets["anthropic"].url
			}
			out["default"] = Profile{Name: "default", Type: c.Provider, BaseURL: c.BaseURL, Secret: c.LLMSecret}
		default:
			out["default"] = Profile{Name: "default", Type: "mock", MockSpec: c.Provider}
		}
	}
	if dm := c.DefaultModel; dm != "" {
		pn, _, ok := strings.Cut(dm, "/")
		if _, have := out[pn]; !ok || !have {
			return nil, fmt.Errorf("default-model %q: unknown profile %q", dm, pn)
		}
	}
	return out, nil
}

// StartModel is the model a new session starts with: default-model, else the
// flat model key, "" when neither is set.
func (c Config) StartModel() string {
	if c.DefaultModel != "" {
		return c.DefaultModel
	}
	return c.Model
}
