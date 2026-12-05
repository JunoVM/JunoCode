<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->
# junocode

junocode is an AI coding agent for the terminal, and a smart shell you can ask questions. The difference from most coding agents is where the work happens: every command the agent runs, and your shell too, runs inside a [juno](https://github.com/JunoVM/JunoVM) cell. The agent gets your project directory and a read-only view of the system. It doesn't get the rest of your home, your ssh keys, or the network, unless you allow it. Your API key stays outside the cell as well; juno adds it to requests on the way out.

You can use it in three ways:

- **Agent chat** (`junocode`): describe a task, watch the agent read, edit and run commands, and approve what it wants to do.
- **Smart shell** (`junocode shell`): your normal bash, in a cell, where `?question` at an empty prompt asks the model. It sees the recent output, so "why did that fail?" just works.
- **Driven by another agent**: an MCP server lets Claude Code or opencode start junocode runs, watch them and answer their approvals.

## How it fits together

- `junocoded` is a small per-user daemon. It owns the sessions, keeps the transcripts and talks to the model provider. It listens on `$XDG_RUNTIME_DIR/junocode/sock` (protocol in `docs/protocol.md`).
- `junocode` is the terminal client. It starts the daemon when it's needed, and a session keeps running when you close the client, so you can come back to it.
- Cells are started through the `juno` command and juno's control socket, using juno's Go client. The daemon never links juno in.

## Install

You need Go 1.24 and a working juno (`juno` and `juno-init`; see the [juno README](https://github.com/JunoVM/JunoVM)).

```
make build
install -m 755 bin/junocode bin/junocoded ~/.local/bin/
```

`make build` puts everything in `bin/`: `junocode`, `junocoded`, the MCP servers `junocode-mcp` and `juno-mcp`, and `juno-shell`, a compatibility symlink to `junocode` that opens the smart shell. Copy the binaries to any directory on your `PATH` (`~/.local/bin` above), or run them from `bin/`. Keep `junocode` and `junocoded` together: the client looks for the daemon next to itself first, then on `PATH`.

junocode finds juno through `juno-bin` in its config, then `$JUNO_BIN`, then `PATH`.

The only Go dependency is juno's client module, `github.com/JunoVM/JunoVM/go`, pinned in `go.mod`. To work on both repositories at once, put a `go.work` above the two checkouts that uses `./junovm/go` and `./junocode`.

## Set up a model

Create `~/.config/junocode/config`. For example, for any OpenAI-compatible endpoint:

```
provider = openai
base-url = https://opencode.ai/zen/go/v1
model = mimo-v2.6-flash
llm-secret = opencode
session-header = x-opencode-session
```

and put the key in a file in the secrets directory (`~/.config/junocode/secrets/opencode`, mode 600), written as `Bearer KEY`. The config itself never holds secrets.

There are presets for OpenAI, Anthropic, OpenRouter, the opencode endpoints, DeepSeek, Mistral, Groq, Gemini, xAI, and for local servers (Ollama, llama.cpp, vLLM, LM Studio), and you can define several profiles and switch models inside a session. `docs/config.md` has every option.

To try things without a model, use `provider = mock:/path/script.json` (see `docs/config.md`).

## Commands

| Command | What it does |
|---|---|
| `junocode` | agent chat in the current directory |
| `junocode -C DIR` | agent chat in DIR |
| `junocode SESSION` | resume an agent session (a unique prefix of its id is enough) |
| `junocode shell [-C DIR]` | open a smart shell session and attach to it |
| `junocode attach ID` | attach to a running session |
| `junocode list` | list sessions |
| `junocode kill [-purge] ID` | end a session; `-purge` also forgets a finished one |
| `junocode tail [-f] [-n N] NAME\|ROOT [SESSION]` | print a run's transcript, one line per entry; `-f` follows it |
| `junocode wait --root DIR [--timeout 4h] SESSION` | wait until a run's turn ends or an approval is pending |
| `junocode index [--rebuild] [DIR]` | build or refresh the recall index of a directory |
| `junocode recall [-k N] QUERY` | search that index, as the agent's `recall` tool would |
| `junocode integrate opencode [--project DIR]` | install the opencode integration (`--remove` takes it out, `--dry-run` only shows what it would do) |

### In the agent chat

The reply streams as it's written. When the agent wants to run a command, write a file or go online, it asks first, and you answer `y` (yes), `n` (no) or `a` (always, for this kind of action). Ctrl-C cancels the current turn. A pasted block of text is sent as one message.

Chat commands: `:q` leaves (the session stays), `:kill` ends the session, `:compact` shortens the history, `:r` shows the last reasoning, `:help` lists the rest.

You can also pipe a prompt in. Without a terminal, each message is everything up to a blank line, so a script can send one whole prompt and then `:q`.

### In the smart shell

Everything you type goes to bash, byte for byte, except for these keys:

| Key | Does |
|---|---|
| `?question` then Enter | at an empty prompt: ask the model instead of bash |
| `Ctrl-] ?` | toggle chat mode: every line typed at an empty prompt goes to the model |
| `Ctrl-] d` | detach; the shell keeps running, `junocode attach` brings it back |
| `Ctrl-] Ctrl-]` | send a literal Ctrl-] |

A `?` only counts at a fresh prompt. Once you've typed anything, even if you deleted it again, it belongs to bash until the next prompt. There's no automatic guessing. The answer is printed in cyan, and if it suggests a command, the command is placed on your prompt for you to edit. Nothing runs until you press Enter.

The model sees your recent scrollback only while the shell is at its prompt or running ordinary commands. Full-screen programs such as editors are never captured.

## What the agent can do

Inside its cell the agent has the tools you'd expect: `bash` (including background jobs), `read`, `write` and `edit` confined to the workspace, a plan list, `recall` (a fast keyword search over the project and earlier sessions, with no embeddings and no model involved), `outline` for source files, and web fetch and search. Each web request runs in its own throwaway cell that can only reach the one public address it resolved.

It can also start helper cells: a pool of copy-on-write slots of your workspace where it can try changes in parallel, diff them and merge the good one back, and sub-agents for side tasks.

How much it may do without asking is up to you: approvals are set per class (`run`, `write`, `network`, `spawn`). `auto` lets fixed rules approve safe actions, such as a read-only command or a `go test`, without ever asking a model. There's a step limit per turn and an optional token budget per session. The defaults are conservative, and `docs/config.md` explains each knob.

## Using junocode from Claude Code or opencode

The idea: your main assistant (Claude Code or opencode) stays the one you talk to, and hands self-contained coding jobs to junocode agents. They run in juno cells, on whatever model you configured (often a cheaper one), and your assistant watches them, answers their approvals and checks the result. Several runs can go at once, each in its own *instance*: a state directory with its own config, data and daemon, under `$JUNOCODE_RUNS/NAME` (default `$XDG_DATA_HOME/junocode-runs/NAME`, else `~/.local/share/junocode-runs/NAME`). Keep that root short: the daemon socket path inside it may be at most 107 bytes. An instance's config is written once, at its first spawn; cell keys such as `cell-image`, `cell-mem`, `cell-disk-max` and `cell-pids` go into `STATE_ROOT/config/junocode/config` by hand.

### Set it up

1. Build junocode and give it a working model in `~/.config/junocode/config` (see above). Every instance inherits that provider.
2. Build the MCP servers: `make build plugin`.
3. Connect your assistant:
   - **Claude Code** (2.1.281 or newer): `claude --plugin-dir /path/to/junocode/plugin --plugin-dir /path/to/junocode/plugin-juno`. `plugin/` brings the junocode tools and the `/junocode:run` skill; `plugin-juno/` gives Claude Code juno cells of its own (run, exec, logs, list, stop) for running untrusted code directly. The plugins run from this checkout, so keep it where it is.
   - **opencode**: `junocode integrate opencode` for your user config, or `--project DIR` for one project. It adds the junocode MCP server (and the juno one when `juno-mcp` is built next to it), seven `/junocode-*` commands and a guidance file. It never reads opencode's auth or account files, and a `.jsonc` config is never edited: its entries are printed for you to add by hand. `--remove` takes it out again. `integrations/opencode/README.md` shows the manual way.

### A run, step by step

1. **Write a plan file inside the workspace.** One small job: the files to start from, the exact test commands to run, and what not to touch. `junocode_spawn` refuses to start without one, and a run without a plan spends most of its time designing. The plan must live inside the workspace, because the agent's cell can't see anything else.
2. **Spawn it.** Ask your assistant to start a junocode run, or call `junocode_spawn` with an instance name, the workspace and the plan file. The prompt is a sentence pointing at the plan. You can set approval defaults per run (for example `run` and `write` to `auto`) and pick a model.
3. **Wait without polling.** `junocode wait --root STATE_ROOT --timeout 4h SESSION` (`STATE_ROOT` is the instance's root, above) blocks until the turn ends (exit 0) or an approval is waiting (exit 2). Run it as a background job so your assistant is woken when there's something to do.
4. **Answer approvals.** By default a driven run is free inside its cell: commands and workspace writes don't ask, and only network access and new sub-agents do (`approvals=strict` asks for more, `approvals=local` uses the instance's own settings). `junocode_status` shows a pending approval's class and summary; `junocode_approve` must repeat both with the decision (`yes`, `no` or `always`), so your assistant's own permission rules see the real action. In a driven run `always` covers only that exact action.
5. **Read the result.** `junocode_tail` gives the last transcript entries and `junocode_output` the full output of one tool call. Then check the work yourself, run the tests, review the diff, before you trust it.
6. **Steer or stop.** `junocode_send` adds a message (a correction, or "continue" after an error), `junocode_cancel` ends the current turn, and `junocode_stop` shuts the instance down. If a run went wrong, cancel it and spawn again with a tighter plan; `continue_from` seeds a new session from an old instance.

In Claude Code, `/junocode:run` walks through all of this. In opencode, the same steps are the `/junocode-spawn`, `/junocode-status`, `/junocode-approve`, `/junocode-tail`, `/junocode-send`, `/junocode-list` and `/junocode-stop` commands.

### The tools

| Tool | What it does |
|---|---|
| `junocode_spawn` | create or reuse an instance, start its daemon, open a session and send the prompt (the only tool that starts a daemon) |
| `junocode_list` | instances and their sessions |
| `junocode_status` | one run's state, turn-end reason, steps, tokens and pending approval |
| `junocode_send` | send text to a running agent |
| `junocode_approve` | answer a pending approval |
| `junocode_tail` | the last N transcript entries, optionally filtered by kind |
| `junocode_output` | the full output of one tool call |
| `junocode_cancel` | cancel the running turn |
| `junocode_stop` | shut the instance's daemon down |

Claude Code shows them with a prefix (`mcp__plugin_junocode_junocode__junocode_spawn`), opencode as `junocode_junocode_spawn` and so on. `junocode-mcp` is plain MCP over stdio, so any other MCP client can use it the same way.

## Building and testing

```
make build      # bin/junocode, bin/junocoded, the MCP servers and the bin/juno-shell symlink
make juno       # a bin/juno and bin/juno-init with a freshly shuffled code layout (needs ../junovm and ../xdlinker)
make plugin     # the MCP servers, linked into plugin/ and plugin-juno/
make vet        # go vet ./...
make test       # unit tests, no juno needed (go test ./...)
make test-it    # integration tests with real cells (needs juno and juno-init)
make fuzz       # protocol and stream fuzzers
make check-plugin  # every plugin and integration JSON file parses
```

`make test-it` uses `JUNO_BIN` and `JUNO_INIT`, by default `.testbin/juno` and `.testbin/juno-init` (copy them there from a juno build). Every test runs with private `XDG_*`, `JUNO_RUNTIME_DIR`, `JUNO_DATA_DIR` and `TMPDIR`, so it never touches your own sessions.

## Good to know

- On a host without a delegated cgroup, set `mem-fallback = rlimit` in the config, or cells fail to start with ENOTSUP. The memory limit is then per process rather than for the whole cell.
- The client starts `junocoded` on its own when it's not running, and a daemon started that way exits after 10 minutes with nothing to do. `JUNOCODE_NO_AUTOSTART=1` turns autostart off, and `JUNOCODE_BIN` names a daemon binary.

## Documentation

- `docs/config.md`: every config key, the providers and profiles, the tools in detail, approvals and web access
- `docs/protocol.md`: the daemon's socket protocol

## Related projects

- [juno](https://github.com/JunoVM/JunoVM): the sandbox engine every junocode cell runs on.
- [junoworks](https://github.com/JunoVM/junoworks): a local web app that runs workflows mixing juno cells and junocode agents, with approvals in the browser. It can itself run in a delegated juno cell (`junoworks cell`), so every agent and step cell is charged to one quota.
- [chnonroot](https://github.com/JunoVM/chnonroot): a rootless, hardened `chroot`.
- [xdlinker](https://github.com/JunoVM/xdlinker): build-time code-layout shuffling; `make juno` uses it.

## Licence

LGPL-2.1-or-later. See `LICENSE`.
