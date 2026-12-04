// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

import (
	"slices"
	"testing"
)

func TestRouteOptionsUnderBroker(t *testing.T) {
	r := &Route{Name: "llm", Base: "https://x.test/v1", Secret: "k", Header: "Authorization", SecretsDir: "/s",
		Limits: []string{"--disk-max", "1048576"}}
	t.Setenv("JUNO_BROKER", "")
	if o := r.Options(); !slices.Contains(o, "--secret-source") || !slices.Contains(o, "--disk-max") {
		t.Fatalf("host: %v", o)
	}
	t.Setenv("JUNO_BROKER", "/run/juno.sock")
	if o := r.Options(); slices.Contains(o, "--secret-source") || slices.Contains(o, "--egress-route-header") ||
		!slices.Contains(o, "llm=https://x.test/v1") {
		t.Fatalf("broker: %v", o)
	}
}
