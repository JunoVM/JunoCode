// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRecArgsElidesBigStrings(t *testing.T) {
	small := `{"content":"x","path":"a"}`
	if got := string(recArgs(small)); got != small {
		t.Fatalf("small changed: %s", got)
	}
	big := `{"path":"a.txt","content":"` + strings.Repeat("y", 100<<10) + `"}`
	got := recArgs(big)
	if len(got) > 1<<10 {
		t.Fatalf("not elided: %d bytes", len(got))
	}
	var m map[string]string
	if err := json.Unmarshal(got, &m); err != nil || m["path"] != "a.txt" || !strings.Contains(m["content"], "102400 bytes elided") {
		t.Fatalf("%s %v", got, err)
	}
}
