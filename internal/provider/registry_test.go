// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
)

func TestIsLocal(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:11434/v1": true, "http://192.168.1.9/v1": true, "http://10.0.0.2:80": true,
		"https://127.0.0.1/v1": false, "http://localhost/v1": false, "http://[::1]:80/v1": false,
		"http://8.8.8.8/v1": false, "https://api.openai.com/v1": false,
	} {
		if IsLocal(u) != want {
			t.Errorf("%s: %v", u, !want)
		}
	}
}

func TestRegistrySplitValidate(t *testing.T) {
	r := NewRegistry(map[string]store.Profile{
		"default": {Name: "default", Type: "openai", BaseURL: "http://127.0.0.1:1/v1"},
		"a":       {Name: "a", Type: "anthropic", BaseURL: "http://127.0.0.1:2", Models: []string{"first", "second"}},
	}, "a/second")
	for spec, want := range map[string]string{
		"":                "a/second",
		"a/x":             "a/x",
		"a/":              "a/first",
		"bare":            "default/bare",
		"org/model":       "default/org/model", // not a profile: whole spec is a default-profile model
		"default/org/mod": "default/org/mod",
	} {
		p, m, err := r.Split(spec)
		if err != nil || p.Name+"/"+m != want {
			t.Errorf("%q -> %s/%s %v, want %s", spec, p.Name, m, err, want)
		}
	}
	if r.Validate("a/x") != nil || r.Validate("bare") != nil {
		t.Error("valid refused")
	}
	if err := r.Validate("nope/x"); err == nil || !strings.Contains(err.Error(), "unknown profile") {
		t.Errorf("%v", err)
	}
	if r.Validate("") == nil {
		t.Error("empty accepted")
	}
}

func TestLocalEndpointBypassesRoute(t *testing.T) {
	var gotModel, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotAuth = r.Header.Get("Authorization")
		if strings.Contains(string(b), `"model":"llama"`) {
			gotModel = "llama"
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}]}`)
	}))
	defer srv.Close() // httptest listens on 127.0.0.1
	var routes atomic.Int32
	r := NewRegistry(map[string]store.Profile{
		"default": {Name: "default", Type: "openai", BaseURL: "https://api.example.com/v1", Secret: "k"},
		"loc":     {Name: "loc", Type: "openai", BaseURL: srv.URL},
	}, "")
	r.NewRoute = func(p store.Profile) (*Route, error) { routes.Add(1); return nil, io.ErrClosedPipe }
	resp, err := r.Complete(context.Background(), Request{Model: "loc/llama"})
	if err != nil || resp.Text != "hi" || gotModel != "llama" || gotAuth != "" || routes.Load() != 0 {
		t.Fatalf("%+v %v %q %q %d", resp, err, gotModel, gotAuth, routes.Load())
	}
	// a remote profile asks for a route
	if _, err := r.Complete(context.Background(), Request{Model: "x"}); err == nil || routes.Load() != 1 {
		t.Fatalf("%v %d", err, routes.Load())
	}
}

func TestRegistryList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"data":[{"id":"b"},{"id":"a"}]}`)
	}))
	defer srv.Close()
	r := NewRegistry(map[string]store.Profile{
		"o":    {Name: "o", Type: "openai", BaseURL: srv.URL, Models: []string{"c", "a"}},
		"down": {Name: "down", Type: "openai", BaseURL: "http://127.0.0.1:1/v1", Models: []string{"z"}},
		"an":   {Name: "an", Type: "anthropic", BaseURL: srv.URL, Models: []string{"m"}},
	}, "")
	l := r.List(context.Background())
	if len(l) != 3 || l[0].Name != "an" || strings.Join(l[0].Models, ",") != "m" ||
		strings.Join(l[1].Models, ",") != "z" || strings.Join(l[2].Models, ",") != "c,a,b" || !l[2].Local {
		t.Fatalf("%+v", l)
	}
}

// A closed registry builds no provider: a request racing the shutdown must
// not start a helper cell that no close path would remove any more.
func TestClosedRegistryBuildsNoProvider(t *testing.T) {
	r := NewRegistry(map[string]store.Profile{
		"default": {Name: "default", Type: "openai", BaseURL: "http://127.0.0.1:1/v1"},
	}, "")
	r.Close()
	if _, err := r.provider(r.Profiles["default"]); err == nil {
		t.Fatal("provider after Close: want an error")
	}
}
