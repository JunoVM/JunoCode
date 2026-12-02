// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, text string) (Config, error) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte(text), 0o600)
	return LoadConfig(p)
}

func TestFlatKeysAreDefaultProfile(t *testing.T) {
	c, err := load(t, "provider = openai\nbase-url = https://x.example/v1\nllm-secret = k\nmodel = m1\n")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := c.ResolvedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	d := ps["default"]
	if d.Type != "openai" || d.BaseURL != "https://x.example/v1" || d.Secret != "k" {
		t.Fatalf("%+v", d)
	}
	if c.StartModel() != "m1" {
		t.Fatal(c.StartModel())
	}
	if m, _ := load(t, ""); m.Provider != "mock" {
		t.Fatal("mock default")
	}
}

func TestProfilesPresetsAndDefaultModel(t *testing.T) {
	c, err := load(t, `provider = mock
profile.a.preset = anthropic
profile.b.type = openai
profile.b.base-url = http://192.168.1.5:8000/v1
profile.b.models = x, y
profile.b.header.X-Team = t1
profile.oll.preset = ollama
profile.z.preset = openai
profile.z.secret = mykey
default-model = a/claude-x
`)
	if err != nil {
		t.Fatal(err)
	}
	ps, _ := c.ResolvedProfiles()
	if a := ps["a"]; a.Type != "anthropic" || a.BaseURL != "https://api.anthropic.com" || a.Secret != "anthropic" {
		t.Fatalf("%+v", a)
	}
	if b := ps["b"]; len(b.Models) != 2 || b.Models[1] != "y" || b.Headers["X-Team"] != "t1" || b.Secret != "" {
		t.Fatalf("%+v", b)
	}
	if o := ps["oll"]; o.BaseURL != "http://127.0.0.1:11434/v1" || o.Secret != "" {
		t.Fatalf("%+v", o)
	}
	if ps["z"].Secret != "mykey" || ps["default"].Type != "mock" {
		t.Fatalf("%+v", ps)
	}
	if c.StartModel() != "a/claude-x" {
		t.Fatal(c.StartModel())
	}
}

func TestProfileErrors(t *testing.T) {
	for in, want := range map[string]string{
		"profile.a.type = gopher\n":                        "type",
		"profile.a.preset = nope\n":                        "preset",
		"profile.a.type = openai\n":                        "base-url",
		"profile.a.base-url = http://127.0.0.1/v1\n":       "type",
		"profile.a.bogus = 1\n":                            "unknown profile key",
		"profile.a.preset = openai\ndefault-model = q/m\n": "unknown profile",
		"default-model = nomodel\n":                        "PROFILE/MODEL",
		"provider = openai\n":                              "base-url",
	} {
		if _, err := load(t, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", in, err)
		}
	}
}
