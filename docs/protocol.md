<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->
# Daemon protocol v1

The junocode daemon serves one unix socket per user, `$XDG_RUNTIME_DIR/junocode/sock` (without `XDG_RUNTIME_DIR`: `/tmp/junocode-UID/sock`). The directory is mode 0700 and the socket 0600.

## Access

The daemon reads `SO_PEERCRED` on accept and drops a peer whose uid is not its own, before any frame is read or answered.

## Framing

A frame is a `u32` length (host byte order, body only) followed by a JSON object in UTF-8. Largest request body: 64 KiB; largest reply the client reads: 1 MiB. A length below 2 or above the limit is answered `TOO_BIG` and the connection is closed. A peer that sends no hello within 10 seconds is dropped.

## Hello

The first frame has no `op`:

    -> {"v":1,"caps":["fd_passing"]}
    <- {"ok":true,"v":1,"caps":["fd_passing","session","ask","events"],"build":"3f9a1c7e2b64d081"}

`build` identifies the daemon binary (hash of its contents); a client that launches `junocoded` compares it with the binary it would start. One daemon runs per runtime directory: it holds an exclusive `flock` on `junocode.lock` next to the socket, and a second one exits with an error. A client that finds the socket file but no listener removes it and starts a daemon.

A different `v` gets `BAD_VERSION`, a request before the hello `NO_HELLO`, a non-object `BAD_FRAME`; each closes the connection.

## Requests

Every request has an integer `id` (> 0) and an `op`; replies echo the `id`. Missing id or op is `BAD_FRAME` and closes the connection. Errors are `{"id":N,"err":{"code":"...","msg":"..."}}`, success has `"ok":true`.

A connection carries any number of ordinary requests, one after the other. The streaming ops (`ask`, `events`) end their connection: the client closes it to cancel them.

| op | request members | ok reply members |
|----|-----------------|------------------|
| `daemon.shutdown` | | (none; the daemon then exits) `EBUSY` while any session is running |
| `session.create` | `kind` (`"shell"` or `"agent"`), `cwd` (absolute directory, no `:` or `,`), `policy` (absolute path of a juno policy file, optional; default from the config), `env` (`TERM`, `COLORTERM`, `LANG` are passed on, others ignored), `rows`, `cols`, `approve` (agent only: map of approval defaults for `run`, `write`, `network`, `spawn`; values as in the config, merged over it) | `session` (info) |
| `session.list` | | `sessions` (info array, oldest first) |
| `session.attach` | `session`, `rows`, `cols` | `session`, `fds:{"pty":0}`; the descriptor is passed with the frame |
| `session.detach` | `session` | |
| `session.resize` | `session`, `rows`, `cols` | |
| `session.chat` | `session`, `on` (bool; absent toggles) | `chat` |
| `session.scrollback` | `session`, `lines` (default 100) | `lines` (plain text captured outside full-screen mode) |
| `session.kill` | `session`, `purge` | `session`. A running session is ended (its record becomes `exited`). With `purge` a finished record and its transcript are deleted |
| `session.set_model` | `session`, `model` (`PROFILE/MODEL`, or a bare model of the default profile) | `session` (info). `EINVAL` when the profile does not exist. Applies to the next request of any session kind, an agent keeps its history; stored in the session record; event `session.model` (`model`) |
| `models.list` | | `models` (array of `name`, `type`, `local`, `models`: the configured profiles and models; an `openai`-type profile also lists what its `GET /models` returns, 3 s, failures keep the configured list), `default` (default model, may be empty) |
| `agent.send` | `session`, `text` (1..32768 bytes) | starts a turn; `EBUSY` while one runs |
| `agent.cancel` | `session` | stops the running turn |
| `agent.approve` | `session`, `approval` (id from `pending`), `decision` (`approve`, `deny` or `always`), optional `class` and `summary`: when given, the answer is refused unless they equal the pending action's | |
| `agent.transcript` | `session`, `since` (sequence number) | `records` (transcript lines with `seq` above `since`, at most the last 1000) |
| `agent.tool_output` | `session` | `data` (`id`, `name`, `out`: the full output of the last tool the model ran, at most 256 KiB; held in memory only) |
| `ask` | `session`, `text` | stream, see below |
| `events` | `session` (optional filter) | stream, see below |

