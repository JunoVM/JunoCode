---
description: Answer a pending junocode approval.
argument-hint: "NAME yes|no|always"
---

<!-- Copyright 2026, Dario Casalinuovo. All rights reserved. -->

# /junocode:approve

Call the junocode MCP tool `junocode_approve`.

Parse `$ARGUMENTS` as: `NAME yes|no|always` — the instance name, then the
decision. The tool also needs the session: take the newest one from
`junocode_status`. Present the result in a few lines: the session and the
decision recorded. `always` sets the instance's policy for
every later call of that class, so never choose it unprompted — show the
user the approval's summary and ask first.
