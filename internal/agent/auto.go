// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"path"
	"strings"
)

// autoAllow decides an approval whose class is set to "auto": fixed rules on
// the action's class, tool and summary, never a model. ok is false when the
// rules do not cover the action and it must be asked for as usual; rule
// names the rule that allowed it and is recorded as the decision's by
// ("auto:"+rule). It never denies: outside the rules the user is asked.
func autoAllow(class, tool, summary string) (bool, string) {
	switch class {
	case "run":
		return autoRun(tool, summary)
	case "write":
		// the workspace edits themselves; a restore drops everything made
		// since a checkpoint, so it still asks
		switch tool {
		case "write", "edit", "cell_merge":
			return true, "workspace"
		}
	case "network":
		// one read-only GET (robots.txt honoured, private addresses
		// refused); a networked bash run and web_crawl still ask
		if tool == "web_fetch" {
			return true, "fetch"
		}
	case "spawn":
		// slot commands are confined: copy-on-write workspace, no network,
		// they cannot reach the real one; a whole subagent still asks
		switch tool {
		case "spawn_cell", "cell_exec":
			return true, "slot"
		}
	}
	return false, ""
}

// autoRun is the run class. pool_prepare runs the user's own pool-base
// command from the config, not the model's text; bash is allowed only when
// the command is built from the fixed lists below, word by word.
func autoRun(tool, summary string) (bool, string) {
	if tool == "pool_prepare" {
		return true, "pool-base"
	}
	if tool != "bash" || summary == "" {
		return false, ""
	}
	// command substitution and process substitution run commands the words
	// below cannot see
	if strings.Contains(summary, "$(") || strings.Contains(summary, "`") ||
		strings.Contains(summary, "<(") || strings.Contains(summary, ">(") {
		return false, ""
	}
	for _, seg := range autoSegments(summary) {
		ws := strings.Fields(seg)
		for len(ws) > 0 && autoAssign(ws[0]) {
			ws = ws[1:] // VAR=val prefixes
		}
		if len(ws) == 0 {
			continue
		}
		for _, w := range ws {
			if autoDeny[w] {
				return false, ""
			}
		}
		if !autoHead(ws) {
			return false, ""
		}
	}
	return true, "run"
}

// autoHead reports whether one segment (its variable prefixes already
// stripped) is a command the rules know.
func autoHead(ws []string) bool {
	head := path.Base(ws[0])
	args := ws[1:]
	switch {
	case autoRO[head]:
		// find writes or runs with -delete/-exec; sed -i rewrites in place
		if head == "find" && autoHasAny(args, findDanger) {
			return false
		}
		if head == "sed" && (autoHasPrefix(args, "-i") || autoHas(args, "--in-place")) {
			return false
		}
		return true
	case head == "git":
		sub, ok := autoSub(args, gitValueOpts)
		if !ok || !autoGit[sub] {
			return false
		}
		// branch -d/-D/-m deletes or renames a branch
		return sub != "branch" || !autoHasAny(args, branchDanger)
	case head == "go":
		sub, ok := autoSub(args, nil)
		if !ok || !autoGo[sub] {
			return false
		}
		// go env -w writes the go env file
		return sub != "env" || !autoHas(args, "-w")
	case autoNPM[head]:
		sub, ok := autoSub(args, nil)
		return ok && autoNPMScript[sub]
	case autoCargo[head]:
		sub, ok := autoSub(args, nil)
		return ok && autoCargoCmd[sub]
	case autoBuild[head]:
		return true
	}
	return false
}

// autoSegments splits a command on the shell separators ; | || && & and
// newline. An & that belongs to a redirection (>&, &> and friends) is not
// one: 2>&1 must stay inside its segment.
func autoSegments(cmd string) []string {
	r := []rune(cmd)
	var out []string
	start := 0
	for i := 0; i < len(r); i++ {
		switch r[i] {
		case ';', '\n':
			out = append(out, string(r[start:i]))
			start = i + 1
		case '|':
			if i+1 < len(r) && r[i+1] == '|' {
				i++
			}
			out = append(out, string(r[start:i+1]))
			start = i + 1
		case '&':
			// >& and &> are redirections, not separators: 2>&1 must stay
			// inside its segment
			if (i+1 < len(r) && r[i+1] == '>') || (i > 0 && r[i-1] == '>') {
				continue
			}
			if i+1 < len(r) && r[i+1] == '&' {
				out = append(out, string(r[start:i+1]))
				start, i = i+2, i+1
				continue
			}
			out = append(out, string(r[start:i]))
			start = i + 1
		}
	}
	return append(out, string(r[start:]))
}

// autoSub is the first non-option word of a command line, skipping the
// separate values of options that take one.
func autoSub(ws []string, valueOpts map[string]bool) (string, bool) {
	for i := 0; i < len(ws); i++ {
		if !strings.HasPrefix(ws[i], "-") {
			return ws[i], true
		}
		if valueOpts[ws[i]] && i+1 < len(ws) {
			i++
		}
	}
	return "", false
}

