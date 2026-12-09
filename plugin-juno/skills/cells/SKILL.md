---
name: cells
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

## Images

juno imports images from local files only; it never pulls from a registry.
On the host shell:

    juno image import FILE|DIR NAME   # docker save tar, OCI layout (dir or tar), or any rootfs tar (.gz/.xz/.zst)
    juno image ls [--json]
    juno image inspect NAME
    juno image rm NAME

Names: letters, digits and `. _ : -`, up to 128 characters (`debian:trixie`).
Start a cell on one with `options: ["--root","image:NAME"]` (spec key
`root = image:NAME`): the layers are read-only lowers under a private upper;
the image's env, cwd and command are defaults. On `backend: "qemu"` the layers
boot as an overlay in the guest, packed once into a squashfs cache under
`$JUNO_DATA_DIR/.images/sqfs/` when `mksquashfs` is on PATH
(`--qemu.image-cache=off` uses plain shares instead).

A non-root image user is honoured: the cell runs as that uid/gid (with a full
idmap when available, otherwise a warning). It refuses together with
`--keep-cap`, `--mount allow` or nesting.

## qemu host cell

`qemu.host-cell` is `on` by default: qemu, virtiofsd and qemu-img run inside an
ns cell (host root read-only, Landlock, seccomp). Pass
`--qemu.host-cell=off` only where that cell cannot start (no user namespaces).

Guest network: `10.0.3.0/24`, the host-side gateway at `10.0.3.2`, DNS at
`10.0.3.3`. `--net nat:host` / `nat:lan` work on qemu: the host cell gets that
mode, so the guest reaches host services through `10.0.3.2`.

## Other juno options worth knowing

All are `juno run` options (pass them in `options`) and spec keys; the full
tables are junovm's `docs/cli.md` and `docs/spec.md`.

- Chroot options, `dir:`/`overlay` roots, ns only: `--mount allow|deny`,
  `--userspec USER[:GROUP]`, `--groups G1,G2`, `--host-ns pid|net|ipc|uts`
  (repeatable), `--isolate` (undo every `host-ns`), `--proc fresh|host|none`,
  `--sys none|host`, `--dev cell|host|none`, `--pristine-root yes|no`,
  `--ctty new|keep`. Only with the user's request: they widen the cell.
- Delegation: `--delegate` (needs `--name`, not with `--nesting`) gives the
  cell a sub-broker at `/run/juno.sock`; `--delegate-max-cells N`,
  `--delegate-max-mem B`, `--delegate-max-disk B`, `--delegate-max-pids N` cap
  its descendants. A child started with `delegate = yes` delegates again, and
  its children are charged to every delegating ancestor. A delegated child's
  cgroup nests inside the parent's. With a mem/disk/pids quota set, every child must set its own `--mem`, `--disk-max`, `--pids`. junoworks
  runs this way with `junoworks cell --name N --quota cells=16,mem=16G,disk=32G,pids=4096 ...`
  (junoworks `docs/cell.md`).
- `--mem-fallback rlimit`: accept a per-process `RLIMIT_AS` when no delegated
  cgroup is usable; otherwise `--mem` refuses to start there.
- Egress routes keep upstream connections alive in a pool;
  `JUNO_ROUTE_IDLE_MS` (default 300000) drops idle ones.
- Docker backend: host CLI only (`backend` here takes `ns` or `qemu`):
  `juno run --backend docker --docker.image REF -- cmd`. The image must already
  be in the local daemon (`--pull=never`); add `--dry-run` to print the
  `docker run` line. The docker daemon is root-equivalent: use it only when
  the user asks.

## Working on juno itself (junovm tree)

- Gate: `make test-locked` (lock file `JUNO_TEST_LOCK`, default
  `/tmp/juno-suite.lock`; runs `make test`, which builds first). The lock keeps
  two suites from overlapping; the short private runtime dir it creates keeps sockets within 107 bytes and away from the
  user's own cells. The cgroup rerun in a delegated systemd scope
  needs `JUNO_TEST_SYSTEMD_SCOPE=1`.
- Focused scripts: `tests/image_store.sh`, `tests/image_root.sh`,
  `tests/qemu_image.sh`, `tests/qemu_hostcell.sh`, `tests/chroot_opts.sh`,
  `tests/delegate.sh`, `tests/route_keepalive.sh`, `tests/docker_dryrun.sh`.
  `make test-docker` needs `debian:trixie` already loaded in the local daemon
  (`JUNO_DOCKER=1`); `make test-qemu` runs the qemu set.

## Rules

- Never push. No sudo, installs or downloads; network is IPv4 only.
- Kill only the cells and PIDs you started; never `pkill` by name.
- Never bind or read `~/.config/junocode/secrets` or assistant auth files.
