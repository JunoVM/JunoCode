---
description: Report the state of a junocode run.
argument-hint: "NAME"
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode:status

Call the junocode MCP tool `junocode_status`.

Parse `$ARGUMENTS` as: `NAME` — the instance name. Present the result in a few
lines: state (`running`, `idle`, `approval`, `dead`), last turn-end reason,
steps against the limit, tokens and any pending approval. Never start a
daemon here.
