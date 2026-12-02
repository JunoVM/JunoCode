// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"os"
	"strings"
	"testing"
)

// nopPool is a pool that exists only to offer spawn_agent.
type nopPool struct{}

func (nopPool) Size() int { return 1 }
func (nopPool) Exec(context.Context, string, bool, []string, *os.File) (int, error) {
	return 0, nil
}
func (nopPool) Status(context.Context, string) (SlotStatus, error) { return SlotStatus{}, nil }
func (nopPool) Stop(context.Context, string) error                 { return nil }
func (nopPool) Reset(context.Context, string) error                { return nil }
func (nopPool) Upper(context.Context, string) (Layer, error)       { return Layer{}, nil }

// The spawn_agent sentence joins the system prompt only when the tool is
// offered, and the default step cap is 100.
func TestSpawnPromptAndMaxSteps(t *testing.T) {
	a := New(Config{Workspace: t.TempDir(), Pool: nopPool{}})
	if a.tools["spawn_agent"] == nil {
		t.Fatal("spawn_agent missing with a pool")
	}
	if !strings.Contains(a.msgs[0].Content, "give it to spawn_agent with one narrow question") {
		t.Fatalf("spawn sentence missing:\n%s", a.msgs[0].Content)
	}
	if a.cfg.MaxSteps != 100 {
		t.Fatalf("MaxSteps %d, want 100", a.cfg.MaxSteps)
	}
	c := New(Config{Workspace: t.TempDir(), CoreTools: true})
	if c.tools["spawn_agent"] != nil {
		t.Fatal("spawn_agent kept with CoreTools")
	}
	if strings.Contains(c.msgs[0].Content, "give it to spawn_agent") {
		t.Fatal("spawn sentence without the tool")
	}
}
