// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// limits for one attached file: the first lines and bytes of a file are
// enough to place it in a prompt.
const (
	attachLines = 400
	attachBytes = 16 << 10
	// maxComplete bounds a completion list drawn on screen.
	maxComplete = 100
)

// colonCommands are the ':' commands of the prompt; slashAliases their
// '/' spelling. The palette lists the same names.
var (
	colonCommands = []string{":q", ":quit", ":kill", ":help", ":compact", ":r"}
	slashAliases  = []string{"/exit", "/quit", "/help"}
)

// expandAt turns @path mentions in an agent line into attached file
// contents: the text keeps its @mentions and gains one
// "\n\n[path]\ncontent" block per existing file. A mention that names a
// path (it contains '/') or an existing file must resolve; anything else
// is prose and stays as it is. Contents are capped at attachLines lines
// and attachBytes bytes.
func expandAt(text, cwd string) (string, error) {
	var (
		missing []string
		blocks  []string
	)
	for _, tok := range strings.Fields(text) {
		if !strings.HasPrefix(tok, "@") {
			continue
		}
		rest := strings.TrimPrefix(tok, "@")
		if rest == "" {
			continue
		}
		looksPath := strings.ContainsRune(rest, '/')
		path := rest
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		fi, err := os.Stat(path)
		switch {
		case err == nil && !fi.IsDir():
			content, rerr := readFileCap(path)
			if rerr != nil {
				missing = append(missing, rest)
				continue
			}
			blocks = append(blocks, fmt.Sprintf("[%s]\n%s", rest, content))
		case looksPath:
			missing = append(missing, rest)
		default:
			// prose, e.g. "@you"
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("no such file: %s", strings.Join(missing, ", "))
	}
	if len(blocks) == 0 {
		return text, nil
	}
	return text + "\n\n" + strings.Join(blocks, "\n\n"), nil
}

// readFileCap reads a file up to attachLines lines and attachBytes bytes.
func readFileCap(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := io.LimitReader(f, attachBytes+1)
	b, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	truncated := len(b) > attachBytes
	if truncated {
		b = b[:attachBytes]
	}
	s := string(b)
	if !truncated {
		lines := strings.Split(s, "\n")
		if len(lines) > attachLines {
			lines = lines[:attachLines]
			s = strings.Join(lines, "\n") + "\n"
		}
	}
	return s, nil
}

// completer answers Tab for the prompt: ':' and '/' commands, skill names
// and paths, depending on the token before the cursor.
type completer struct {
	cwd    func() string
	skills func() []string
}

// complete replaces the non-blank run before pos with matching
// candidates (lineedit turns them into an insertion or a list).
func (c *completer) complete(line string, pos int) []string {
	runes := []rune(line)
	if pos > len(runes) {
		pos = len(runes)
	}
	ts := pos
	for ts > 0 && !unicode.IsSpace(runes[ts-1]) {
		ts--
	}
	tok := string(runes[ts:pos])
	cwd := c.cwd()
	switch {
	case strings.HasPrefix(tok, ":"):
		return filterPrefix(colonCommands, tok)
	case strings.HasPrefix(tok, "/"):
		out := filterPrefix(slashAliases, tok)
		return capList(append(out, pathCandidates(cwd, tok)...))
	case strings.ContainsRune(tok, '/') || strings.HasPrefix(tok, ".") || strings.HasPrefix(tok, "~"):
		return pathCandidates(cwd, tok)
	default:
		var out []string
		if c.skills != nil {
			out = append(out, filterPrefix(skillNames(c.skills()), tok)...)
		}
		out = append(out, pathCandidates(cwd, tok)...)
		return capList(out)
	}
}

// skillNames extracts the name of each "name: description" skill line.
func skillNames(skills []string) []string {
	out := make([]string, 0, len(skills))
	for _, s := range skills {
		name := s
		if i := strings.Index(s, ":"); i > 0 {
			name = strings.TrimSpace(s[:i])
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// filterPrefix keeps the items starting with tok.
func filterPrefix(items []string, tok string) []string {
	var out []string
	for _, it := range items {
		if strings.HasPrefix(it, tok) {
			out = append(out, it)
		}
	}
	return out
}

// capList bounds a completion list.
func capList(items []string) []string {
	if len(items) > maxComplete {
		return items[:maxComplete]
	}
	return items
}

// pathCandidates lists the entries of the directory part of tok, keeping
// the token's own spelling; directories get a trailing '/'.
func pathCandidates(cwd, tok string) []string {
	if strings.HasPrefix(tok, "~") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil
		}
		tok = filepath.Join(home, strings.TrimPrefix(tok, "~"))
	}
	dirPart, base := "", tok
	if i := strings.LastIndex(tok, "/"); i >= 0 {
		dirPart, base = tok[:i+1], tok[i+1:]
	}
	dir := dirPart
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(cwd, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") {
			continue
		}
		if !strings.HasPrefix(name, base) {
			continue
		}
		suffix := ""
		if e.IsDir() {
			suffix = "/"
		}
		out = append(out, dirPart+name+suffix)
		if len(out) >= maxComplete {
			break
		}
	}
	return out
}
