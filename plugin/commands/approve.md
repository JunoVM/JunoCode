---
description: Answer a pending junocode approval.
argument-hint: "NAME yes|no|always"
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode:approve

Call the junocode MCP tool `junocode_approve`.

Parse `$ARGUMENTS` as: `NAME yes|no|always`: the instance name, then the
decision. Take the newest session and its `pending_approval` from
`junocode_status`, and pass the approval's `class` and `summary` to
`junocode_approve` with the decision: both are required and the call is
refused when either differs from the pending action, so your own
permission rules see the real action. Present the result in a few lines:
the session and the decision recorded. `always` in a driven run covers
only that exact action, never the whole class, so never choose it
unprompted: show the user the approval's summary and ask first.
