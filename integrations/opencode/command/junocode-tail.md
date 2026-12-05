---
description: Show the last entries of a junocode run's transcript.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-tail

Arguments: NAME

Call the junocode MCP tool `junocode_tail`.

opencode lists it as junocode_junocode_tail.

Parse `$ARGUMENTS` as: `NAME` — the instance name. The tool also needs the
session: take the newest one from `junocode_status`. Present the result in a few
lines: what the run did recently, filtering with `kinds` when the user asked
for a kind. Read only: it never starts a daemon.
