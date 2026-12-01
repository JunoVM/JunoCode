---
description: Answer a pending junocode approval.
argument-hint: "NAME CALL_ID allow|deny|always"
---

<!-- Copyright 2026, Dario Casalinuovo. All rights reserved. -->

# /junocode:approve

Call the junocode MCP tool `junocode_approve`.

Parse `$ARGUMENTS` as: `NAME CALL_ID allow|deny|always` — the instance name,
the pending call id, then the decision. Present the result in a few lines: the
call id and the decision recorded. `always` sets the instance's policy for
every later call of that class, so never choose it unprompted — show the
user the approval's summary and ask first.
