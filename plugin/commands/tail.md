---
description: Show the last entries of a junocode run's transcript.
argument-hint: "NAME"
---

<!-- Copyright 2026, Dario Casalinuovo. All rights reserved. -->

# /junocode:tail

Call the junocode MCP tool `junocode_tail`.

Parse `$ARGUMENTS` as: `NAME` — the instance name. Present the result in a few
lines: what the run did recently, filtering with `kinds` when the user asked
for a kind. Read only: it never starts a daemon.
