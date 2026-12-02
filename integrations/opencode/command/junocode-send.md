---
description: Send text to a running junocode session.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-send

Arguments: NAME TEXT...

Call the junocode MCP tool `junocode_send`.

opencode lists it as junocode_junocode_send.

Parse `$ARGUMENTS` as: `NAME TEXT...` — the instance name, then the rest is the
message to append to the session. Present the result in a few lines: that the
message was sent and the session id it went to.
