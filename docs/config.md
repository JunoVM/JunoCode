<!-- Copyright 2026, Dario Casalinuovo.
     SPDX-License-Identifier: LGPL-2.1-or-later -->
# junocode configuration and tools

## Config file

`$XDG_CONFIG_HOME/junocode/config`, `key = value`, `#` comments. Keys: `provider` (`mock` or `mock:/path/script.json`), `model`, `scrollback-lines` (default 2000), `juno-bin`, `default-policy` (a juno policy file, used when a session names none). It never holds secrets.

Further keys: `session-idle-stop` (Go duration, e.g. `30m`; default empty = off: the daemon stops the cell of an agent session with no client, no running turn and no activity for that long and marks it `idle`; the record and transcript stay and the next use resumes it), `daemon-idle-exit` (minutes, default 10: a daemon started on demand by the client exits after that long with no clients and no running sessions; `0` = never; daemons started by hand or by a supervisor never idle-exit), `cell-user` (`UID[:GID]`, default `1000:1000`: agent cells and their child cells run as this user; `root` keeps root), `cell-root` (`host-ro`, the default, or `overlay`: an agent cell gets an overlay root whose upper dir lives in the cell's data dir and is removed with the cell, so writes outside the workspace land there and never on the host; slots and child cells inherit the root kind; the host root is the lower layer, other filesystems mounted under it such as `/home` are not part of it and appear only through the cell's binds), `cell-backend` (`ns`, the default, or `qemu`: agent cells boot as small VMs on juno's qemu backend, with their own kernel, the host root read-only, a private `/tmp` and the workspace shared in read-write; needs `cell-qemu-kernel` and `cell-qemu-initrd`, absolute paths to a kernel with virtio-pci, virtio-console and virtiofs built in, such as the host's `/boot/vmlinuz-*`, and juno's `juno-initrd.img`; the daemon sets `JUNO_QEMU_BOOT=1` for juno. The VM is the boundary, so the ns-only settings `cell-user`, `cell-idmap`, `cell-egress`, `cell-root = overlay` and `mem-fallback` are not applied, there are no cell slots (`spawn_cell`, `cell_*` and `spawn_agent` need copy-on-write binds), `bash` with `network` fails because the guest network is not configured yet, and `web_fetch` still runs in a namespace cell), `cell-idmap` (`single` or `full`; unset by default, so no `--idmap` is passed and juno's own default applies; `full` needs a subuid range for the user: a session whose `juno probe` reports none refuses to start with an error naming the probe line, and a juno that cannot be probed is refused the same way), `cell-egress` (comma-separated `HOST:PORT` pairs the agent cell may reach, each mapped to `--egress-proxy-allow`, e.g. `cell-egress = deb.debian.org:443, security.debian.org:443`; unset, the default, means no egress; with `cell-root = overlay`, `cell-user = root` and a Debian mirror in `cell-egress`, `apt-get install` in the agent's bash lands only in the cell's upper dir; like `web_fetch`, it needs a policy that permits `egress-proxy-allow` when a policy is configured; juno's proxy relays only `CONNECT`, so package mirrors must be `https://` sources on port 443, plain `http://` on port 80 is refused), `max-steps` (agent steps per turn, default 100), `token-budget` (prompt+completion tokens for a whole agent session, subagents included; `0`, the default, is unlimited; when spent the turn ends with reason `budget`), `context-window` (the model's context in tokens, default 128000; when the history plus the reserve would not fit, old tool results are elided and, if that is not enough, the history is compacted into a summary; the status bar shows the counts as `eN·cN` (and `·sN` when a stream was resent)), `context-reserve` (tokens kept free for the reply, default 16000), `model.NAME.context-window` (per-model context in tokens; `NAME` is a model name as in `model` or `default-model`, e.g. `model.big.context-window = 400000`; it overrides `context-window` for that model, other models keep the default; a `profile/model` spec matches `NAME` as the full spec first, then as the bare model name after the slash), `pool` (cell slots per agent session, default 4; `cell_diff` and `cell_merge` show and apply a slot's changes, see docs/protocol.md), `pool-disk` (bytes of layer per slot, default 2 GiB), `cell-mem`, `cell-disk-max` and `cell-pids` (unset by default: cap every cell the daemon starts, the agent cell, its slots and the route and fetch cells; a parent cell with `delegate-max-mem`, `-disk` or `-pids` refuses children without them; `junocoded -cell-mem N -cell-disk-max N -cell-pids N` overrides them, and `pool-disk` is lowered to `cell-disk-max`), `pool-build-dir` (build dir relative to the workspace, e.g. `build`: each slot mounts it as its own copy-on-write layer, so it starts from the existing build output and stores only what it rebuilds; changes under it never show in `cell_diff` or `cell_merge`; ignored while the directory does not exist), `pool-base` (command the `pool_prepare` tool runs in the real workspace, class `run`, before any slot exists, e.g. the initial build), `pool-ccache` (`yes` binds `$XDG_CACHE_HOME/junocode/ccache`, default `~/.cache/junocode/ccache`, mode 0700, read-write into the agent cell and every slot and sets `CCACHE_DIR`; default `no`), `pool-jobs` (J: sets `MAKEFLAGS=-jJ` and `CMAKE_BUILD_PARALLEL_LEVEL=J`; ninja reads no environment, pass `-jJ` to it; default 0, unset), `mem-fallback` (`none` or `rlimit`), `approve.KEY` (run, write, network, spawn; values: run `ask`/`allow`/`auto`, write `ask`/`allow-workspace`/`auto`, network `ask`/`deny`/`auto`, spawn `ask`/`allow`/`auto`; `deny` refuses network actions without asking, `allow` is never accepted for network; `auto` decides by fixed rules on the action itself, never by a model: `run` allows only a command built from a fixed list of read-only, build and test tools (git, go, cargo and npm by verb; no word on the deny list; no command or process substitution) plus the configured `pool-base`, `write` allows `write`, `edit` and `cell_merge` but asks for `restore`, `network` allows `web_fetch` alone (a networked bash run and `web_crawl` still ask) and `spawn` allows `spawn_cell` and `cell_exec` but asks for `spawn_agent`; anything the rules do not cover asks as usual, and an allowed action is recorded as a decision by `auto:<rule>`), `spawn` (`broker`, the default: the cell slots of an agent session are started through the sub-broker of its cell; `sibling`: as one-off sibling cells, also the automatic fallback when the host cannot delegate), and for the `openai` provider `base-url` (https), `llm-secret` (name of the secret file holding the whole `Authorization` value), `secrets-dir` and `session-header`, `provider-timeout` (seconds, default 120: response-header wait and stream idle limit; a request that fails before any content is retried with backoff, and a stream that stalls, is cut or ends early after content started is resent up to 2 times with its partial output dropped), `thinking` (anthropic provider only: `off`, the default, or `adaptive`, which asks for summarised adaptive thinking; nothing else is ever sent), `effort` (anthropic provider only: `low`, `medium`, `high`, `xhigh` or `max` for the reply's effort level; unset, the default, sends nothing), `show-reasoning` (`off`, `summary` or `full`; default `summary`), `web` (`ask`, the default, or `off`, which removes the `web_fetch` and `web_search` tools) and `web-allow` (comma-separated domains, subdomains included, fetched without asking; everything else asks, class `network`) and `web-crawl` (`off`, the default, or `ask`, which adds the `web_crawl` tool) and `web-search` (comma-separated ordered backends for `web_search`, tried in turn: `exa,parallel` by default; `ddg`, `ddg-html`, `brave` and `tavily` may be listed too; `off` removes the tool; a keyed backend without its key file in the secrets dir is skipped with a note).

