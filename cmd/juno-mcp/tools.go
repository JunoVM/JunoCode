// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// The MCP tools: one per juno subcommand. Every argument reaches the CLI as
// an argv word (exec.CommandContext, never a shell), after the cell name has
// been checked against juno's own rule.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	descRun = `run a command in a cell: juno starts cell NAME and runs the command in it, returning juno's JSON. preset is agent (the default), service or none; backend is ns (the default) or qemu; workspace mounts one directory; options are extra "juno run" options. qemu without boot is a dry run: nothing starts, juno only prints what it would do, and the answer is {"dry_run": true, "output": ...}.`

	descExec = `run a command in a running cell: its exit status, stdout and stderr, each stream capped at 65536 bytes (truncated says when one was cut). A non-zero exit is reported here, never an error. timeout_s defaults to 120, at most 1800.`

	descList = `the cells juno knows about: "juno ps --json", parsed.`

	descStatus = `one cell's state, as juno reports it.`

	descLogs = `a cell's log, the last lines (default 200).`

	descStop = `stop a cell; time_s passes a grace period to "juno stop --time".`

	descRm = `remove a cell; force removes one that still runs.`

	descSnapshot = `snapshot a cell under a tag: "juno snapshot NAME TAG --json", parsed.`
)

// Caps on what a tool hands back.
const (
	maxExecOut = 65536 // each of stdout and stderr of juno_exec
)

var (
	schemaEmpty = map[string]any{"type": "object", "properties": map[string]any{}}

	schemaName = map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name": jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
		},
	}
	schemaRun = map[string]any{
		"type":     "object",
		"required": []string{"name", "command"},
		"properties": map[string]any{
			"name":      jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
			"command":   jarr("the command to run, as separate words"),
			"preset":    jstr("agent (default), service or none"),
			"backend":   jstr("ns (default) or qemu"),
			"workspace": jstr("absolute directory to mount into the cell, optional"),
			"options":   jarr("extra options passed to juno run, before --json"),
			"boot":      map[string]any{"type": "boolean", "description": "boot the qemu backend; without it a qemu run is a dry run"},
		},
	}
	schemaExec = map[string]any{
		"type":     "object",
		"required": []string{"name", "command"},
		"properties": map[string]any{
			"name":      jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
			"command":   jarr("the command to run, as separate words"),
			"timeout_s": jnum("seconds to wait, default 120, at most 1800"),
		},
	}
	schemaLogs = map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name":  jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
			"lines": jnum("how many trailing lines, default 200"),
		},
	}
	schemaStop = map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name":   jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
			"time_s": jnum("grace period in seconds before the cell is killed, optional"),
		},
	}
	schemaRm = map[string]any{
		"type":     "object",
		"required": []string{"name"},
		"properties": map[string]any{
			"name":  jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
			"force": map[string]any{"type": "boolean", "description": "remove a cell that still runs"},
		},
	}
	schemaSnapshot = map[string]any{
		"type":     "object",
		"required": []string{"name", "tag"},
		"properties": map[string]any{
			"name": jstr("cell name: 1 to 64 of letters, digits, '.', '_' and '-'"),
			"tag":  jstr("snapshot tag: 1 to 64 of letters, digits, '.', '_' and '-'"),
		},
	}
)

func jstr(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
func jnum(d string) map[string]any { return map[string]any{"type": "integer", "description": d} }
func jarr(d string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": d}
}

// toolArgs decodes a call's arguments.
func toolArgs(args json.RawMessage, v any) error {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("bad arguments: %v", err)
	}
	return nil
}

