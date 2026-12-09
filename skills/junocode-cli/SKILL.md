---
name: junocode-cli
description: Hand a coding task to a junocode agent from the command line, with no plugin and no MCP server. Use when the user asks to delegate, run or check on a junocode agent and only the junocode binaries are installed.
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# Running junocode from the shell

This is the plugin-free version of the junocode workflow. Everything below uses the `junocode` binary and nothing else. Each job gets its own instance: a directory that holds its own config, data and daemon, so jobs never share state.

Ask the user before the first run. An agent spends the provider's tokens.

## Set up an instance

Pick a name and a state root, and export the five XDG variables that point into it. The root is `$JUNOCODE_RUNS/NAME` (the same place `junocode tail NAME` and the MCP server look), so set `JUNOCODE_RUNS` once and keep it short:

    export JUNOCODE_RUNS=${JUNOCODE_RUNS:-$HOME/.local/share/junocode-runs}
    ROOT=$JUNOCODE_RUNS/NAME
    mkdir -p $ROOT/config/junocode $ROOT/run $ROOT/data $ROOT/state $ROOT/cache
    chmod 700 $ROOT/run
    export XDG_CONFIG_HOME=$ROOT/config XDG_RUNTIME_DIR=$ROOT/run \
           XDG_DATA_HOME=$ROOT/data XDG_STATE_HOME=$ROOT/state XDG_CACHE_HOME=$ROOT/cache

The daemon socket is `$ROOT/run/junocode/sock`; its path may be at most 107 bytes, so a deep root fails. Check with `printf %s "$ROOT/run/junocode/sock" | wc -c`.

Write `$ROOT/config/junocode/config` once, before the first run; the daemon reads it at start, so edit it (and restart a running daemon with SIGTERM to its PID) rather than expecting later changes to the host config to reach it. Start from a copy of `~/.config/junocode/config` so the instance has a working provider. Never print, read or copy the secrets directory (`~/.config/junocode/secrets`): the config names a secret file, it never holds one. Because `XDG_CONFIG_HOME` now points into the root, add `secrets-dir = $HOME/.config/junocode/secrets` (the expanded absolute path) to the copy so the provider still finds its key. Useful keys (all in `docs/config.md`):

- `provider = mock:/abs/script.json`: a scripted model, no tokens spent, for trials and tests. Each response entry answers once per user turn (`{"responses":[{"match":"list","text":"try ls","command":"ls -la"},{"text":"default answer"}]}`).
- `mem-fallback = rlimit`: needed on a host without a delegated cgroup, or cells fail with ENOTSUP.
- `cell-image = NAME`: agent cells start on `root = image:NAME` (import it first with `juno image import`, see `plugin-juno/skills/cells/SKILL.md`).
- `cell-mem`, `cell-disk-max`, `cell-pids` (bytes, bytes, count): cap every cell the daemon starts; `junocoded -cell-mem N -cell-disk-max N -cell-pids N` overrides them.
- `cell-backend = qemu` with `cell-qemu-kernel` and `cell-qemu-initrd` (absolute paths): agent cells as VMs.

## Write the plan first

Put a plan file inside the workspace: one small job, the files and functions to start from, the exact test commands to run after each step, and what not to touch. An agent without a plan spends most of its time on design. Name the exact edits and the test command; review the diff before committing.

For a git worktree, the cell must also see the main repository's `.git`, which the worktree's `gitdir:` link points into.

## Start the run

A message piped into the chat is read up to a blank line, so one prompt is one message. End with `:q` to leave while the session keeps running:

    printf 'Read PLAN.md and do the job it describes.\n\n:q\n' | junocode -C /abs/workspace

`junocode list` shows the session id and its state. Run the pipe in the background if you want your shell back.

## Wait without polling

    junocode wait --root $ROOT --timeout 4h SESSION

Put the flags before SESSION. It blocks until the turn ends or an approval waits, prints one line and exits:

| exit | line | meaning |
|---|---|---|
| 0 | `turn_end reason=R steps=N/MAX writes=W` | the turn is over; read the tail |
| 2 | `approval class=C summary=S` | the agent is waiting for you |
| 3 | `dead daemon not answering` | the daemon is gone |
| 4 | `timeout` | still running |

Turns take minutes. Don't loop on it and don't sleep-poll.

## Read the result

    junocode tail -n 40 $ROOT          # last transcript entries
    junocode tail -f $ROOT             # follow live

Reasons `final` and `max_steps` are normal ends. `loop`, `empty` or a long stretch with no writes mean the plan was too loose: kill the run and start again with a tighter one. `error` is an upstream failure (such as a provider 502); resume once, from the workspace with the instance's XDG variables exported: `printf 'continue\n\n:q\n' | junocode SESSION`. If the resumed run makes no progress, kill it.

Report what the run changed and what you checked yourself. Run the tests before saying anything works.

## Approvals

The agent asks before it runs, writes, uses the network or spawns cells, depending on the instance's `approve.*` keys. `junocode wait` exits 2 and prints the class and summary. Show them to the user and ask. Then answer by attaching; from a script, send the answer as its own message, which means a blank line after it:

    printf 'y\n\n' | junocode SESSION      # n denies, a means always

The agent carries on, and `junocode wait` ends with the turn as before. Never answer `a` (always) without the user's say-so: it sets the policy for that class for every later run.

## Finish

`junocode kill SESSION` ends a session; `junocode kill -purge SESSION` also forgets a finished one. A daemon the client started on its own exits after 10 idle minutes (`daemon-idle-exit`); there is no stop subcommand, so to stop it sooner send SIGTERM to that daemon's PID only, and reuse the same name for the next job in that workspace.

## Working on junocode itself

- Gate before every commit: `go vet ./... && go test ./...` (or `make vet test`). `make check-plugin` checks every JSON file under `plugin/`, `plugin-juno/` and `integrations/`.
- `make test-it` starts real cells; it needs `.testbin/juno` and `.testbin/juno-init` (or `JUNO_BIN`, `JUNO_INIT`). Each test uses private `XDG_*` dirs.
- Trials use `provider = mock:SCRIPT`, never a real provider. `make eval` spends real tokens: only on the user's explicit request.
- For a live daemon or cells outside the tests, use a short private `XDG_RUNTIME_DIR` (e.g. `mktemp -d /tmp/jr.XXXX`, mode 700) so the socket stays within 107 bytes and never meets the user's own sessions.

## Rules

- Never push; commits stay local. Network is IPv4 only.
- No sudo, no package installs, no downloads.
- Kill only the PIDs you started; never `pkill` by name.
- Never read `~/.config/junocode/secrets` or any assistant's auth files.

