// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitRoot makes a state root as junocode-mcp lays it out.
func waitRoot(t *testing.T) string {
	base := os.TempDir()
	if len(base) > 24 {
		base = "/tmp" // keep the socket path short
	}
	root, err := os.MkdirTemp(base, "jcw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	for _, d := range []string{"config/junocode", "run", "data", "state", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// rec builds one transcript line.
func trec(ts int64, kind string, fields map[string]any) string {
	m := map[string]any{"ts": ts, "kind": kind}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

const waitID = "deadbeef"

func writeTx(t *testing.T, root, id string, lines ...string) string {
	dir := filepath.Join(root, "data/junocode/sessions", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func appendTx(t *testing.T, p, line string) {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// fakeDaemon answers the hello and holds the connection; drop closes it
// right after the hello (a daemon that died while we wait).
func fakeDaemon(t *testing.T, root string, drop bool) {
	sock := filepath.Join(root, "run/junocode/sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close(); os.Remove(sock) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var hdr [4]byte
				if _, err := io.ReadFull(c, hdr[:]); err != nil {
					return
				}
				body := make([]byte, binary.NativeEndian.Uint32(hdr[:]))
				if _, err := io.ReadFull(c, body); err != nil {
					return
				}
				rep, _ := json.Marshal(map[string]any{"ok": true, "v": 1})
				buf := make([]byte, 4+len(rep))
				binary.NativeEndian.PutUint32(buf, uint32(len(rep)))
				copy(buf[4:], rep)
				if _, err := c.Write(buf); err != nil || drop {
					return
				}
				io.Copy(io.Discard, c) // hold: wait reads, never sends
			}(c)
		}
	}()
}

func checkWait(t *testing.T, root, session string, timeout time.Duration, wantLine string, wantCode int) {
	t.Helper()
	line, code, err := waitLine(root, session, timeout)
	if err != nil {
		t.Fatalf("waitLine: %v", err)
	}
	if code != wantCode {
		t.Errorf("exit = %d, want %d (line %q)", code, wantCode, line)
	}
	if line != wantLine {
		t.Errorf("line = %q, want %q", line, wantLine)
	}
}

// The turn already ended: printed without ever needing the daemon.
func TestWaitTurnEnd(t *testing.T) {
	root := waitRoot(t)
	if err := os.WriteFile(filepath.Join(root, "config/junocode/config"), []byte("max-steps = 40\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := int64(1700000000000)
	writeTx(t, root, waitID,
		trec(base, "user", map[string]any{"text": "go"}),
		trec(base+1000, "tool_call", map[string]any{"id": "c1", "name": "read", "args": map[string]any{"filePath": "a"}}),
		trec(base+2000, "tool_call", map[string]any{"id": "c2", "name": "write", "args": map[string]any{"filePath": "b"}}),
		trec(base+300000, "turn_end", map[string]any{"reason": "final", "steps": 3}))
	checkWait(t, root, waitID, time.Second, "turn_end reason=final steps=3/40 writes=1 age=5m", 0)
}

// Default max-steps when there is no config.
func TestWaitTurnEndDefaultSteps(t *testing.T) {
	root := waitRoot(t)
	base := int64(1700000000000)
	writeTx(t, root, waitID,
		trec(base, "user", map[string]any{"text": "go"}),
		trec(base+60000, "turn_end", map[string]any{"reason": "max_steps", "steps": 100}))
	checkWait(t, root, waitID, time.Second, "turn_end reason=max_steps steps=100/100 writes=0 age=1m", 0)
}

// An approval without a decision stops the wait with exit 2; a decision
// clears it and the wait goes on to the turn end.
func TestWaitApproval(t *testing.T) {
	root := waitRoot(t)
	base := int64(1700000000000)
	p := writeTx(t, root, waitID,
		trec(base, "user", map[string]any{"text": "go"}),
		trec(base+1000, "tool_call", map[string]any{"id": "c1", "name": "edit", "args": map[string]any{"filePath": "README.md"}}),
		trec(base+1100, "approval", map[string]any{"id": "ap1", "call": "c1", "class": "write", "summary": "edit README.md"}))
	checkWait(t, root, waitID, time.Second, "approval class=write summary=edit README.md", 2)

	appendTx(t, p, trec(base+2000, "decision", map[string]any{"id": "ap1", "call": "c1", "class": "write", "decision": "approve", "by": "user"}))
	appendTx(t, p, trec(base+300000, "turn_end", map[string]any{"reason": "final", "steps": 1}))
	checkWait(t, root, waitID, time.Second, "turn_end reason=final steps=1/100 writes=1 age=5m", 0)
}

// A running turn with no daemon answering is exit 3, and a daemon that
// dies mid-wait too.
func TestWaitDead(t *testing.T) {
	root := waitRoot(t)
	writeTx(t, root, waitID, trec(1700000000000, "user", map[string]any{"text": "go"}))
	checkWait(t, root, waitID, 5*time.Second, "dead daemon not answering", 3)

	root2 := waitRoot(t)
	writeTx(t, root2, waitID, trec(1700000000000, "user", map[string]any{"text": "go"}))
	fakeDaemon(t, root2, true)
	checkWait(t, root2, waitID, 5*time.Second, "dead daemon not answering", 3)
}

// A live daemon and a turn that never ends: timeout, exit 4.
func TestWaitTimeout(t *testing.T) {
	root := waitRoot(t)
	writeTx(t, root, waitID, trec(1700000000000, "user", map[string]any{"text": "go"}))
	fakeDaemon(t, root, false)
	checkWait(t, root, waitID, 300*time.Millisecond, "timeout", 4)
}

// The transcript is tailed: a turn ending while we block is picked up.
func TestWaitTailsTranscript(t *testing.T) {
	root := waitRoot(t)
	p := writeTx(t, root, waitID, trec(1700000000000, "user", map[string]any{"text": "go"}))
	fakeDaemon(t, root, false)
	go func() {
		time.Sleep(150 * time.Millisecond)
		appendTx(t, p, trec(1700000300000, "turn_end", map[string]any{"reason": "final", "steps": 7}))
	}()
	checkWait(t, root, waitID, 5*time.Second, "turn_end reason=final steps=7/100 writes=0 age=5m", 0)
}

// wait must never start a daemon: no exec, no socket, no lock.
func TestWaitNoDaemonStarted(t *testing.T) {
	for _, tc := range []struct {
		name string
		tx   []string
		want int
	}{
		{"turn ended", []string{
			trec(1700000000000, "user", map[string]any{"text": "go"}),
			trec(1700000060000, "turn_end", map[string]any{"reason": "final", "steps": 1})}, 0},
		{"running turn", []string{trec(1700000000000, "user", map[string]any{"text": "go"})}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := waitRoot(t)
			writeTx(t, root, waitID, tc.tx...)
			marker := filepath.Join(root, "started")
			script := "#!/bin/sh\ntouch " + marker + "\n"
			if err := os.WriteFile(filepath.Join(root, "junocoded"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("JUNOCODE_BIN", filepath.Join(root, "junocoded"))
			t.Setenv("PATH", root+":"+os.Getenv("PATH"))
			t.Setenv("JUNOCODE_NO_AUTOSTART", "")
			_, code, err := waitLine(root, waitID, 5*time.Second)
			if err != nil {
				t.Fatalf("waitLine: %v", err)
			}
			if code != tc.want {
				t.Errorf("exit = %d, want %d", code, tc.want)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("wait started a daemon")
			}
			ents, err := os.ReadDir(filepath.Join(root, "run"))
			if err != nil {
				t.Fatal(err)
			}
			if len(ents) != 0 {
				names := []string{}
				for _, e := range ents {
					names = append(names, e.Name())
				}
				t.Errorf("daemon artefacts in run/: %v", names)
			}
		})
	}
}

// An unambiguous session prefix resolves; a bad name is refused.
func TestResolveSession(t *testing.T) {
	root := waitRoot(t)
	if err := os.MkdirAll(filepath.Join(root, "data/junocode/sessions", waitID), 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := rootDirs(root)
	if id, err := resolveSession(dirs, "dead"); err != nil || id != waitID {
		t.Fatalf("prefix -> %q, %v", id, err)
	}
	if _, err := resolveSession(dirs, "../evil"); err == nil {
		t.Error("path traversal accepted")
	}
}

// Flags may follow the session argument, as the usage shows.
func TestRunWaitArgs(t *testing.T) {
	if code := runWait(nil); code != 1 {
		t.Errorf("no args: exit %d, want 1", code)
	}
	if code := runWait([]string{"--root", "/nonexistent-root-x"}); code != 1 {
		t.Errorf("no session: exit %d, want 1", code)
	}
}
