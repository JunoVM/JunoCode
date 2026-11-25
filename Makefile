# Copyright 2026, Dario Casalinuovo. All rights reserved.

GO ?= go
JUNO_BIN ?= $(CURDIR)/.testbin/juno
JUNO_INIT ?= $(CURDIR)/.testbin/juno-init

.PHONY: build test test-it eval fuzz vet clean plugin bin/junocode-mcp check-plugin

build:
	$(GO) build -o bin/ ./cmd/...
	# compat symlink for one release: juno-shell (no args) still opens the smart shell
	ln -sf junocode bin/juno-shell

# the MCP server, also built by `make build`; its own target for the plugin
bin/junocode-mcp:
	$(GO) build -o bin/junocode-mcp ./cmd/junocode-mcp

# the Claude Code plugin in plugin/: the MCP server is all it needs built;
# junocoded (which spawn starts) comes from `make build`, JUNOCODE_BIN or PATH
plugin: bin/junocode-mcp
	@echo "load: claude --plugin-dir $(CURDIR)/plugin"

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

# integration tests start real cells: they need juno (and juno-init) built
# elsewhere; copy them to .testbin/ or pass JUNO_BIN and JUNO_INIT
test-it:
	JUNOCODE_IT=1 JUNO_BIN=$(JUNO_BIN) JUNO_INIT=$(JUNO_INIT) $(GO) test -count=1 ./...

fuzz:
	$(GO) test ./internal/daemon -run '^$$' -fuzz FuzzProtocol -fuzztime 20s
	$(GO) test ./internal/shell -run '^$$' -fuzz FuzzFeed -fuzztime 10s

clean:
	$(GO) clean -testcache

# live tool-use eval against the real model; needs the opencode secret, juno
# and juno-init; costs tokens
eval:
	JUNOCODE_LIVE=1 JUNO_BIN=$(JUNO_BIN) JUNO_INIT=$(JUNO_INIT) $(GO) test -count=1 -v -run TestLive -timeout 40m ./eval/

# check-plugin: every JSON file in the plugin directory parses
check-plugin:
	@find plugin -name '*.json' -exec python3 -m json.tool {} /dev/null \; -print
