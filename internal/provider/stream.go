// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Shared by the HTTP providers: retried POST, idle watchdog, and the stream
// pump with pre-content retry and mid-stream Restart.

// doRetry sends hr (body b) and retries transport errors and retryable
// statuses with the usual backoff; Retry-After (delay-seconds or HTTP-date)
// is honoured on 429/503/529.
func doRetry(ctx context.Context, c *http.Client, hr *http.Request, b []byte) (*http.Response, error) {
	for try := 0; ; try++ {
		hr.Body = io.NopCloser(bytes.NewReader(b))
		resp, err := c.Do(hr)
		var wait time.Duration
		if err != nil {
			if ctx.Err() != nil || !retryableErr(err) || try >= len(retryDelays) {
				return nil, err
			}
			wait = retryDelays[try]
		} else if resp.StatusCode/100 == 2 {
			return resp, nil
		} else {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			resp.Body.Close()
			if !retryableStatus(resp.StatusCode) || try >= len(retryDelays) {
				return nil, fmt.Errorf("provider: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
			}
			wait = retryDelays[try]
			if retryAfterStatus(resp.StatusCode) {
				if d, ok := retryAfter(resp.Header, time.Now()); ok {
					wait = d
				}
			}
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// retryDelays is the backoff before each retry; a var so tests can shorten it.
var retryDelays = []time.Duration{time.Second, 3 * time.Second, 9 * time.Second}

// maxResend bounds the resends of a stream that broke after content.
const maxResend = 2

var errTruncated = fmt.Errorf("stream ended early: %w", io.ErrUnexpectedEOF)

const maxRetryWait = 30 * time.Second

func retryableStatus(c int) bool {
	return c == 408 || c == 429 || c == 500 || c == 502 || c == 503 || c == 504 || c == 529
}

func retryableErr(err error) bool {
	var ne net.Error
	var re *retryErr
	return errors.As(err, &re) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		(errors.As(err, &ne) && ne.Timeout())
}

// transientEvent reports whether an error event inside a stream is an
// upstream hiccup (server error, overload, rate limit, a 5xx relayed in the
// message) worth resending rather than ending the turn.
func transientEvent(raw []byte) bool {
	s := strings.ToLower(string(raw))
	for _, k := range []string{"server_error", "overloaded", "rate_limit", "[500]", "[502]", "[503]", "[504]", "[529]", "connection lost", "timeout"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

const defaultIdle = 120 * time.Second

// idleBody aborts the request (via cancel) when no bytes arrive for d.
type idleBody struct {
	io.ReadCloser
	t       *time.Timer
	d       time.Duration
	stalled atomic.Bool
}

func newIdleBody(rc io.ReadCloser, d time.Duration, cancel context.CancelFunc) *idleBody {
	b := &idleBody{ReadCloser: rc, d: d}
	b.t = time.AfterFunc(d, func() { b.stalled.Store(true); cancel() })
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.t.Reset(b.d)
	}
	return n, err
}

func (b *idleBody) Close() error { b.t.Stop(); return b.ReadCloser.Close() }

// retryErr marks a protocol-level failure worth another attempt (an overload
// event inside a stream).
type retryErr struct{ msg string }

func (e *retryErr) Error() string { return e.msg }

// pump streams one response through read. A request that fails before any
// content was streamed is retried with the usual backoff; a stall, cut or
// truncated stream after content is resent up to maxResend times, announced
// by a Restart chunk (nothing ran yet: tool calls are sent at the end).
func pump(ctx context.Context, idleD time.Duration, post func(context.Context) (*http.Response, error),
	read func(io.Reader, func(Chunk) bool) (bool, error)) (<-chan Chunk, error) {
	idle := idleD
	if idle <= 0 {
		idle = defaultIdle
	}
	open := func() (*idleBody, context.CancelFunc, error) {
		sctx, cancel := context.WithCancel(ctx)
		resp, err := post(sctx)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		return newIdleBody(resp.Body, idle, cancel), cancel, nil
	}
	body, cancel, err := open()
	if err != nil {
		return nil, err
	}
	ch := make(chan Chunk)
	go func() {
		defer close(ch)
		send := func(c Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		mid := 0
		for try := 0; ; try++ {
			started, err := read(body, send)
			stalled := body.stalled.Load()
			body.Close()
			cancel()
			if err == nil || ctx.Err() != nil {
				return
			}
			retry := stalled || retryableErr(err)
			if stalled {
				err = fmt.Errorf("provider stream stalled after %ds", int(idle/time.Second))
			} else if started {
				err = fmt.Errorf("provider: stream cut: %w", err)
			} else {
				err = fmt.Errorf("provider: stream: %w", err)
			}
			if !retry || (started && mid >= maxResend) || (!started && try >= len(retryDelays)) {
				send(Chunk{Err: err})
				return
			}
			wait := retryDelays[min(try, len(retryDelays)-1)]
			if started {
				what := "cut"
				if stalled {
					what = "stalled"
				}
				wait = retryDelays[min(mid, len(retryDelays)-1)]
				mid++
				try--
				if !send(Chunk{Restart: true, Note: fmt.Sprintf("stream %s, retrying (%d/%d)", what, mid, maxResend)}) {
					return
				}
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
			if body, cancel, err = open(); err != nil {
				send(Chunk{Err: err})
				return
			}
		}
	}()
	return ch, nil
}

// retryAfter reads a Retry-After header: delay-seconds or an HTTP-date
// (relative to now). It returns false when the header is absent, malformed
// or negative; the result is capped at maxRetryWait.
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	s := strings.TrimSpace(h.Get("Retry-After"))
	if s == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n < 0 {
			return 0, false
		}
		return min(time.Duration(n)*time.Second, maxRetryWait), true
	}
	t, err := http.ParseTime(s)
	if err != nil {
		return 0, false
	}
	d := t.Sub(now)
	if d < 0 {
		d = 0
	}
	return min(d, maxRetryWait), true
}

// retryAfterStatus reports the statuses whose Retry-After doRetry honours:
// 429, 503 and 529.
func retryAfterStatus(c int) bool {
	return c == 429 || c == 503 || c == 529
}
