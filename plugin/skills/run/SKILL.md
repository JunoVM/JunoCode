---
name: run
description: 'Drive a junocode run from Claude Code through the junocode MCP tools: spawn an agent in its own instance, watch it, answer approvals, read its transcript, stop it. Use when the user asks to run or delegate a coding task with junocode, or to check on, approve, cancel or stop a junocode agent.'
---

<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->

# junocode runs

The plugin's MCP server (`plugin:junocode:junocode`) drives junocode: one
named instance per job, a state root with its own config, data and daemon,
working in one workspace. Every tool takes `name` (the instance, or a path to
its state root). Claude Code prefixes them: `junocode_spawn` arrives as
`mcp__plugin_junocode_junocode__junocode_spawn`, and so on.

- `junocode_spawn` creates or reuses the instance, starts its daemon, opens a
  session and sends the prompt. The only tool that starts a daemon.
- `junocode_list`, `junocode_status` read state; they never start one.
- `junocode_send`, `junocode_approve`, `junocode_cancel`, `junocode_stop`
  steer the run; `junocode_tail`, `junocode_output` read its transcript.

## Before the first run

The instance's config inherits the provider from the host's
`~/.config/junocode/config`, so that config must name a working provider
(`provider = mock:/abs/SCRIPT.json` is passed through too, for a trial run with
no tokens spent; each scripted response answers once per user turn, see
`docs/config.md`). On a host without a delegated cgroup add
`mem-fallback = rlimit` there, or every spawn fails with ENOTSUP. The instance
config is written once, at the first spawn: later changes to the host config
do not reach an existing instance, so edit its own
`STATE_ROOT/config/junocode/config` or use a new name. The written config
carries only the provider, model, profiles, `juno-bin`, `mem-fallback`,
`show-reasoning`, `max-steps` and the approvals; cell keys such as
`cell-image = NAME` (an image from `juno image import`), `cell-mem`,
`cell-disk-max`, `cell-pids` (bytes, bytes, count) or `cell-backend = qemu`
go into that instance file by hand, before the run. The state root is
`$JUNOCODE_RUNS/NAME`, else `$XDG_DATA_HOME/junocode-runs/NAME`, else
`~/.local/share/junocode-runs/NAME`; its daemon socket path (`STATE_ROOT/run/junocode/sock`) may be at most
107 bytes, so keep it short.
`junocode_spawn` finds `junocoded` next to the MCP server (`bin/junocoded`),
then `JUNOCODE_BIN`, then `PATH`, and `juno` through `JUNO_BIN`, `juno-bin`
in the config, next to the MCP server, or `PATH`; `make build` in the
junocode tree puts `junocoded` in `bin/`, and `make juno` builds a
diversified `juno` there (needs `../junovm` and `../xdlinker` checkouts).
`junocode_list` shows what is already there. Ask the
user before the first spawn: a run spends that provider's tokens.

## Starting a run

1. Write the plan file first, inside the workspace: one small job, the files
   and functions to start from, the exact test commands to run after each
   step, what not to touch. A run without a plan wastes most of its time on
   design, and spawn refuses without one.
2. `junocode_spawn` with `name` (letters, digits, `.`, `_`, `-`, or a state
   root path), `workspace` (absolute) and `plan_file` (absolute, already
   written). `prompt` is a sentence or two pointing at the plan file, not the
   plan itself. It answers with the session id.
3. The first turn starts at once. Right after the spawn, start a background
   Bash job per run: `junocode wait --root STATE_ROOT --timeout 4h SESSION` (the state root
   of the instance, see above). It exits when
   the turn ends or an approval waits, so Claude Code wakes you with no
   polling: exit 0 means the turn ended (`junocode_status`, then `tail`),
   exit 2 means an approval is waiting (answer it, then start the wait
   again). Do not poll in a tight loop and do not sleep. A turn takes
   minutes, not seconds.

## Watching a run

`junocode_status` reports `running`, `idle`, `approval` or `dead`, the last
turn-end reason (`final`, `max_steps`, `budget`, `loop`, `empty`, `cancelled`,
`error`), steps against the limit, tokens, files written and the pending
approval. Then:

- `approval`: answer it, below.
- `idle` with `turn_end final`: `junocode_tail` for the last entries (filter
  with `kinds`; `junocode_output` for one call's full output by `call_id`),
  then report what the run changed and what it actually verified; run the
  tests yourself before claiming anything works.
- `running`: leave it alone and check again later.
- `loop`, `empty` or nothing written for a long time: `junocode_cancel` and
  start again with a tighter plan.
- `error` or `dead`: the turn died upstream or the daemon went away. If the
  daemon answers, `junocode_send` "continue" resumes the session; otherwise
  `junocode_spawn` again with `continue_from` naming this instance, which
  seeds a new session from its last status.

## Approvals

An approval carries a class (`run`, `write`, `network`, `spawn`) and a
summary. `junocode_approve` takes `decision` (`yes`, `no` or `always`)
together with `class` and `summary`, copied verbatim from
`pending_approval` in `junocode_status`: the call is refused when either
differs from the pending action, so what is approved is exactly what the
host judges.

Spawn's `approvals` sets how much reaches you. `host`, the default: the
cell is the boundary, so commands and workspace writes run without
asking and only network access and new sub-agents ask. `strict`: every
class goes through junocode's fixed `auto` rules and the rest asks.
`local`: the instance's own `approve.*` settings. When an approval does
reach you, your own permission rules or `auto` mode decide; show the
user the summary when in doubt, never answer `always` unprompted, and
remember that in a driven run `always` covers only that exact action
(that class and summary), never the whole class.

## Finishing

`junocode_send` sends findings or a follow-up to the session,
`junocode_cancel` ends the turn and keeps the session, `junocode_stop`
shuts the instance's daemon down (it refuses while a turn runs unless
`force`). Stop the instance when the job is done — otherwise its daemon
stays up — and reuse the same `name` for the next job in that workspace.

## Commands and live watching

The plugin ships seven slash commands, each a thin front end for one MCP
tool and its `$ARGUMENTS`:

- `/junocode:spawn NAME WORKSPACE PLAN_FILE [prompt...]`
- `/junocode:status NAME`, `/junocode:tail NAME`, `/junocode:send NAME TEXT...`
- `/junocode:approve NAME yes|no|always`
- `/junocode:stop NAME`, `/junocode:list`

`junocode_cancel` and `junocode_output` have no command: call them directly.

In a terminal, `junocode tail -f NAME` follows a run live: it prints the last
records and then every appended one until the session ends.

## Rules

- Trials use `provider = mock:SCRIPT`; never start a real-provider run
  without the user's say-so. Never read `~/.config/junocode/secrets`.
- Never push. No sudo, installs or downloads. Network is IPv4 only.
- Stop only instances you spawned; kill only PIDs you started.
- Working on junocode itself: `go vet ./... && go test ./...` before every
  commit; `make check-plugin` for the plugin JSON; `make test-it` needs
  `.testbin/juno` and `.testbin/juno-init`.
