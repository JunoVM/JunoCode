// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastRetry(t *testing.T) {
	old := retryDelays
	retryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { retryDelays = old })
}

func TestRetryThenOK(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(503)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}]}`))
	}))
	defer srv.Close()
	r, err := NewOpenAI(srv.URL, "m", nil).Complete(context.Background(), Request{})
	if err != nil || r.Text != "hi" || n.Load() != 3 {
		t.Fatalf("%v %q %d", err, r.Text, n.Load())
	}
}

func TestRetryGivesUpWithBody(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(502)
		w.Write([]byte(strings.Repeat("x", 500)))
	}))
	defer srv.Close()
	_, err := NewOpenAI(srv.URL, "m", nil).Complete(context.Background(), Request{})
	if err == nil || n.Load() != 4 || !strings.HasPrefix(err.Error(), "provider: HTTP 502: xxx") ||
		len(err.Error()) != len("provider: HTTP 502: ")+300 {
		t.Fatalf("%v %d", err, n.Load())
	}
}

func TestNoRetryOn400(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(400)
	}))
	defer srv.Close()
	if _, err := NewOpenAI(srv.URL, "m", nil).Complete(context.Background(), Request{}); err == nil || n.Load() != 1 {
		t.Fatalf("%v %d", err, n.Load())
	}
}

func TestRetryCancel(t *testing.T) {
	old := retryDelays
	retryDelays = []time.Duration{time.Minute}
	defer func() { retryDelays = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	st := time.Now()
	if _, err := NewOpenAI(srv.URL, "m", nil).Complete(ctx, Request{}); err == nil || time.Since(st) > 5*time.Second {
		t.Fatal(err)
	}
}

func TestRetryAfter429(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	if r, err := NewOpenAI(srv.URL, "m", nil).Complete(context.Background(), Request{}); err != nil || r.Text != "ok" {
		t.Fatal(err)
	}
}
