// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package proto

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"
)

// Client is one connection to the daemon, after the hello.
type Client struct {
	*Conn
	next atomic.Int64
	Caps []string
	// Build is the daemon's build id from the hello reply.
	Build string
}

// Dial connects to the daemon socket and performs the hello.
func Dial(path string) (*Client, error) {
	nc, err := net.DialTimeout("unix", path, 3*time.Second)
	if err != nil {
		return nil, err
	}
	return NewClient(nc.(*net.UnixConn))
}

// NewClient runs the hello on an already connected socket.
func NewClient(uc *net.UnixConn) (*Client, error) {
	c := &Client{Conn: NewConn(uc)}
	if err := c.WriteJSON(Hello{V: Version, Caps: []string{"fd_passing"}}); err != nil {
		uc.Close()
		return nil, err
	}
	var r Reply
	if _, err := c.Read(&r); err != nil {
		uc.Close()
		return nil, err
	}
	if err := r.Check(); err != nil {
		uc.Close()
		return nil, err
	}
	c.Caps = r.Caps
	c.Build = r.Build
	return c, nil
}

// Check turns an error reply into an error.
func (r *Reply) Check() error {
	if r.Err != nil {
		return r.Err
	}
	if r.Event == "" && !r.OK {
		return errors.New("junocode: malformed reply")
	}
	return nil
}

// Read decodes the next frame into r; fds that came with it are returned.
func (c *Client) Read(r *Reply) ([]*os.File, error) {
	body, files, err := c.ReadFrame(MaxReply)
	if err != nil {
		return nil, err
	}
	*r = Reply{}
	if err := json.Unmarshal(body, r); err != nil {
		closeAll(files)
		return nil, fmt.Errorf("junocode: bad reply: %w", err)
	}
	return files, nil
}

// Send writes a request with a fresh id and returns the id.
func (c *Client) Send(req Request) (int64, error) {
	req.ID = c.next.Add(1)
	return req.ID, c.WriteJSON(req)
}

// Call sends req and reads the first frame answering it.
func (c *Client) Call(req Request) (Reply, []*os.File, error) {
	var r Reply
	id, err := c.Send(req)
	if err != nil {
		return r, nil, err
	}
	for {
		files, err := c.Read(&r)
		if err != nil {
			return r, nil, err
		}
		if r.ID != id && r.ID != 0 {
			closeAll(files)
			continue
		}
		if err := r.Check(); err != nil {
			closeAll(files)
			return r, nil, err
		}
		return r, files, nil
	}
}
