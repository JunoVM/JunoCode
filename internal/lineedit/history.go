// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package lineedit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// historyCap is the number of entries kept; historyEntryMax bounds one
// entry in bytes.
const (
	historyCap       = 500
	historyEntryMax  = 4096
	historyFileBytes = 1 << 20
)

// History is the command history of one workspace, kept in
// $XDG_STATE_HOME/junocode/history/ (falling back to
// ~/.local/state/junocode/history/) as one JSON string per line. An entry
// that cannot be stored on disk is still kept in memory.
type History struct {
	path string
	e    []string
}

// LoadHistory opens, creating it when missing, the history file for the
// workspace path. A path that cannot be read or written still yields a
// usable in-memory history.
func LoadHistory(workspace string) *History {
	h := &History{}
	p := file(workspace)
	if p == "" {
		return h
	}
	h.path = p
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		h.path = ""
		return h
	}
	h.load(p)
	return h
}

// stateDir is the state root for histories, "" when undeterminable.
func stateDir() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "junocode", "history")
}

// file is the history file of one workspace: the hash of its path.
func file(workspace string) string {
	base := stateDir()
	if base == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(workspace)))
	return filepath.Join(base, hex.EncodeToString(sum[:8])+".jsonl")
}

// Add appends line and persists the history, skipping empty or oversized
// entries and duplicates of the newest entry, and dropping the oldest
// entries beyond historyCap.
func (h *History) Add(line string) {
	if line == "" || len(line) > historyEntryMax {
		return
	}
	if n := len(h.e); n > 0 && h.e[n-1] == line {
		return
	}
	h.e = append(h.e, line)
	if len(h.e) > historyCap {
		h.e = h.e[len(h.e)-historyCap:]
	}
	h.save()
}

// Entries returns the entries, oldest first.
func (h *History) Entries() []string {
	out := make([]string, len(h.e))
	copy(out, h.e)
	return out
}

// save writes the entries, one JSON string per line, atomically. The
// oldest entries are dropped first when the file would grow beyond
// historyFileBytes.
func (h *History) save() {
	if h.path == "" {
		return
	}
	for {
		var b []byte
		for _, e := range h.e {
			j, err := json.Marshal(e)
			if err != nil {
				return
			}
			b = append(b, j...)
			b = append(b, '\n')
		}
		if len(b) <= historyFileBytes || len(h.e) <= 1 {
			tmp := h.path + ".tmp"
			if err := os.WriteFile(tmp, b, 0o600); err != nil {
				return
			}
			_ = os.Rename(tmp, h.path)
			return
		}
		h.e = h.e[1:]
	}
}

// load reads the file back into h; malformed lines are skipped and only
// the newest historyCap entries are kept.
func (h *History) load(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), historyFileBytes)
	for sc.Scan() {
		var s string
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil || s == "" || len(s) > historyEntryMax {
			continue
		}
		h.e = append(h.e, s)
	}
	if len(h.e) > historyCap {
		h.e = h.e[len(h.e)-historyCap:]
	}
}
