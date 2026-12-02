// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// BodyCap is the most body bytes read from a server.
	BodyCap = 2 << 20
	// FetchTimeout bounds one request.
	FetchTimeout = 20 * time.Second
	// ProxyAddr is the juno egress proxy inside the cell.
	ProxyAddr = "127.0.0.1:3128"
)

// Head is the first line the in-cell fetcher prints; the body follows.
type Head struct {
	Status   int    `json:"status"`
	Location string `json:"location,omitempty"`
	Type     string `json:"type,omitempty"`
	Over     bool   `json:"over,omitempty"` // body was cut at BodyCap
}

// Dialer opens a connection for the request's host:port.
type Dialer func(ctx context.Context, hostport string) (net.Conn, error)

// Fetch1 does one GET without following redirects: the head line, then at
// most BodyCap bytes of body.
func Fetch1(ctx context.Context, rawurl string, dial Dialer, w io.Writer) error {
	return Request1(ctx, http.MethodGet, rawurl, map[string]string{"Accept": "text/html,text/plain,*/*;q=0.5"}, nil, dial, w)
}

// Request1 does one request of any method without following redirects: the
// head line, then at most BodyCap bytes of body. The headers are set on top
// of the fetch User-Agent and identity encoding.
func Request1(ctx context.Context, method, rawurl string, headers map[string]string, body []byte, dial Dialer, w io.Writer) error {
	u, err := url.Parse(rawurl)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("bad url")
	}
	if method == "" {
		method = http.MethodGet
	}
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	tr := &http.Transport{
		DialContext:       func(ctx context.Context, _, addr string) (net.Conn, error) { return dial(ctx, addr) },
		DisableKeepAlives: true,
		Proxy:             nil,
	}
	cl := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, BodyCap+1))
	if err != nil {
		return err
	}
	h := Head{Status: resp.StatusCode, Type: resp.Header.Get("Content-Type")}
	if loc := resp.Header.Get("Location"); loc != "" {
		h.Location = loc
	}
	if len(b) > BodyCap {
		b, h.Over = b[:BodyCap], true
	}
	hb, _ := json.Marshal(h)
	w.Write(append(hb, '\n'))
	_, err = w.Write(b)
	return err
}

// proxyDialer reaches the first listed address through the egress proxy; the
// name in the URL is still used for TLS.
func proxyDialer(proxy string, ips []string) Dialer {
	return func(ctx context.Context, hostport string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(hostport)
		if err != nil {
			return nil, err
		}
		var last error
		for _, ip := range ips {
			c, err := connectVia(ctx, proxy, net.JoinHostPort(ip, port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
}

func connectVia(ctx context.Context, proxy, target string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp4", proxy)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != 200 {
		c.Close()
		return nil, fmt.Errorf("proxy refused %s: %s", target, resp.Status)
	}
	c.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufConn{Conn: c, r: br}, nil
	}
	return c, nil
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// Main is the hidden subcommand run inside the fetch cell:
// __fetch IP[,IP...] URL, or __req IP[,IP...] METHOD URL HEADERS BODY where
// HEADERS is a JSON object and BODY its base64. Errors go to stderr.
func Main(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: __fetch IP[,IP...] URL | __req IP[,IP...] METHOD URL HEADERS BODY")
		return 2
	}
	var err error
	switch args[0] {
	case "__fetch":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: __fetch IP[,IP...] URL")
			return 2
		}
		err = Fetch1(context.Background(), args[2], proxyDialer(ProxyAddr, strings.Split(args[1], ",")), os.Stdout)
	case "__req":
		if len(args) != 6 {
			fmt.Fprintln(os.Stderr, "usage: __req IP[,IP...] METHOD URL HEADERS BODY")
			return 2
		}
		var headers map[string]string
		var body []byte
		if e := json.Unmarshal([]byte(args[4]), &headers); e != nil {
			fmt.Fprintln(os.Stderr, "fetch:", e)
			return 1
		}
		if body, err = base64.StdEncoding.DecodeString(args[5]); err == nil {
			err = Request1(context.Background(), args[2], args[3], headers, body,
				proxyDialer(ProxyAddr, strings.Split(args[1], ",")), os.Stdout)
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: __fetch IP[,IP...] URL | __req IP[,IP...] METHOD URL HEADERS BODY")
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fetch:", err)
		return 1
	}
	return 0
}
