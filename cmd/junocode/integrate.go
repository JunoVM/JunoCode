// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// integrate installs an integration into its host tool. For opencode it
// copies the embedded command files and guidance, then adds the config
// entries: the junocode MCP server, the juno MCP server when juno-mcp sits
// next to it, and the instructions file. It reads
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

	opencode "github.com/JunoVM/junocode/integrations/opencode"
)

const integrateUsage = `usage: junocode integrate opencode [--project DIR] [--bin DIR] [--remove] [--dry-run]
install the opencode integration: the seven command files, junocode.md and the
mcp.junocode, mcp.juno (when --bin holds juno-mcp) and instructions config
entries. Without --project it goes to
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
	binFlag := fs.String("bin", "", "directory holding junocode-mcp (and juno-mcp)")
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
	servers := map[string]string{"junocode": mcpBin}
	if p := filepath.Join(bin, "juno-mcp"); isExecFile(p) {
		servers["juno"] = p
	}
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
		if b, err := json.MarshalIndent(handEntries(servers, instr), "", "  "); err == nil {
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
			out, err := mergeConfig(b, servers, instr)
			if err != nil {
				return fmt.Errorf("%s: %w", jsonPath, err)
			}
			if err := backup(jsonPath); err != nil {
				return err
			}
			if err := updateFile(jsonPath, out); err != nil {
				return err
			}
		default: // a fresh config holding only our entries
			out, err := mergeConfig([]byte(`{"$schema":"https://opencode.ai/config.json"}`), servers, instr)
			if err != nil {
				return err
			}
			if err := writeFile(jsonPath, out); err != nil {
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
			// a config we created (no backup of an original) that holds
			// nothing but the schema goes with us
			if !isFile(jsonPath+".junocode-bak") && onlySchema(out) {
				return removeFile(jsonPath)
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

// onlySchema reports whether config data holds no key but $schema.
func onlySchema(data []byte) bool {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return false
	}
	delete(m, "$schema")
	return len(m) == 0
}

// isFile reports whether path is an existing regular file.
func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// isExecFile reports whether path is an executable regular file.
func isExecFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0111 != 0
}

// mcpEntry is one local MCP server entry in opencode's format.
func mcpEntry(path string) map[string]any {
	return map[string]any{"type": "local", "command": []string{path}, "enabled": true}
}

// handEntries is our config entries as one JSON object, for a config
// that is printed to be edited by hand.
func handEntries(servers map[string]string, instrPath string) map[string]any {
	mcp := map[string]any{}
	for name, path := range servers {
		mcp[name] = mcpEntry(path)
	}
	return map[string]any{"mcp": mcp, "instructions": []string{instrPath}}
}

// setEntries puts our MCP servers and the instructions file into config m,
// keeping the other mcp servers and instructions already there.
func setEntries(m map[string]any, servers map[string]string, instrPath string) {
	mcp, _ := m["mcp"].(map[string]any)
	if mcp == nil {
		mcp = map[string]any{}
		m["mcp"] = mcp
	}
	for name, path := range servers {
		mcp[name] = mcpEntry(path)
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

// mergeConfig adds our entries to config data and rewrites it with a
// two-space indent and a trailing newline.
func mergeConfig(data []byte, servers map[string]string, instrPath string) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	setEntries(m, servers, instrPath)
	return indentJSON(m)
}

// stripConfig takes our entries back out of config data, dropping
// mcp and instructions when they end up empty.
func stripConfig(data []byte, instrPath string) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if mcp, ok := m["mcp"].(map[string]any); ok {
		delete(mcp, "junocode")
		// a juno entry is ours only when it runs a juno-mcp
		if e, ok := mcp["juno"].(map[string]any); ok {
			if cmd, ok := e["command"].([]any); ok && len(cmd) == 1 {
				if s, ok := cmd[0].(string); ok && filepath.Base(s) == "juno-mcp" {
					delete(mcp, "juno")
				}
			}
		}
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
