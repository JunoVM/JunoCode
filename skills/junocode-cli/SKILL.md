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

Pick a name and a state root, and export the five XDG variables that point into it:

    ROOT=$HOME/.local/share/junocode-runs/NAME
    mkdir -p $ROOT/config/junocode $ROOT/run $ROOT/data $ROOT/state $ROOT/cache
    chmod 700 $ROOT/run
    export XDG_CONFIG_HOME=$ROOT/config XDG_RUNTIME_DIR=$ROOT/run \
           XDG_DATA_HOME=$ROOT/data XDG_STATE_HOME=$ROOT/state XDG_CACHE_HOME=$ROOT/cache

Copy `~/.config/junocode/config` to `$ROOT/config/junocode/config` so the instance has a working provider. Never print or copy the secrets directory. Add `mem-fallback = rlimit` when the host has no delegated cgroup. The socket path must stay under 107 bytes, so keep the root short.

`junocode` starts `junocoded` by itself when the socket is missing. `JUNOCODE_BIN` and `JUNO_BIN` name the daemon and the juno binary when they are not on `PATH`.

## Write the plan first

Put a plan file inside the workspace: one small job, the files and functions to start from, the exact test commands to run after each step, and what not to touch. An agent without a plan spends most of its time on design.

## Start the run

A message piped into the chat is read up to a blank line, so one prompt is one message. End with `:q` to leave while the session keeps running:

    printf 'Read PLAN.md and do the job it describes.\n\n:q\n' | junocode -C /abs/workspace

`junocode list` shows the session id and its state. Run the pipe in the background if you want your shell back.

## Wait without polling

    junocode wait --root $ROOT SESSION --timeout 4h

It blocks until the turn ends or an approval waits, prints one line and exits:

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

Reasons `final` and `max_steps` are normal ends. `loop`, `empty` or a long stretch with no writes mean the plan was too loose: kill the run and start again with a tighter one. `error` is an upstream failure; resume the session with `junocode SESSION` and type `continue`.

Report what the run changed and what you checked yourself. Run the tests before saying anything works.

## Approvals

The agent asks before it runs, writes, uses the network or spawns cells, depending on the instance's `approve.*` keys. `junocode wait` exits 2 and prints the class and summary. Show them to the user and ask. Then answer by attaching; from a script, send the answer as its own message, which means a blank line after it:

    printf 'y\n\n' | junocode SESSION      # n denies, a means always

The agent carries on, and `junocode wait` ends with the turn as before. Never answer `a` (always) without the user's say-so: it sets the policy for that class for every later run.

## Finish

`junocode kill SESSION` ends a session; add `-purge` to forget a finished one. Stop the instance's daemon when the job is done, and reuse the same name for the next job in that workspace.
