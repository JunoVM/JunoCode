---
description: List junocode instances and their state.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-list

Call the junocode MCP tool `junocode_list`.

opencode lists it as junocode_junocode_list.

It takes no arguments: ignore `$ARGUMENTS`. Present the result in a few
lines: each instance's name, state and workspace, with the newest first.
`junocode_list` reads state only and never starts a daemon.
