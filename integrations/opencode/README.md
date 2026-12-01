# opencode integration

<!-- Copyright 2026, Dario Casalinuovo. All rights reserved. -->

The opencode version of the Claude Code plugin in `plugin/`: the same junocode
MCP server (`bin/junocode-mcp`), the same seven commands and the same guidance,
in opencode's formats.

## Manual install

1. Copy `command/*.md` to `~/.config/opencode/command/` (or
   `PROJECT/.opencode/command/` for one project).
2. Copy `junocode.md` anywhere you like.
3. Merge the `mcp` and `instructions` entries of `opencode.json` into your
   opencode config (user or project), replacing the placeholders with
   absolute paths: `JUNOCODE_BIN` is junocode's `bin/` after
   `make build plugin`, `JUNOCODE_SHARE` is the directory holding
   `junocode.md`.

This only adds entries to opencode's config; it never touches opencode's
auth or account files.

`junocode integrate opencode` will automate all of this (coming).
