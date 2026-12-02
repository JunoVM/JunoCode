// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// integrate installs an integration into its host tool. For opencode it
// copies the embedded command files and guidance, then adds two config
// entries (the junocode MCP server and the instructions file). It reads
// only its own files: never opencode's auth or account files, and never
// a config that has comments (a .jsonc is printed, not edited).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	opencode "github.com/JunoVM/junocode/integrations/opencode"
)

const integrateUsage = `usage: junocode integrate opencode [--project DIR] [--bin DIR] [--remove] [--dry-run]
install the opencode integration: the seven command files, junocode.md and the
mcp.junocode and instructions config entries. Without --project it goes to
$XDG_CONFIG_HOME/opencode (default ~/.config/opencode); with --project DIR it
goes to DIR/.opencode and DIR/opencode.json. A .jsonc config is never edited:
its entries are printed to add by hand. --remove takes the integration back
out, --dry-run only prints the actions.`

// runIntegrate is the integrate subcommand; it returns the process exit
// code: 0 done, 1 error, 2 usage.
func runIntegrate(args []string) int {
	fs := flag.NewFlagSet("integrate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, integrateUsage) }
	project := fs.String("project", "", "install into DIR/.opencode for one project")
	binFlag := fs.String("bin", "", "directory holding junocode-mcp")
	remove := fs.Bool("remove", false, "uninstall the integration")
	dry := fs.Bool("dry-run", false, "print the actions without changing anything")
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
	if len(pos) != 1 || pos[0] != "opencode" { // the one tool we install
		fmt.Fprintln(os.Stderr, integrateUsage)
		return 2
	}
	// the MCP server is what the config entries point at
	bin := *binFlag
	if bin == "" {
		if exe, err := os.Executable(); err == nil {
			bin = filepath.Dir(exe)
		}
	}
	if fi, err := os.Stat(filepath.Join(bin, "junocode-mcp")); err != nil || fi.IsDir() || fi.Mode().Perm()&0111 == 0 {
		fmt.Fprintf(os.Stderr, "junocode integrate: junocode-mcp not found in %s: run make plugin or pass --bin\n", bin)
		return 1
	}
	projectDir := *project
	if projectDir != "" {
		fi, err := os.Stat(projectDir)
		if err != nil || !fi.IsDir() {
			fmt.Fprintln(os.Stderr, "junocode integrate: --project dir not found: "+projectDir)
			return 1
		}
	}
	// target dir T and the config candidates C
	var target, jsonPath, jsoncPath string
	if projectDir == "" {
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			xdg = filepath.Join(os.Getenv("HOME"), ".config")
		}
		target = filepath.Join(xdg, "opencode")
	} else {
		target = filepath.Join(projectDir, ".opencode")
	}
	if projectDir == "" {
		jsonPath, jsoncPath = filepath.Join(target, "opencode.json"), filepath.Join(target, "opencode.jsonc")
	} else {
		jsonPath, jsoncPath = filepath.Join(projectDir, "opencode.json"), filepath.Join(projectDir, "opencode.jsonc")
	}
	share := filepath.Join(target, "junocode") // SHARE
	mcpBin := filepath.Join(bin, "junocode-mcp")
	instr := filepath.Join(share, "junocode.md")

	cmdFiles, err := opencode.FS.ReadDir("command")
	if err != nil {
		fmt.Fprintln(os.Stderr, "junocode integrate:", err)
		return 1
	}

	// the actions, printed the same with and without --dry-run
	writeFile := func(path string, data []byte) error {
		if !*dry {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, data, 0o644); err != nil {
				return err
			}
		}
		fmt.Println("write " + path)
		return nil
	}
	updateFile := func(path string, data []byte) error {
		if !*dry {
			if err := os.WriteFile(path, data, 0o644); err != nil {
				return err
			}
		}
		fmt.Println("update " + path)
		return nil
	}
	removeFile := func(path string) error {
		if !*dry {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
		fmt.Println("remove " + path)
		return nil
	}
	// backup is the config's original bytes, kept once
	backup := func(path string) error {
		bak := path + ".junocode-bak"
		if isFile(bak) {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !*dry {
			if err := os.WriteFile(bak, b, 0o644); err != nil {
				return err
			}
		}
		fmt.Println("write " + bak)
		return nil
	}
	printHand := func(verb string) {
		fmt.Printf("opencode config %s has comments; %s these entries by hand:\n", jsoncPath, verb)
		if b, err := json.MarshalIndent(handEntries(mcpBin, instr), "", "  "); err == nil {
			fmt.Println(string(b))
		}
	}

	install := func() error {
		for _, e := range cmdFiles {
			b, err := opencode.FS.ReadFile("command/" + e.Name())
			if err != nil {
				return err
			}
			if err := writeFile(filepath.Join(target, "command", e.Name()), b); err != nil {
				return err
			}
		}
		guide, err := opencode.FS.ReadFile("junocode.md")
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(share, "junocode.md"), guide); err != nil {
			return err
		}
		switch {
		case isFile(jsoncPath): // comments: print, never edit
			printHand("add")
		case isFile(jsonPath):
			b, err := os.ReadFile(jsonPath)
			if err != nil {
				return err
			}
			out, err := mergeConfig(b, mcpBin, instr)
			if err != nil {
				return fmt.Errorf("%s: %w", jsonPath, err)
			}
			if err := backup(jsonPath); err != nil {
				return err
			}
			if err := updateFile(jsonPath, out); err != nil {
				return err
			}
		default: // a fresh config from the embedded template
			tmpl, err := opencode.FS.ReadFile("opencode.json")
			if err != nil {
				return err
			}
			out := strings.ReplaceAll(string(tmpl), "JUNOCODE_BIN", bin)
			out = strings.ReplaceAll(out, "JUNOCODE_SHARE", share)
			if err := writeFile(jsonPath, []byte(out)); err != nil {
				return err
			}
		}
		return nil
	}

	uninstall := func() error {
		for _, e := range cmdFiles {
			p := filepath.Join(target, "command", e.Name())
			if !isFile(p) {
				continue
			}
			if err := removeFile(p); err != nil {
				return err
			}
		}
		if fi, err := os.Stat(share); err == nil && fi.IsDir() {
			if !*dry {
				// only the file we installed; the directory goes only when empty
				if err := os.Remove(filepath.Join(share, "junocode.md")); err != nil && !os.IsNotExist(err) {
					return err
				}
				os.Remove(share)
			}
			fmt.Println("remove " + share)
		}
		switch {
		case isFile(jsoncPath):
			printHand("remove")
		case isFile(jsonPath):
			b, err := os.ReadFile(jsonPath)
			if err != nil {
				return err
			}
			out, err := stripConfig(b, instr)
			if err != nil {
				return fmt.Errorf("%s: %w", jsonPath, err)
			}
			if err := updateFile(jsonPath, out); err != nil {
				return err
			}
		}
		return nil
	}

	if *remove {
		err = uninstall()
	} else {
		err = install()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "junocode integrate:", err)
		return 1
	}
	return 0
}