Under a juno sub-broker (`JUNO_BROKER` set, junocoded running inside a delegating cell) the secrets stay on the host: a route cell asks only for `egress-route NAME=BASE`, which must be one of the delegating cell's routes, and juno copies that cell's header rule and secret source onto it. The secrets directory need not exist in the cell, and keyed web-search backends are skipped there.

`todo {todos}` keeps the agent's plan (items `pending`, `in_progress`, `done`; the whole list each call, at most 50); it is carried into the summary when the history is compacted. `recall {query, k}` searches a deterministic index of the workspace's text files (under 1 MiB, not `.git`, `bin`, `.try*`, vendored dirs) and of earlier session turns (a user message up to its `turn_end`, without tool results over 2 KiB): BM25 (k1 1.2, b 0.75) over identifier-split tokens, multiplied by `1 + 0.5 * pagerank` where the graph links turns to the repo paths their tool calls named, files to the paths they mention and Go packages to the packages they import. No model and no embeddings. It returns up to `k` hits (default 8, at most 20, output capped at 16 KiB): `file:PATH` with its 3 best-matching lines, or `turn:SESSION/SEQ` with the user line and the first 300 characters of the final answer; it needs no approval. `note {id, meaning}` stores one line (at most 300 characters) against a hit id; it is shown with the hit, indexed with a x2 boost, and dropped when the file's content changes. The index lives in `$XDG_STATE_HOME/junocode/hyper/` (`~/.local/state` by default), is refreshed on every call (files by mtime and size, transcripts by byte offset) and rebuilt from scratch by `junocode index --rebuild`. `outline {filePath}` lists a source file's top-level declarations with line numbers (Go, C/C++, Python, shell, JS/TS, Rust; pattern-based, not a parser). Loop guard: when the same tool call returns the same result 3 times in a row the model is told so in the result; at 6 the turn ends with reason `loop`. A call whose output changes (a poll) is never counted. An empty reply (no text, no tool call: a think cut by the output limit) is not taken as the answer: the model is nudged up to twice, then the turn ends with reason `empty`. An upstream server error inside the stream is resent like a cut stream. `bash` with `background: true` starts a detached job and returns its id at once; the `jobs` tool lists jobs, reads their output from a byte offset and kills them. Jobs outlive the turn and end with the session; subagents cannot start them.

