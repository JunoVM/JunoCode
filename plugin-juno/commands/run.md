---
description: Start a command in a new juno cell.
argument-hint: "NAME [--backend ns|qemu] [--workspace DIR] -- COMMAND..."
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /juno:run

Call the juno MCP tool `juno_run`.

Parse `$ARGUMENTS` as: `NAME`, then optional `--backend ns|qemu` and
`--workspace DIR` (an absolute directory, mounted at `/work`), then `--`
and the command words. The preset is `agent` unless the user names another.
A `qemu` run needs `options` `--qemu.kernel=KERNEL` and
`--qemu.initrd=INITRD`; ask for them when missing. It is a dry run (it prints what juno would start) unless the user
explicitly asks to boot; only then pass `boot: true`. Report the cell name
and pid, or the dry-run output.
