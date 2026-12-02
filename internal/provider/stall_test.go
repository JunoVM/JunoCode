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

func drain(t *testing.T, ch <-chan Chunk) (string, error) {
	var sb strings.Builder
	var err error
	for c := range ch {
		sb.WriteString(c.Delta)
		if c.Err != nil {
			err = c.Err
		}
	}
	return sb.String(), err
}

func sse(w http.ResponseWriter, s string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Write([]byte(s))
	w.(http.Flusher).Flush()
}

const okEvents = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"

func TestHeaderStallRetried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		sse(w, okEvents)
	}))
	defer srv.Close()
	c := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 100 * time.Millisecond}}
	ch, err := NewOpenAI(srv.URL, "m", c).Stream(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := drain(t, ch); err != nil || got != "hi" || n.Load() != 2 {
		t.Fatalf("%q %v %d", got, err, n.Load())
	}
}

func TestIdleBeforeFirstDeltaRetried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			sse(w, ": keepalive\n\n")
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		sse(w, okEvents)
	}))
	defer srv.Close()
	o := NewOpenAI(srv.URL, "m", nil)
	o.Idle = 150 * time.Millisecond
	ch, err := o.Stream(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := drain(t, ch); err != nil || got != "hi" || n.Load() != 2 {
		t.Fatalf("%q %v %d", got, err, n.Load())
	}
}

func TestStallAfterContentResent(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		sse(w, "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\n")
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	o := NewOpenAI(srv.URL, "m", nil)
	o.Idle = 150 * time.Millisecond
	ch, _ := o.Stream(context.Background(), Request{})
	got, err := drain(t, ch)
	if err == nil || !strings.Contains(err.Error(), "stalled after") || n.Load() != 3 {
		t.Fatalf("%q %v %d", got, err, n.Load())
	}
}

func TestCutAfterContentResent(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Length", "1000")
		sse(w, "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\n")
	}))
	defer srv.Close()
	ch, _ := NewOpenAI(srv.URL, "m", nil).Stream(context.Background(), Request{})
	got, err := drain(t, ch)
	if err == nil || !strings.Contains(err.Error(), "stream cut") || n.Load() != 3 {
		t.Fatalf("%q %v %d", got, err, n.Load())
	}
}

func drainAll(ch <-chan Chunk) (text string, restarts []string, usage int, err error) {
	for c := range ch {
		if c.Restart {
			restarts = append(restarts, c.Note)
			text = ""
			continue
		}
		text += c.Delta
		if c.Usage != nil {
			usage++
		}
		if c.Err != nil {
			err = c.Err
		}
	}
	return
}

const partial = "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n"

func midServer(n *atomic.Int32, fails int32, hang bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= fails {
			sse(w, partial)
			if hang {
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
			}
			return
		}
		sse(w, "data: {\"choices\":[{\"delta\":{\"content\":\"full reply\"}}]}\n\ndata: [DONE]\n\n")
	}))
}

func TestMidStreamStallRestarts(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := midServer(&n, 1, true)
	defer srv.Close()
	o := NewOpenAI(srv.URL, "m", nil)
	o.Idle = 100 * time.Millisecond
	ch, _ := o.Stream(context.Background(), Request{})
	text, rs, u, err := drainAll(ch)
	if err != nil || text != "full reply" || len(rs) != 1 || !strings.Contains(rs[0], "stalled, retrying (1/2)") || u != 1 {
		t.Fatalf("%q %v %v usage=%d", text, rs, err, u)
	}
}

func TestMidStreamExhausted(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := midServer(&n, 99, true)
	defer srv.Close()
	o := NewOpenAI(srv.URL, "m", nil)
	o.Idle = 50 * time.Millisecond
	ch, _ := o.Stream(context.Background(), Request{})
	_, rs, _, err := drainAll(ch)
	if err == nil || len(rs) != 2 || n.Load() != 3 {
		t.Fatalf("%v %v %d", rs, err, n.Load())
	}
}

func TestTruncatedEOFRetried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := midServer(&n, 1, false)
	defer srv.Close()
	ch, _ := NewOpenAI(srv.URL, "m", nil).Stream(context.Background(), Request{})
	text, rs, _, err := drainAll(ch)
	if err != nil || text != "full reply" || len(rs) != 1 || !strings.Contains(rs[0], "stream cut") {
		t.Fatalf("%q %v %v", text, rs, err)
	}
}

func TestCancelNoRetry(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := midServer(&n, 99, true)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	ch, _ := NewOpenAI(srv.URL, "m", nil).Stream(ctx, Request{})
	<-ch
	cancel()
	for range ch {
	}
	if n.Load() != 1 {
		t.Fatalf("requests %d", n.Load())
	}
}

// TestStreamServerErrorRetried: an upstream 502 relayed as an error event
// inside the stream is resent, not fatal; a client error still is.
func TestStreamServerErrorRetried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			sse(w, "data: {\"error\":{\"type\":\"server_error\",\"message\":\"Streaming response failed: [502] Network connection lost.\"}}\n\n")
			return
		}
		sse(w, okEvents)
	}))
	defer srv.Close()
	ch, _ := NewOpenAI(srv.URL, "m", nil).Stream(context.Background(), Request{})
	if got, err := drain(t, ch); err != nil || got != "hi" || n.Load() != 2 {
		t.Fatalf("%q %v %d", got, err, n.Load())
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, "data: {\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad\"}}\n\n")
	}))
	defer bad.Close()
	ch, _ = NewOpenAI(bad.URL, "m", nil).Stream(context.Background(), Request{})
	if _, err := drain(t, ch); err == nil || !strings.Contains(err.Error(), "invalid_request_error") {
		t.Fatal(err)
	}
}
