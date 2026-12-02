// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
)

// The cell of a fetch has no network but the proxy, which allows exactly the
// resolved addresses.
func TestProxyOpts(t *testing.T) {
	j := &junoSandbox{env: &Env{Cfg: store.DefaultConfig()}, policy: "/p"}
	o := strings.Join(j.proxyOpts("/bin/junocode", []string{"93.184.216.34:443", "93.184.216.35:443"}), " ")
	for _, w := range []string{"--net none", "--bind-ro /bin/junocode:/run/junocode-fetch", "--policy /p",
		"--egress-proxy-allow 93.184.216.34:443 --egress-proxy-allow 93.184.216.35:443", "--root host-ro", "--user 1000:1000"} {
		if !strings.Contains(o, w) {
			t.Errorf("missing %q in %s", w, o)
		}
	}
	for _, bad := range []string{"--net nat", "--net host", "--egress-allow", "--bind "} {
		if strings.Contains(o, bad) {
			t.Errorf("unexpected %q", bad)
		}
	}
}
