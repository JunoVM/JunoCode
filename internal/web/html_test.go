// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package web

import (
	"strings"
	"testing"
	"time"
)

func TestHTMLToTextLinearBlocks(t *testing.T) {
	start := time.Now()
	HTMLToText(strings.Repeat("<li><br>", 2<<20/8), nil)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("2 MiB of block tags took %v", d)
	}
}
