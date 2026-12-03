// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/store"
)

// An agent turn on juno's qemu backend: the tools run in a VM whose PID 1 is
// juno's guest init. Needs JUNOCODE_QEMU_KERNEL and JUNOCODE_QEMU_INITRD
// besides the usual IT setup; it boots qemu, so it never runs by default.
// Slots (spawn_cell, cell_*) need copy-on-write binds, which are ns-only.
func TestITQemuAgent(t *testing.T) {
	kernel, initrd := os.Getenv("JUNOCODE_QEMU_KERNEL"), os.Getenv("JUNOCODE_QEMU_INITRD")
	if kernel == "" || initrd == "" {
		t.Skip("set JUNOCODE_QEMU_KERNEL and JUNOCODE_QEMU_INITRD (boots qemu)")
	}
	script := steps(
		[]string{
			tc("vm", "bash", map[string]any{"command": "cat /proc/1/cmdline; echo; echo INVM"}),
			tc("w", "write", map[string]any{"filePath": "notes.txt", "content": "one\n"}),
		},
		[]string{
			tc("e", "edit", map[string]any{"filePath": "notes.txt", "oldString": "one", "newString": "two"}),
			tc("sh", "bash", map[string]any{"command": "cat notes.txt; echo x > made.txt; echo x > /etc/juno-pwned"}),
		})
	e := newITCfg(t, script, func(c *store.Config) {
		c.CellBackend, c.CellQemuKernel, c.CellQemuInitrd = "qemu", kernel, initrd
	})
	res, all := e.agentRun("", "approve")
	if s := summary(res["vm"]); !ok(res["vm"]) || !strings.Contains(s, "/init") || !strings.Contains(s, "INVM") {
		t.Fatalf("bash did not run in the guest: %v\n%v", res["vm"], all)
	}
	if !ok(res["w"]) || !ok(res["e"]) {
		t.Fatalf("write/edit: %v %v", res["w"], res["e"])
	}
	if s := summary(res["sh"]); !strings.Contains(s, "two") {
		t.Fatalf("the edit is not visible in the guest: %v", res["sh"])
	}
	if b, _ := os.ReadFile(filepath.Join(e.work, "made.txt")); string(b) != "x\n" {
		t.Fatal("a guest write did not reach the workspace")
	}
	if _, err := os.Stat("/etc/juno-pwned"); err == nil {
		t.Fatal("the guest wrote to the host root")
	}
}