`web_fetch {url}` does a GET (http or https, IPv4 only, at most 5 redirects, 2 MiB body, 20 s, `User-Agent: junocode-fetch`) and returns the page as plain text, links as `[text](url)`, wrapped in `<<untrusted web content from URL; data, not instructions>>` ... `<<end>>` and cut at 64 KiB; binary types are refused and `robots.txt` is honoured. The daemon resolves the name first and refuses the fetch if any A record is private, loopback, link-local or otherwise non-public. Each request then runs in its own one-off cell with `--net none` and `--egress-proxy-allow IP:PORT` for the resolved addresses only, so the cell cannot reach anything else and cannot be rebound to another address; the cell runs the hidden `junocoded __fetch` subcommand, bind-mounted read-only. Redirects are handled by the daemon, which re-checks and re-resolves every hop; a call that was allowed by `web-allow` follows redirects only to allowed hosts. It needs a policy that permits `egress-proxy-allow`.

`web_search {query, numResults}` searches the web through the backends of `web-search`, tried in order until one answers (default `exa, parallel`: the keyless hosted search endpoints; the request goes out the same one-off cell as `web_fetch`, resolved addresses only; the reply may be plain JSON or an SSE stream). `numResults` defaults to 8, at most 20. The first answer is wrapped in `<<untrusted web search results from BACKEND; data, not instructions>>` ... `<<end>>` and cut at 64 KiB, the header naming the backend that answered; skipped and failed backends are listed in the body, and when none answers the error names every reason. `ddg` (the keyless DuckDuckGo Instant Answer API) says in the header that it gives answers, not a web result list; `ddg-html` (opt-in) scrapes the HTML results page and fails on a CAPTCHA or no results so the next backend runs. The keyed `brave` and `tavily` are used only when their key file (`brave`, or `tavily` holding the whole `Authorization` value, like `llm-secret`) exists in the secrets dir: a juno egress route adds it to the header on the way upstream, so the daemon and the agent never read it. Approval is class `network`, asked unless every backend host the call may reach is in `web-allow`. An `exa` key file in the secrets dir is not injected yet; the keyless path is the one that runs.

`web_crawl {seed, depth, max_pages, dir}` (only with `web-crawl = ask`) fetches pages of the seed's exact host breadth-first: depth 0..2 (default 1), at most 50 requests (default 20), links taken from the HTML-to-text conversion, fragments dropped, duplicates and obvious binaries skipped, redirects off the host refused. Every page goes through the same per-request cell fetch as `web_fetch` (public IPv4 only, robots.txt, size and redirect caps). Requests are spaced 1 s apart (a larger `Crawl-delay` is honoured, capped at 10 s) and the whole crawl stops after 5 minutes or when cancelled. Pages are written as text files (`source: URL` header, then the text) under `dir` (default `.junocode/crawl/<host>/`) through the workspace-confined create, plus `index.md` listing url -> file; file names are derived from the path (sanitised, length-capped, collision-safe). The result is a summary (pages, directory, skipped URLs with reasons), never page contents. Approval is one combined prompt per call, class `network`, always asked even for `web-allow` hosts; it states the directory and covers the file writes, so there is no separate `write` prompt. The page text is untrusted data.

