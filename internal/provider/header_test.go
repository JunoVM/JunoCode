// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSessionHeader(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Sess"))
		w.Write([]byte(`{"choices":[{"message":{"content":"hi","reasoning":"why"}}]}`))
	}))
	defer srv.Close()
	o := NewOpenAI(srv.URL, "m", nil)
	o.SessionHeader = "x-sess"
	r := req("q")
	r.Session = "abc"
	for i := 0; i < 2; i++ {
		resp, err := o.Complete(context.Background(), r)
		if err != nil || resp.Text != "hi" || resp.Reasoning != "why" {
			t.Fatalf("%v %+v", err, resp)
		}
	}
	r.Session = ""
	o.Complete(context.Background(), r)
	o.Complete(context.Background(), r)
	if got[0] != "abc" || got[1] != "abc" || got[2] == "" || got[2] != got[3] {
		t.Fatalf("headers = %q", got)
	}
}

// TestLive sends one tiny prompt to a real endpoint. JUNOCODE_LIVE=1 enables
// it; JUNOCODE_LIVE_KEYFILE holds the Authorization value (e.g. "Bearer KEY"),
// JUNOCODE_LIVE_BASE and JUNOCODE_LIVE_MODEL override the defaults.
func TestLive(t *testing.T) {
	if os.Getenv("JUNOCODE_LIVE") != "1" {
		t.Skip("set JUNOCODE_LIVE=1 to call a real endpoint")
	}
	kf := os.Getenv("JUNOCODE_LIVE_KEYFILE")
	if kf == "" {
		t.Fatal("JUNOCODE_LIVE_KEYFILE is not set")
	}
	b, err := os.ReadFile(kf)
	if err != nil {
		t.Fatal("cannot read the key file")
	}
	auth := strings.TrimSpace(string(b))
	base := os.Getenv("JUNOCODE_LIVE_BASE")
	if base == "" {
		base = "https://opencode.ai/zen/go/v1"
	}
	model := os.Getenv("JUNOCODE_LIVE_MODEL")
	if model == "" {
		model = "mimo-v2.6-flash"
	}
	c := &http.Client{Transport: authTransport{auth}}
	o := NewOpenAI(base, model, c)
	o.SessionHeader = "x-opencode-session"
	r, err := o.Complete(context.Background(), req("Reply with the single word: ok"))
	if err != nil {
		t.Fatalf("live request failed: %v", err)
	}
	if strings.TrimSpace(r.Text) == "" {
		t.Fatal("empty reply")
	}
}

type authTransport struct{ auth string }

func (a authTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", a.auth)
	return http.DefaultTransport.RoundTrip(r)
}
