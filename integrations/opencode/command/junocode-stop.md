---
description: Shut down a junocode instance's daemon.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-stop

Arguments: NAME

Call the junocode MCP tool `junocode_stop`.

opencode lists it as junocode_junocode_stop.

Parse `$ARGUMENTS` as: `NAME` — the instance name. Present the result in a few
lines: whether the daemon is down, or that it refused because a turn is still
running (use `force` only when the user asks for it). Stop the instance when
its job is done; its daemon otherwise stays up.
