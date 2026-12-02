---
description: Stop a juno cell and remove it.
argument-hint: "NAME [--keep]"
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /juno:stop

Call the juno MCP tool `juno_stop`, then `juno_rm` with the same name.

Parse `$ARGUMENTS` as: `NAME`, then an optional `--keep`, which skips the
`juno_rm`. Report what was done.