// autoAssign reports whether w is a VAR=val prefix, not a command word.
func autoAssign(w string) bool {
	i := strings.IndexByte(w, '=')
	if i <= 0 {
		return false
	}
	for j := 0; j < i; j++ {
		c := w[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && j > 0:
		default:
			return false
		}
	}
	return true
}

func autoHas(ws []string, w string) bool {
	return autoHasAny(ws, map[string]bool{w: true})
}

func autoHasAny(ws []string, set map[string]bool) bool {
	for _, w := range ws {
		if set[w] {
			return true
		}
	}
	return false
}

func autoHasPrefix(ws []string, p string) bool {
	for _, w := range ws {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

// The fixed lists. Anything not on them asks; a word on autoDeny asks even
// when the command around it is allowed.

// autoRO are read-only commands, allowed with any arguments.
var autoRO = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "find": true,
	"sort": true, "uniq": true, "diff": true, "cmp": true, "file": true,
	"stat": true, "pwd": true, "which": true, "readlink": true, "realpath": true,
	"dirname": true, "basename": true, "uname": true, "echo": true, "printf": true,
	"true": true, "false": true, "id": true, "whoami": true, "hostname": true,
	"tree": true, "cut": true, "tr": true, "du": true, "df": true, "nl": true,
	"rev": true, "paste": true, "column": true, "strings": true, "nm": true,
	"readelf": true, "objdump": true, "ldd": true, "ps": true, "free": true,
	"uptime": true, "printenv": true, "date": true, "md5sum": true,
	"sha1sum": true, "sha256sum": true, "jq": true, "awk": true, "sed": true,
	"test": true, "[": true, "cd": true,
}

// autoBuild are build and test drivers, allowed with any arguments: their
// whole point is to run the project's own build and tests.
var autoBuild = map[string]bool{
	"make": true, "gmake": true, "cmake": true, "ninja": true,
	"gcc": true, "g++": true, "cc": true, "c++": true, "clang": true,
	"clang++": true, "ld": true, "as": true, "ar": true, "ranlib": true,
	"pkg-config": true, "tsc": true, "pytest": true, "ruff": true, "mypy": true,
}

// autoNPM are the JS package runners; only their script verbs are allowed
// (install and friends need the network and ask anyway).
var autoNPM = map[string]bool{"npm": true, "pnpm": true, "yarn": true, "bun": true}

var autoNPMScript = map[string]bool{
	"test": true, "run": true, "build": true, "lint": true, "fmt": true,
	"check": true, "typecheck": true,
}

// autoCargo are the rust drivers and autoCargoCmd the cargo verbs that
// build, test or inspect.
var autoCargo = map[string]bool{"cargo": true}

var autoCargoCmd = map[string]bool{
	"build": true, "test": true, "bench": true, "check": true, "fmt": true,
	"clippy": true, "doc": true, "tree": true, "metadata": true, "version": true,
	"locate-project": true,
}

// autoGo are the go verbs that build, test or inspect; run and generate are
// deliberately absent (they execute arbitrary programs).
var autoGo = map[string]bool{
	"build": true, "test": true, "vet": true, "fmt": true, "list": true,
	"doc": true, "version": true, "mod": true, "env": true,
}

// autoGit are read-only git verbs. push, commit, reset, checkout, clean,
// rebase, merge, stash and the rest are not on it.
var autoGit = map[string]bool{
	"status": true, "diff": true, "diff-tree": true, "diff-index": true,
	"log": true, "show": true, "branch": true, "rev-parse": true, "rev-list": true,
	"describe": true, "blame": true, "ls-files": true, "ls-tree": true,
	"grep": true, "reflog": true, "shortlog": true, "cat-file": true,
	"version": true, "help": true, "show-ref": true, "name-rev": true,
	"check-ignore": true, "count-objects": true, "var": true, "whatchanged": true,
}

// gitValueOpts take a separate value: git -C DIR status is git status.
var gitValueOpts = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--config-env": true, "--exec-path": true,
}

// branchDanger are the git branch flags that delete or rename a branch.
var branchDanger = map[string]bool{
	"-d": true, "-D": true, "--delete": true, "-m": true, "-M": true, "--move": true,
}

// findDanger are the find actions that delete or run something.
var findDanger = map[string]bool{
	"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
}

// autoDeny are words that ask even inside an allowed command: they destroy,
// escape or reach the network. Matched whole, on any word of the command.
var autoDeny = map[string]bool{
	"rm": true, "rmdir": true, "unlink": true, "shred": true, "dd": true,
	"mkfs": true, "truncate": true, "mv": true, "ln": true, "chmod": true,
	"chown": true, "chgrp": true, "chattr": true, "kill": true, "pkill": true,
	"killall": true, "reboot": true, "shutdown": true, "halt": true,
	"poweroff": true, "sudo": true, "su": true, "doas": true,
	"curl": true, "wget": true, "nc": true, "netcat": true, "ncat": true,
	"telnet": true, "ssh": true, "scp": true, "sftp": true, "rsync": true,
	"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
	"--hard": true, "--force": true, "--delete": true,
}
