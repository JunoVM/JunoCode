---
description: Answer a pending junocode approval.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-approve

Arguments: NAME CALL_ID allow|deny|always

Call the junocode MCP tool `junocode_approve`.

opencode lists it as junocode_junocode_approve.

Parse `$ARGUMENTS` as: `NAME CALL_ID allow|deny|always` — the instance name,
the pending call id, then the decision. Present the result in a few lines: the
call id and the decision recorded. `always` sets the instance's policy for
every later call of that class, so never choose it unprompted — show the
user the approval's summary and ask first.
