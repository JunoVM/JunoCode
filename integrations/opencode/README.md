# opencode integration

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

The opencode version of the Claude Code plugins in `plugin/` and
`plugin-juno/`: the same MCP servers (`bin/junocode-mcp` and `bin/juno-mcp`),
the seven junocode commands and the same guidance, in opencode's formats.

## Manual install

1. Copy `command/*.md` to `~/.config/opencode/command/` (or
   `PROJECT/.opencode/command/` for one project).
2. Copy `junocode.md` anywhere you like.
3. Merge the `mcp` and `instructions` entries of `opencode.json` into your
   opencode config (user or project), replacing the placeholders with
   absolute paths: `JUNOCODE_BIN` is junocode's `bin/` after `make build`
   (it holds both servers; drop the `juno` entry if you only want runs),
   `JUNOCODE_SHARE` is the directory holding `junocode.md`.
4. `opencode mcp list` shows both servers `connected`.

Before the first run, `~/.config/junocode/config` must name a provider and, on
a host without a delegated cgroup, `mem-fallback = rlimit`; `junocode.md`
covers the rest (state root, socket length, `JUNO_BIN`).

This only adds entries to opencode's config; it never touches opencode's
auth or account files.

`junocode integrate opencode` installs all of this: with no flags it goes to
the user config (`$XDG_CONFIG_HOME/opencode`, default `~/.config/opencode`), and
`--project DIR` goes to one project (`DIR/.opencode`, `DIR/opencode.json`).
A `.jsonc` config is never edited: its entries are printed to add by hand,
a `.json` config is merged and backed up first, and `--bin DIR` points at the
directory holding `junocode-mcp` (the `juno` entry is added when `juno-mcp` is
there too). `--remove` uninstalls it; `--dry-run` only prints actions.