Info: `id`, `kind`, `state` (`running`, `exited`), `cwd` (start directory), `dir` (current directory, from OSC 7), `prompt` (`none`, `prompt`, `input`, `running`), `exit` (status of the last command), `alt` (a full-screen program runs), `chat`, `attached`, `created`, `cell`, `cell_names` (only in `session.list`: the session's cells that exist now, its `jc-<id>` ones, from `juno ps`; left out when juno cannot be asked), `status` (wait status of the shell once finished), and for agents `busy` (a turn runs), `model` (current `PROFILE/MODEL`), `elides`, `compacts`, `stalls` (context events: old tool results elided, history compacted, streams resent after a stall; left out when 0), `usage` (tokens per model: `prompt`, `completion`, `cached`, `cache_creation`, `reasoning`; subagents included), `project` (instruction file loaded), `skills` (`name: description`) and `pending` (approvals waiting: `id`, `class`, `tool`, `summary`).

`exited` also marks a session whose daemon went away: its shell cannot survive that, so a record found `running` at startup is marked `exited` and its cell removed. Sessions otherwise survive any number of front-end disconnects.

## Agent sessions

An agent session (`kind` `"agent"`) runs a model loop instead of a shell. The agent's cell holds the workspace (`cwd`) read-write and has no network unless `cell-egress` lists `HOST:PORT` pairs for it, which it then reaches only through juno's egress proxy (one `--egress-proxy-allow` per pair); with `cell-root = overlay` its root is an overlay on the host root, so writes outside the workspace go to the cell's upper dir in the cell's data dir, removed with the cell, never to the host, and slots and child cells inherit the root kind (`cell-idmap` and `cell-egress` are the session cell's own; `cell-idmap = full` needs a subuid range, and a start whose `juno probe` reports none fails with `EINVAL` naming the probe line); agent ops on a shell session fail with `EINVAL`, on a finished one with `NOT_RUNNING`. The tools follow the common coding-agent set: `bash` (`command`, `timeout` in ms; optionally `network`, in a one-off cell with network, and `background`, which starts the command detached and returns a job id at once (same approval class, no timeout unless one is passed), followed up with `jobs`), `read` (`filePath`, `offset`, `limit`), `write` (`filePath`, `content`), `edit` (`filePath`, `oldString`, `newString`, `replaceAll`), `grep` (`pattern`, `path`, `include`), `glob` (`pattern`, `path`), `list` (`path`, `ignore`), `jobs` (background `bash` jobs: `action` `list` (default), `output` (`job`, `after`, the byte offset where the last read ended; the result ends with the total to pass as `after` next) or `kill` (`job`); no approval), `todo` (`todos`: `content`, `status`), `outline` (`filePath`), `recall` (`query`, `k` default 8 cap 20; ranked `file:PATH` and `turn:SESSION/SEQ` hits from the workspace and session-transcript index, output capped at 16 KiB; no approval), `note` (`id`, `meaning` of at most 300 characters, stored against a hit id; no approval), and as extras the cell slots `cell_exec` (`slot`, `command`/`argv`, `timeout` in seconds, `max_output`; class `spawn`), `cell_list`, `cell_stop` and `cell_reset` (no approval), `cell_diff` (`slot`; unified diff of the slot's changes against the workspace, capped at 256 KiB; no approval), `cell_merge` (`slot`, `paths`; class `write`; applies the slot's changes to the workspace; a file whose workspace copy was modified after the slot was created is reported as a conflict and skipped; a full merge with no conflict or skipped entry resets the slot; symlinks and special files are never merged), `pool_prepare` (class `run`; runs the `pool-base` command in the real workspace, refused while slots exist), `spawn_cell` (one-shot `cell_exec` on a fresh slot, reset afterwards), `spawn_agent` (`prompt`, `slot`, `max_steps` default 30 cap 100, `token_budget` default 200000 cap 1000000, `model` default: the parent's current model; class `spawn`; see below), `snapshot` and `restore`. A background `bash` job runs on the agent's own context: it survives the turn that started it, its output is capped like `max_output`, at most 10 jobs are kept (a finished one is dropped oldest first before a new start is refused while all 10 run), and the end of the session stops what still runs; jobs live in memory only, so a resumed session starts with none. A slot `s1`..`sN` (`pool`, default 4) is a long-lived child cell with a private copy-on-write view of the workspace (edits stay in the slot, the real workspace is unchanged), its own /tmp and no network; it is created on first use, `cell_reset` drops it and its changes, and the slots go with the session. Every `cell_*` result ends with `slots: U/N used`, and the session info `cells`/`max_cells` are the live slots and N.

Project instructions: the workspace root `JUNOCODE.md` (else `AGENTS.md`) is appended to the system prompt under "Project instructions" (capped at 32 KiB, noted when cut). Skills are `*.md` files in `WORKSPACE/.junocode/skills/` and `$XDG_CONFIG_HOME/junocode/skills/` (default `~/.config/junocode/skills/`); the workspace wins on a name clash. The name is the file base name and the description its first non-empty line; the prompt lists only these. The read-only `skill` tool (`name`, no approval) returns the file text (capped at 64 KiB); an unknown name fails and lists the available ones. `:help` in the shell shows both.

Every action is classed `run`, `write`, `network` or `spawn` and goes through the approval defaults. A held action appears in `pending` and as an `agent.approval` event until `agent.approve` answers it; `network` asks, or is refused outright with `approve.network = deny` (a `decision` record by `policy:deny`, no pending entry), and has no allow value: `web_fetch` for a host outside `web-allow` asks, `web_search` asks unless every backend host it may reach is in `web-allow`, `web_crawl` always asks, once per call, and that approval covers its file writes. A key set to `auto` (any of the four) is decided by fixed rules on the class, tool and summary, never by a model: a covered action gets a `decision` record by `auto:<rule>` and no pending entry, anything else asks as usual. `run` covers `pool_prepare` (its command is the config's, not the model's) and a `bash` command built only from the fixed lists, read-only, build and test commands, git/go/cargo/npm by verb, no denylisted word, no command or process substitution; `write` covers `write`, `edit` and `cell_merge` but not `restore`; `network` covers only `web_fetch` (not `web_search`), so with `approve.network = auto` a fetch outside `web-allow` runs unasked while a networked bash run and `web_crawl` still ask; `spawn` covers `spawn_cell` and `cell_exec` but not `spawn_agent`. A juno refusal (for example a network run under a policy without `allow-net`) comes back as a failed `tool_result` whose summary names `POLICY_DENIED`.

`web_search {query, numResults}` (absent when `web-search = off` or `web = off`) searches through the backends of `web-search` in order (default `exa, parallel`) and returns the first answer as untrusted text, cut at 64 KiB, with the backend that answered named in the wrapping header; `numResults` defaults to 8, at most 20. Skipped and failed backends are listed in the body; when none answers the `tool_result` fails and names every reason. Keyed backends (`brave`, `tavily`) run only with their key file in the secrets dir, which a juno egress route injects into the header; the daemon and the agent never read it. The approval is class `network`, held unless every backend host the call may reach is in `web-allow`.

Events (`agent.` prefix, fields as the transcript record plus `seq`): `agent.user`, `agent.delta` (`text`, streamed model text), `agent.restart` (`note`, `stalls`: the model stream stalled or was cut and the step is resent; text streamed so far is void), `agent.thinking` (the model started reasoning), `agent.reasoning` (`ms`, and `bytes` or, with `show-reasoning = full`, `text`; emitted once per model step before `agent.assistant`, never part of it, never sent back to the model), `agent.assistant` (`text`, `tools`), `agent.approval`, `agent.decision` (`decision`, `by`), `agent.tool_call` (`name`, `args`), `agent.tool_result` (`ok`, `summary`, `bytes`, `ms`, `head` (first 3 lines, 200 runes each), `lines`, and `diff` for a change preview); `agent.approval` also carries `diff` when the action changes a file, `agent.turn_end` (`reason`, `steps`, `text`), `agent.error`.

Reasoning (`reasoning` or `reasoning_content` of the provider reply) is always kept in full in the transcript as a `reasoning` record. The config key `show-reasoning` (`off`, `summary`, `full`; default `summary`) limits the events: `off` sends none, `summary` sends `thinking` and `reasoning` without text, `full` includes it. A front-end should show one dim status line while thinking, collapse it to "thought for Ns" afterwards and fetch the text through `agent.transcript` on request.

## Attach

The daemon owns the shell's pty for the whole life of the session and always reads it, so the scrollback and the prompt state stay current while nobody is attached. `session.attach` returns one end of a `socketpair(AF_UNIX, SOCK_STREAM)` as a passed descriptor: bytes written to it are the user's keystrokes, bytes read are the shell's output, both unchanged. (A relay over the connection would need framing and flow control for no gain; the descriptor is a plain stream.) The daemon sits in the middle because it must see the stream to follow OSC 133 marks and to take a `?` line before bash does.

- One attachment per session: a new attach closes the previous one (its stream reaches EOF).
- On attach the recent output (up to 8 KiB, raw) is replayed; if a full-screen program is running the daemon enters the alternate screen and nudges the window size so the program repaints.
- The attached connection stays open for control requests (`session.resize`, `session.chat`, `session.detach`). Closing the stream descriptor detaches too. A client that stops reading for 5 seconds is detached; the shell never waits on it.
- The stream also carries what the daemon writes for the user: the echo of a `?` line, replies (cyan), notices.

## Questions typed at the prompt

Input goes through unchanged except at a prompt that is empty: after OSC 133;B (input start) and before any byte was sent to bash since the previous command ended (type-ahead counts, so does anything typed and deleted). There, a first byte `?` (any first printable byte in chat mode) starts a question. The daemon echoes it itself, handles Backspace, Ctrl-U, Ctrl-C (abort) and Enter, and sends nothing of it to bash. Enter sends the question to the provider with the context (last 40 lines of scrollback, working directory, last exit code); the reply is streamed to the terminal. If the provider answers with a `propose_command` call, the daemon makes readline redraw the prompt (Ctrl-X Ctrl-J, bound by the injected rc file) and types the command without a newline: it is editable input and never runs by itself. Keystrokes while a reply is pending are dropped; Ctrl-C cancels it. Inside a full-screen program nothing is intercepted.

## ask

    -> {"id":3,"op":"ask","session":"1a2b3c4d","text":"how do I list files?"}
    <- {"id":3,"ok":true,"stream":"ask"}
    <- {"id":3,"event":"ask.delta","text":"use "}
    <- {"id":3,"event":"ask.done","text":"use ls","command":"ls -la"}

`ask.restart` (`text` = note) means the stream stalled or was cut and is resent: drop the `ask.delta` text received so far. `command` is the proposed command, if any; the daemon does not place it anywhere for this op. A provider failure ends the stream with an error frame (`PROVIDER`). The same context is used as for a question typed at the prompt; both are recorded in the transcript.

## events

    <- {"id":4,"ok":true,"stream":"events"}
    <- {"event":"prompt","sid":"1a2b3c4d","ts":1700000000123,"data":{"mark":"D","exit":0}}

Events: `session.created`, `session.exited` (`status`, `state`), `session.attached`, `session.detached`, `session.chat` (`on`), `prompt` (`mark` A, B, C or D; `exit` with D), `ask.done` (`text`, `command`, for questions typed at the prompt). Each subscriber has a queue of 64 events; when it is full events are dropped and the next delivered one carries `dropped`. At most 32 subscribers (`EBUSY`).

## Errors

`BAD_FRAME`, `BAD_VERSION`, `NO_HELLO`, `UNKNOWN_OP`, `TOO_BIG`, `EINVAL`, `EBUSY`, `EIO`, `NO_SESSION`, `NOT_RUNNING` (attach, resize or chat on a finished session), `PROVIDER`, `POLICY_DENIED` (juno refused the cell, the message names the policy key).

## Storage

`$XDG_DATA_HOME/junocode/sessions/ID/` (mode 0700): `meta.json` (the record), `bashrc` (the rc file mounted into the cell), `transcript.jsonl`, all 0600. Each transcript line is a JSON object with `ts` (ms) and `kind`: `created`, `attach`, `detach`, `command` (`exit`, `cwd`), `ask` (`text`, `cwd`, `exit`, `lines`), `reply` (`text`, `command`, `error`), `exit`, `dead`.

With `pool-build-dir` a slot has two copy-on-write mounts, the workspace and, nested at its build dir, a second one over the existing build output; the nested mount works because the workspace is mounted first. The build layer is separate from the workspace layer, so `cell_diff` and `cell_merge` (which read the workspace layer, and also skip the build path explicitly) never see build output. With `cell-root = overlay` the cell's root upper dir sits next to those layers in juno's data dir under the cell name and goes away with the cell; `cell_diff` and `cell_merge` read the workspace layer only, so root writes never show in them. `pool-ccache` needs the agent cell to bind the cache dir first, because a delegated child may only bind below its parent's binds.

`spawn_agent` runs a subagent: a child agent loop in the daemon (same provider and model) on one slot. Its `bash`, `grep`, `glob` and `list` run in the slot cell, and its `read`, `write` and `edit` are small commands (`cat`, `printf`) run in that cell too, never on the host workspace, so everything it does stays in the slot's copy-on-write layer; it has no `spawn_agent`, `cell_*`, web, network or background jobs. Its system prompt is the parent's plus a subagent paragraph and the `prompt`; project instructions and skills are the parent's. Its approval requests go through the parent's approval path (same classes and grants, summary prefixed `subagent sN: `). It stops when it answers, at `max_steps`, at `token_budget` or at the session `token-budget` (reason `budget`), or on cancel (cancelling the turn cancels it). The result gives the stop reason, steps and tokens, the slot, the number of files changed (use `cell_diff` and `cell_merge` on the slot) and its final answer (at most 16 KiB). Its transcript records and events join the parent's with a `sub` field (the slot name): `tool_call`, `tool_result`, `assistant`, `reasoning`, `usage`, `approval`, `decision`, plus `sub_start` and `sub_end` (`reason`, `steps`) in place of `user` and `turn_end`; its text deltas are not published. A `usage` record also carries `spent`, the session's prompt+completion tokens.
