---
description: 'Run commands in juno cells through the juno MCP tools: rootless sandboxes with no network by default. Use for anything downloaded, generated or not yet reviewed: build scripts, test suites of unknown code, installers, binaries from the web.'
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# juno cells

The plugin's MCP server (`plugin:juno:juno`) runs the juno CLI. Claude Code
prefixes the tools: `juno_run` arrives as `mcp__plugin_juno_juno__juno_run`.

Use a cell instead of the host shell for anything downloaded, generated or
unreviewed. The `agent` preset is the default: no network, a strict seccomp
allowlist, pid and memory caps, the host root read-only and the home
directory hidden.

- `juno_run` starts a cell: `name`, `command` (words), `workspace` (one
  absolute directory, mounted read-write at `/work`, the working directory).
  Use a long-lived command such as `["sleep","infinity"]` to keep a cell for
  several `juno_exec` calls.
- `juno_exec` runs a command in a running cell and returns `exit`, `stdout`,
  `stderr` (64 KiB each) and `truncated`. A non-zero exit is a result, not an
  error.
- `juno_logs`, `juno_status`, `juno_list` read state.
- `juno_stop` then `juno_rm` end a cell. Always remove the cells you start.
- `juno_snapshot` needs an overlay root: start the cell with
  `options: ["--root","overlay","--layer","/"]` (the host root as the
  lower layer; an overlay without a layer fails to start).

Network stays off unless the user asks for it; then pass the narrowest
option, e.g. `options: ["--egress-proxy-allow","deb.debian.org:443"]`, never
`--net host`. Never pass options that weaken the preset (`--seccomp off`,
`--preset none`, `--keep-cap`) unless the user asks for that.

`backend: "qemu"` is a dry run unless `boot` is true; boot only when the
user asks. Both the dry run and a boot need `--qemu.kernel=` (e.g. the host's
`/boot/vmlinuz-*`) and `--qemu.initrd=` in `options`; without them juno exits
125. A real boot is still experimental and also needs `JUNO_QEMU_BOOT=1` in
the server's environment. The initrd comes from `make initrd` in the juno tree.
