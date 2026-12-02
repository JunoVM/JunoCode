// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package web is the web_fetch tool: the host-side checks and the in-cell
// fetcher. The fetch itself runs in a one-off cell that can reach only the
// resolved address of the target.
package web

import (
	"context"
	"fmt"
	"net"
	"strings"
)

var blocked = mustCIDRs("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4")

func mustCIDRs(s ...string) []*net.IPNet {
	var r []*net.IPNet
	for _, c := range s {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		r = append(r, n)
	}
	return r
}

// Private reports whether ip is not a public IPv4 address.
func Private(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return true
	}
	for _, n := range blocked {
		if n.Contains(v4) {
			return true
		}
	}
	return false
}

// Resolver returns the IPv4 addresses of a host.
type Resolver func(ctx context.Context, host string) ([]net.IP, error)

// DNS resolves through the host's resolver, A records only.
func DNS(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip4", host)
}

// Public resolves host and refuses it when any address is not public; an IP
// literal is checked as is.
func Public(ctx context.Context, res Resolver, host string) ([]net.IP, error) {
	if strings.ContainsAny(host, "[]:") {
		return nil, fmt.Errorf("IPv6 is not supported")
	}
	if ip := net.ParseIP(host); ip != nil {
		if Private(ip) {
			return nil, fmt.Errorf("%s is a private address", host)
		}
		return []net.IP{ip.To4()}, nil
	}
	ips, err := res(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %v", host, err)
	}
	var out []net.IP
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			out = append(out, v4)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no IPv4 address", host)
	}
	for _, ip := range out {
		if Private(ip) {
			return nil, fmt.Errorf("%s resolves to a private address (%s)", host, ip)
		}
	}
	return out, nil
}

// HostAllowed reports whether host is one of the domains or a subdomain.
func HostAllowed(allow []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, d := range allow {
		d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "*."))
		if d != "" && (host == d || strings.HasSuffix(host, "."+d)) {
			return true
		}
	}
	return false
}

func parseIP(s string) net.IP { return net.ParseIP(s) }