// isFile reports whether path is an existing regular file.
func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// handEntries is our config entry pair as one JSON object, for a config
// that is printed to be edited by hand.
func handEntries(mcpPath, instrPath string) map[string]any {
	return map[string]any{
		"mcp": map[string]any{"junocode": map[string]any{
			"type":    "local",
			"command": []string{mcpPath},
			"enabled": true,
		}},
		"instructions": []string{instrPath},
	}
}

// setEntries puts the junocode MCP server and the instructions file into
// config m, keeping the other mcp servers and instructions already there.
func setEntries(m map[string]any, mcpPath, instrPath string) {
	mcp, _ := m["mcp"].(map[string]any)
	if mcp == nil {
		mcp = map[string]any{}
		m["mcp"] = mcp
	}
	mcp["junocode"] = map[string]any{
		"type":    "local",
		"command": []string{mcpPath},
		"enabled": true,
	}
	switch v := m["instructions"].(type) {
	case nil:
		m["instructions"] = []any{instrPath}
	case string:
		if v == instrPath {
			m["instructions"] = []any{instrPath}
		} else {
			m["instructions"] = []any{v, instrPath}
		}
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok && s == instrPath {
				return
			}
		}
		m["instructions"] = append(v, instrPath)
	default:
		m["instructions"] = []any{instrPath}
	}
}

// mergeConfig adds our two entries to config data and rewrites it with a
// two-space indent and a trailing newline.
func mergeConfig(data []byte, mcpPath, instrPath string) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	setEntries(m, mcpPath, instrPath)
	return indentJSON(m)
}

// stripConfig takes our two entries back out of config data, dropping
// mcp and instructions when they end up empty.
func stripConfig(data []byte, instrPath string) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if mcp, ok := m["mcp"].(map[string]any); ok {
		delete(mcp, "junocode")
		if len(mcp) == 0 {
			delete(m, "mcp")
		}
	}
	if list, ok := m["instructions"].([]any); ok {
		out := make([]any, 0, len(list))
		for _, e := range list {
			if s, ok := e.(string); ok && s == instrPath {
				continue
			}
			out = append(out, e)
		}
		if len(out) == 0 {
			delete(m, "instructions")
		} else {
			m["instructions"] = out
		}
	}
	return indentJSON(m)
}

// indentJSON is json.MarshalIndent with a trailing newline and no HTML
// escaping, so paths stay readable.
func indentJSON(m map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
