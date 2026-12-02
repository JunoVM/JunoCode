---
description: Answer a pending junocode approval.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-approve

Arguments: NAME [SESSION] yes|no|always

Call the junocode MCP tool `junocode_approve`.

opencode lists it as junocode_junocode_approve.

Parse `$ARGUMENTS` as: `NAME [SESSION] yes|no|always`: the instance name,
optionally the session (default: the newest), then the decision. Read the
pending approval's `class` and `summary` from `junocode_status`
(`pending_approval`) and pass them to `junocode_approve` with the decision:
both are required and the call is refused when either differs from the
pending action, so the host's own permission rules (or its `auto` mode)
see and judge the real action. Present the result in a few lines: the
approval id and the decision recorded. `always` in a driven run covers
only that exact action, never the whole class, so never choose it
unprompted: show the user the approval's summary and ask first.