// toolRun runs a command in a cell.
func toolRun(args json.RawMessage) (any, error) {
	var p struct {
		Name      string   `json:"name"`
		Command   []string `json:"command"`
		Preset    string   `json:"preset"`
		Backend   string   `json:"backend"`
		Workspace string   `json:"workspace"`
		Options   []string `json:"options"`
		Boot      bool     `json:"boot"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	if len(p.Command) == 0 {
		return nil, fmt.Errorf("command is required")
	}
	preset := p.Preset
	if preset == "" {
		preset = "agent"
	}
	switch preset {
	case "agent", "service", "none":
	default:
		return nil, fmt.Errorf("bad preset %q: want agent, service or none", preset)
	}
	backend := p.Backend
	if backend == "" {
		backend = "ns"
	}
	switch backend {
	case "ns", "qemu":
	default:
		return nil, fmt.Errorf("bad backend %q: want ns or qemu", backend)
	}
	if p.Workspace != "" && !filepath.IsAbs(p.Workspace) {
		return nil, fmt.Errorf("workspace must be an absolute directory: %q", p.Workspace)
	}
	ctx := context.Background()

	// qemu without boot only generates what it would start: no detach, no
	// cell, nothing to wait for.
	if backend == "qemu" && !p.Boot {
		argv := []string{"run", "--backend", "qemu"}
		if preset != "none" {
			argv = append(argv, "--preset", preset)
		}
		if p.Workspace != "" {
			argv = append(argv, "--workspace", p.Workspace)
		}
		argv = append(argv, p.Options...)
		argv = append(argv, "--dry-run", "--")
		argv = append(argv, p.Command...)
		out, err := juno(ctx, argv...)
		if err != nil {
			return nil, err
		}
		return map[string]any{"dry_run": true, "output": string(out)}, nil
	}

	argv := []string{"run", "-d", "--name", p.Name}
	if preset != "none" {
		argv = append(argv, "--preset", preset)
	}
	if backend != "ns" { // ns is juno's own default
		argv = append(argv, "--backend", backend)
	}
	if p.Workspace != "" {
		argv = append(argv, "--workspace", p.Workspace)
	}
	// a memory cap needs a delegated cgroup; without one, fall back to a
	// per-process limit instead of refusing to start
	argv = append(argv, "--mem-fallback", "rlimit")
	argv = append(argv, p.Options...)
	argv = append(argv, "--json", "--")
	argv = append(argv, p.Command...)
	return junoJSON(ctx, argv...)
}

// toolExec runs a command in a running cell and reports how it went: a
// non-zero exit is a result here, not an error.
func toolExec(args json.RawMessage) (any, error) {
	var p struct {
		Name     string   `json:"name"`
		Command  []string `json:"command"`
		TimeoutS int      `json:"timeout_s"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	if len(p.Command) == 0 {
		return nil, fmt.Errorf("command is required")
	}
	to := p.TimeoutS
	if to == 0 {
		to = 120
	}
	if to < 1 || to > 1800 {
		return nil, fmt.Errorf("timeout_s must be 1 to 1800, got %d", to)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(to)*time.Second)
	defer cancel()

	argv := append([]string{"exec", p.Name, "--"}, p.Command...)
	cmd := exec.CommandContext(ctx, junoBin(), argv...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	out, outCut := capOut(stdout.String())
	errText, errCut := capOut(stderr.String())
	exit := 0
	var ee *exec.ExitError
	switch {
	case runErr == nil:
		// the command's own status, nothing to report
	case errors.As(runErr, &ee):
		exit = ee.ExitCode() // a non-zero exit is a result here, not an error
	default:
		// juno itself never ran (no such cell, no such binary)
		exit = -1
		errText = joinErr(errText, runErr.Error())
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		exit = -1
		errText = joinErr(errText, fmt.Sprintf("timed out after %ds", to))
	}
	return map[string]any{
		"exit":      exit,
		"stdout":    out,
		"stderr":    errText,
		"truncated": outCut || errCut,
	}, nil
}

// toolList lists the cells.
func toolList(args json.RawMessage) (any, error) {
	if err := toolArgs(args, &struct{}{}); err != nil {
		return nil, err
	}
	return junoJSON(context.Background(), "ps", "--json")
}

// toolStatus is one cell's state.
func toolStatus(args json.RawMessage) (any, error) {
	var p struct {
		Name string `json:"name"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	out, err := juno(context.Background(), "status", p.Name)
	if err != nil {
		return nil, err
	}
	return asText(string(out)), nil
}

// toolLogs is the tail of a cell's log.
func toolLogs(args json.RawMessage) (any, error) {
	var p struct {
		Name  string `json:"name"`
		Lines int    `json:"lines"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	n := p.Lines
	if n <= 0 {
		n = 200
	}
	out, err := juno(context.Background(), "logs", p.Name)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return asText(strings.Join(lines, "\n")), nil
}

// toolStop stops a cell, with a grace period when time_s is given.
func toolStop(args json.RawMessage) (any, error) {
	var p struct {
		Name  string `json:"name"`
		TimeS *int   `json:"time_s"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	argv := []string{"stop", p.Name}
	if p.TimeS != nil {
		argv = append(argv, "--time", fmt.Sprintf("%d", *p.TimeS))
	}
	out, err := juno(context.Background(), argv...)
	if err != nil {
		return nil, err
	}
	return asText(string(out)), nil
}

// toolRm removes a cell.
func toolRm(args json.RawMessage) (any, error) {
	var p struct {
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	argv := []string{"rm"}
	if p.Force {
		argv = append(argv, "-f")
	}
	argv = append(argv, p.Name)
	out, err := juno(context.Background(), argv...)
	if err != nil {
		return nil, err
	}
	return asText(string(out)), nil
}

// toolSnapshot snapshots a cell under a tag.
func toolSnapshot(args json.RawMessage) (any, error) {
	var p struct {
		Name string `json:"name"`
		Tag  string `json:"tag"`
	}
	if err := toolArgs(args, &p); err != nil {
		return nil, err
	}
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	if err := checkName(p.Tag); err != nil {
		return nil, fmt.Errorf("bad snapshot tag: %v", err)
	}
	return junoJSON(context.Background(), "snapshot", p.Name, p.Tag, "--json")
}

// capOut cuts one stream to maxExecOut bytes and says whether it had to.
func capOut(s string) (string, bool) {
	if len(s) <= maxExecOut {
		return s, false
	}
	return s[:maxExecOut], true
}

// asText is a CLI's stdout as a result: the trimmed text, or nothing at all
// when the command said nothing (the server then answers "ok").
func asText(s string) any {
	s = strings.TrimRight(s, "\n")
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// joinErr keeps an earlier line and adds one to it.
func joinErr(have, add string) string {
	if have == "" {
		return add
	}
	return have + "\n" + add
}
