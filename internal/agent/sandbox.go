// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"time"
)

// capBuf keeps the head and the tail of a stream and counts what it drops.
type capBuf struct {
	head, tail []byte
	max        int
	dropped    int64
	total      int64
}

func (c *capBuf) Write(p []byte) (int, error) {
	n := len(p)
	c.total += int64(n)
	half := c.max / 2
	if room := half - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head = append(c.head, p[:k]...)
		p = p[k:]
	}
	if len(p) == 0 {
		return n, nil
	}
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - (c.max - half); over > 0 {
		c.dropped += int64(over)
		c.tail = append(c.tail[:0], c.tail[over:]...)
	}
	return n, nil
}

func (c *capBuf) String() string {
	var b bytes.Buffer
	b.Write(c.head)
	if c.dropped > 0 {
		fmt.Fprintf(&b, "\n[... %d bytes of output dropped ...]\n", c.dropped)
	}
	b.Write(c.tail)
	return b.String()
}

// since returns the part of the stream at or after byte offset after (0 or
// negative: all of it, like String) and a note naming bytes it could not
// show because they were dropped before that offset.
func (c *capBuf) since(after int) (string, string) {
	if after <= 0 {
		return c.String(), ""
	}
	if int64(after) >= c.total {
		return "", ""
	}
	tailStart := int(c.total) - len(c.tail)
	switch {
	case after < len(c.head):
		var b bytes.Buffer
		b.Write(c.head[after:])
		if c.dropped > 0 {
			fmt.Fprintf(&b, "\n[... %d bytes of output dropped ...]\n", c.dropped)
		}
		b.Write(c.tail)
		return b.String(), ""
	case after >= tailStart:
		return string(c.tail[after-tailStart:]), ""
	default: // inside the dropped middle: only the tail is still there
		return string(c.tail), fmt.Sprintf("[... %d bytes of output dropped ...]", tailStart-after)
	}
}

// capture runs f with a pipe as its output and returns the capped text.
func capture(max int, f func(out *os.File) (int, error)) (string, int, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", 0, err
	}
	cb := &capBuf{max: max}
	done := make(chan struct{})
	go func() {
		io.Copy(cb, r)
		close(done)
	}()
	code, ferr := f(w)
	w.Close()
	r.SetReadDeadline(time.Now().Add(time.Second)) // a background process may keep the pipe open
	<-done
	r.Close()
	return cb.String(), code, ferr
}

func timeDur(sec int) time.Duration { return time.Duration(sec) * time.Second }
