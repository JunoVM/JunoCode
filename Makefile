# Copyright 2026, Dario Casalinuovo.
# SPDX-License-Identifier: LGPL-2.1-or-later

GO ?= go
JUNO_BIN ?= $(CURDIR)/.testbin/juno
JUNO_INIT ?= $(CURDIR)/.testbin/juno-init
JUNOVM_DIR ?= $(CURDIR)/../junovm
XDLINKER_DIR ?= $(CURDIR)/../xdlinker

.PHONY: build test test-it eval fuzz vet clean plugin bin/junocode-mcp bin/juno-mcp check-plugin juno

build:
	$(GO) build -o bin/ ./cmd/...
	# compat symlink for one release: juno-shell (no args) still opens the smart shell
	ln -sf junocode bin/juno-shell

# the MCP server, also built by `make build`; its own target for the plugin
bin/junocode-mcp:
	$(GO) build -o bin/junocode-mcp ./cmd/junocode-mcp

# the Claude Code plugin in plugin/: the MCP server is all it needs built;
# junocoded (which spawn starts) comes from `make build`, JUNOCODE_BIN or PATH
# the juno plugin's MCP server, over the juno CLI
bin/juno-mcp:
	$(GO) build -o bin/juno-mcp ./cmd/juno-mcp

plugin: bin/junocode-mcp bin/juno-mcp
	ln -sfn ../bin plugin/bin
	ln -sfn ../bin plugin-juno/bin
	@echo "load: claude --plugin-dir $(CURDIR)/plugin --plugin-dir $(CURDIR)/plugin-juno"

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

# a diversified juno and juno-init in bin/, where the MCP server finds them
# (juno looks for juno-init in its own directory). Each `make juno` gives a
# layout unique to this build; the seed is never stored. junovm is cleaned
# first so no object of an earlier layout is reused.
juno:
	$(MAKE) -C $(XDLINKER_DIR)
	$(MAKE) -C $(JUNOVM_DIR) clean
	$(MAKE) -C $(JUNOVM_DIR) diverse XDLINKER_BIN=$(XDLINKER_DIR)/build
	mkdir -p bin
	cp $(JUNOVM_DIR)/build/juno $(JUNOVM_DIR)/build/juno-init bin/

clean:
	$(GO) clean -testcache

# live tool-use eval against the real model; needs the opencode secret, juno
# and juno-init; costs tokens
eval:
	JUNOCODE_LIVE=1 JUNO_BIN=$(JUNO_BIN) JUNO_INIT=$(JUNO_INIT) $(GO) test -count=1 -v -run TestLive -timeout 40m ./eval/

# check-plugin: every JSON file in the plugin and integrations directories parses
check-plugin:
	@find plugin plugin-juno integrations -name '*.json' -exec python3 -m json.tool {} /dev/null \; -print
