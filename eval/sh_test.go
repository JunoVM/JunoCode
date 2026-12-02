// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package eval

import (
	"os/exec"
)

func execSh(dir, cmd string) string {
	c := exec.Command("sh", "-c", cmd)
	c.Dir = dir
	out, _ := c.CombinedOutput()
	return string(out)
}
