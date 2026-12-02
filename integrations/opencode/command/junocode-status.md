---
description: Report the state of a junocode run.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-status

Arguments: NAME

Call the junocode MCP tool `junocode_status`.

opencode lists it as junocode_junocode_status.

Parse `$ARGUMENTS` as: `NAME` — the instance name. Present the result in a few
lines: state (`running`, `idle`, `approval`, `dead`), last turn-end reason,
steps against the limit, tokens and any pending approval. Never start a
daemon here.