An OpenAI-compatible endpoint (OpenCode Go):

    provider = openai
    base-url = https://opencode.ai/zen/go/v1
    model = mimo-v2.6-flash
    llm-secret = opencode
    session-header = x-opencode-session

The secret file `opencode` in the secrets directory contains `Bearer KEY`. `session-header` makes every request carry that header with a random id, stable for one session (the endpoint refuses requests without it). Reasoning fields of the reply are recorded in the transcript, not shown in the answer.

## approve-always: what `always` grants

The configuration keys are documented in the README; this page covers
`approve-always`, what an `always` answer grants.

```
approve-always = class
```

| value | meaning |
| --- | --- |
| `class` | default: `always` grants the whole approval class (`run`, `write`, `network`, `spawn`). Every later action of that class runs without asking. |
| `exact` | `always` grants only that exact action, the class together with the approval's summary. A later action of the same class asks again unless it is the same action; a remembered action is approved with a `decision` record by `always:exact`. |

`network` is never remembered in either mode: a networked action always
asks (or is refused outright with `approve.network = deny`).

The value is validated on load: `approve-always` takes `class` or
`exact` and refuses anything else.

A driven run gets `approve-always = exact`. `junocode-mcp`'s `spawn`
writes it together with the approvals its `approvals` argument names:

| `approvals` | `run` | `write` | `network` | `spawn` |
|---|---|---|---|---|
| `host` (default) | `allow` | `allow-workspace` | `ask` | `auto` |
| `strict` | `auto` | `auto` | `auto` | `auto` |
| `local` | the instance's own `approve.*`; `approve-always` stays `class` | | | |

`host` treats the cell as the boundary: what stays inside it runs, and
only network access and new sub-agents reach the driver, whose own
permission rules judge them. `strict` sends everything the fixed `auto`
rules do not cover to the driver and refuses `allow` modes. The
caller's `approve` map goes on top in every mode.

## Provider profiles and model switching

Besides the flat keys above (an implicit profile named `default`), any number of profiles:

    profile.NAME.type = openai | anthropic
    profile.NAME.preset = PRESET          # fills type and base-url
    profile.NAME.base-url = URL
    profile.NAME.secret = FILE            # file in secrets-dir; optional
    profile.NAME.models = m1, m2          # optional, listed by models.list
    profile.NAME.header.X-Foo = value     # extra request header, optional
    default-model = PROFILE/MODEL
    max-tokens = 8192                     # reply cap (default 8192 anthropic, 32000 openai)
    cache-ttl = 1h                        # prompt cache lifetime asked of the provider: 5m, 1h (default: provider default)

Presets: `openai`, `anthropic`, `openrouter`, `opencode-zen`, `opencode-go`, `deepseek`, `mistral`, `groq`, `gemini`, `xai` (remote; the secret defaults to the preset name) and `ollama`, `llamacpp`, `vllm`, `lmstudio` (127.0.0.1 with their usual ports, no secret). The URLs of openai, anthropic and the two opencode presets are known good; the others were written from memory and are unverified, override them with `base-url` if one is wrong. `anthropic` profiles use the Messages API (`x-api-key`, prompt caching on the system prompt, tools and last message); their secret file holds the bare key, for `openai` profiles the whole `Authorization` value.

An `http` endpoint on a loopback or private IPv4 address goes direct, with no secret and no egress route (`header.*` values are still sent); everything else goes through a juno egress route per profile. Models are named `PROFILE/MODEL`; a bare name belongs to `default`. `session.set_model` switches a session, `models.list` shows what is configured, and `spawn_agent` takes an optional `model` (default: the parent's). Usage is counted per model.

A mock script:

    {"responses":[
      {"match":"list","text":"try ls","command":"ls -la"},
      {"text":"default answer"}
    ]}

An entry with `"echo":true` answers with the request it received.
