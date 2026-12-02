// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
)

func TestEmitAgentReasoning(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		wantEv   bool
		wantText bool
	}{{"off", false, false}, {"summary", true, false}, {"full", true, true}} {
		var got []map[string]any
		var names []string
		e := &Env{Cfg: store.Config{ShowReasoning: tc.mode}, Emit: func(_, ev string, d map[string]any) {
			names = append(names, ev)
			got = append(got, d)
		}}
		e.emitAgent("s", "reasoning", map[string]any{"text": "secret", "ms": 5})
		e.emitAgent("s", "thinking", map[string]any{})
		e.emitAgent("s", "delta", map[string]any{"text": "hi"})
		n := 1 // the delta always passes
		if tc.wantEv {
			n = 3
		}
		if len(got) != n {
			t.Fatalf("%s: %d events (%v)", tc.mode, len(got), names)
		}
		if tc.wantEv {
			_, has := got[0]["text"]
			if has != tc.wantText {
				t.Errorf("%s: text present = %v", tc.mode, has)
			}
			if !tc.wantText && got[0]["bytes"] != 6 {
				t.Errorf("%s: bytes = %v", tc.mode, got[0]["bytes"])
			}
			if got[0]["ms"] != 5 {
				t.Errorf("%s: ms lost", tc.mode)
			}
		}
		if got[len(got)-1]["text"] != "hi" {
			t.Errorf("%s: delta altered", tc.mode)
		}
	}
}

func TestWorkspaceUpper(t *testing.T) {
	m := []string{"/d/cow/3/upper", "/d/cow/1/upper"}
	if u, err := workspaceUpper(m, true); err != nil || u != "/d/cow/1/upper" {
		t.Errorf("%q %v", u, err)
	}
	if _, err := workspaceUpper(m, false); err == nil {
		t.Error("two layers without a build dir must fail")
	}
}

func TestPoolOpts(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	e := &Env{Cfg: store.Config{PoolCcache: true, PoolJobs: 6}}
	o := strings.Join(e.poolOpts(), " ")
	for _, w := range []string{"--bind", "CCACHE_DIR=", "MAKEFLAGS=-j6", "CMAKE_BUILD_PARALLEL_LEVEL=6"} {
		if !strings.Contains(o, w) {
			t.Errorf("missing %s in %s", w, o)
		}
	}
	if o := (&Env{}).poolOpts(); len(o) != 0 {
		t.Errorf("default: %v", o)
	}
}
