// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package agenttest has a sandbox that runs commands directly on the host.
// It isolates nothing; it exists so the agent loop can be tested without juno.
package agenttest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// Local runs commands in Dir on the host.
type Local struct{ Dir string }

func (l Local) Exec(ctx context.Context, argv []string, out *os.File) (int, error) {
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Dir, c.Stdout, c.Stderr = l.Dir, out, out
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent"}
	err := c.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ee.ExitCode(), nil
	}
	return 0, err
}

// ExecNet always fails the way a policy that forbids networking does.
func (l Local) ExecNet(ctx context.Context, argv []string, out *os.File) (int, error) {
	return 0, fmt.Errorf("juno: POLICY_DENIED: policy denied: allow-net: nat is not allowed")
}

// Spawn runs the command like Exec.
func (l Local) Spawn(ctx context.Context, argv []string, out *os.File) (int, error) {
	return l.Exec(ctx, argv, out)
}
