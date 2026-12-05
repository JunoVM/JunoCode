---
description: Start a junocode run in a named instance and report where it goes.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# /junocode-spawn

Arguments: NAME WORKSPACE PLAN_FILE [prompt...]

Call the junocode MCP tool `junocode_spawn`.

opencode lists it as junocode_junocode_spawn.

Parse `$ARGUMENTS` as: `NAME WORKSPACE PLAN_FILE [prompt...]` — the instance
name, the absolute workspace directory, the plan file (absolute, inside the
workspace), then an optional one- or two-sentence prompt. `prompt` is required
by the tool: without one, pass "Follow the plan in PLAN_FILE." with the plan's
path. Report back in a few lines: the session id and that the first turn
started.

- Refuse without an existing plan file.
- Ask the user first: a run spends provider tokens.

Do not start a daemon any other way, and do not poll in a tight loop: read
`junocode_status` instead.
