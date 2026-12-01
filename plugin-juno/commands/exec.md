---
description: Run a command in a running juno cell.
argument-hint: "NAME -- COMMAND..."
---

<!-- Copyright 2026, Dario Casalinuovo. All rights reserved. -->

# /juno:exec

Call the juno MCP tool `juno_exec`.

Parse `$ARGUMENTS` as: `NAME`, `--`, then the command words. Report the exit
status, then stdout and stderr; say so when `truncated` is set.
