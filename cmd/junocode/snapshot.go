// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// A session snapshot is a bounded copy of the workspace taken when the
// session starts; /diff compares against it (or against git when there is
// no snapshot) and /undo puts it back.
const (
	snapMaxBytes = 64 << 20
	snapMaxFiles = 20000
	// diffFileMax bounds one file the snapshot diff opens.
	diffFileMax = 512 << 10
	// diffMaxLines caps a printed diff, git or snapshot.
	diffMaxLines = 60
	// stateMaxLines caps the whole /diff answer.
	stateMaxLines = 400
)

// stateRoot is $XDG_STATE_HOME/junocode (or ~/.local/state/junocode).
func stateRoot() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "junocode")
}

// snapshotDir is where the session's copy lives.
func snapshotDir(sid string) string {
	return filepath.Join(stateRoot(), "snapshots", sid)
}

// incomplete marks a snapshot that hit its caps: diffing or restoring it
// would invent deletions, so it is refused.
func snapshotIncomplete(dst string) bool {
	_, err := os.Stat(filepath.Join(dst, ".incomplete"))
	return err == nil
}

// takeSnapshot copies dir into the session's snapshot, skipping .git and
// stopping at the caps (then marking the copy incomplete).
func takeSnapshot(sid, dir string) error {
	if dir == "" {
		return fmt.Errorf("no workspace")
	}
	dst := snapshotDir(sid)
	if dst == "" {
		return fmt.Errorf("no state directory")
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	var (
		files      int
		bytes      int64
		incomplete bool
	)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" && filepath.Dir(p) == dir {
				return filepath.SkipDir
			}
			if p == dst || strings.HasPrefix(p, dst+string(filepath.Separator)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // symlinks and specials are not snapshotted
		}
		if files >= snapMaxFiles || bytes >= snapMaxBytes {
			incomplete = true
			return filepath.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		src, oerr := os.Open(p)
		if oerr != nil {
			return nil
		}
		defer src.Close()
		target := filepath.Join(dst, rel)
		if mkerr := os.MkdirAll(filepath.Dir(target), 0o700); mkerr != nil {
			return mkerr
		}
		f, cerr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if cerr != nil {
			return cerr
		}
		n, ierr := io.Copy(f, io.LimitReader(src, snapMaxBytes))
		f.Close()
		files++
		bytes += n
		if n >= snapMaxBytes || bytes >= snapMaxBytes {
			incomplete = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return err
	}
	if incomplete {
		return os.WriteFile(filepath.Join(dst, ".incomplete"), []byte("caps\n"), 0o600)
	}
	return nil
}

// workspaceDiff is everything changed in the workspace this session: the
// session snapshot when there is one, git otherwise.
func workspaceDiff(sid, dir string) string {
	dst := snapshotDir(sid)
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		if snapshotIncomplete(dst) {
			if g, ok := gitDiff(dir); ok {
				return g + "\n(the session snapshot hit its caps; showing git)"
			}
			return "the session snapshot hit its caps and there is no git repository"
		}
		return snapshotDiff(dst, dir)
	}
	if g, ok := gitDiff(dir); ok {
		return g
	}
	return "no session snapshot and no git repository"
}

// snapshotDiff lists what changed since the snapshot, with a short
// unified diff per changed file.
func snapshotDiff(dst, dir string) string {
	var (
		b       strings.Builder
		changed int
	)
	// D and M: snapshot files against the workspace
	err := filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dst, p)
		if rerr != nil || rel == ".incomplete" {
			return nil
		}
		if changed >= stateMaxLines {
			return filepath.SkipAll
		}
		target := filepath.Join(dir, rel)
		old, oerr := readFileLimited(p, diffFileMax)
		if oerr != nil {
			return nil
		}
		nw, nerr := readFileLimited(target, diffFileMax)
		if nerr != nil {
			fmt.Fprintf(&b, "D %s\n", rel)
			changed++
			return nil
		}
		if string(old) == string(nw) {
			return nil
		}
		fmt.Fprintf(&b, "M %s\n", rel)
		changed++
		dg := minidiff(rel, old, nw)
		if dg != "" {
			b.WriteString(capLines(dg, diffMaxLines, "… diff capped"))
			b.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		return err.Error()
	}
	// A: workspace files the snapshot does not know
	inSnap := map[string]bool{}
	filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if rel, rerr := filepath.Rel(dst, p); rerr == nil {
				inSnap[rel] = true
			}
		}
		return nil
	})
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || changed >= stateMaxLines {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if strings.HasPrefix(p, dst) || rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			return nil
		}
		if inSnap[rel] {
			return nil
		}
		fmt.Fprintf(&b, "A %s\n", rel)
		changed++
		return nil
	})
	if changed == 0 {
		return "no changes since the session started"
	}
	return strings.TrimRight(b.String(), "\n")
}

// restoreSnapshot puts the workspace back to the snapshot: snapshot files
// are copied over, files the snapshot does not know are removed (never
// under .git).
func restoreSnapshot(sid, dir string) error {
	dst := snapshotDir(sid)
	if st, err := os.Stat(dst); err != nil || !st.IsDir() {
		return fmt.Errorf("no session snapshot")
	}
	if snapshotIncomplete(dst) {
		return fmt.Errorf("the session snapshot hit its caps; not restoring")
	}
	// copy the snapshot back
	err := filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dst, p)
		if rerr != nil || rel == ".incomplete" {
			return nil
		}
		target := filepath.Join(dir, rel)
		if mkerr := os.MkdirAll(filepath.Dir(target), 0o755); mkerr != nil {
			return mkerr
		}
		src, oerr := os.Open(p)
		if oerr != nil {
			return nil
		}
		defer src.Close()
		mode := os.FileMode(0o644)
		if info, ierr := d.Info(); ierr == nil {
			mode = info.Mode().Perm()
		}
		f, cerr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if cerr != nil {
			return cerr
		}
		defer f.Close()
		_, _ = io.Copy(f, src)
		return nil
	})
	if err != nil {
		return err
	}
	// remove what the snapshot does not know (never .git)
	var dirs []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if _, serr := os.Stat(filepath.Join(dst, rel)); serr == nil {
			return nil
		}
		os.Remove(p)
		return nil
	})
	// bottom-up: remove directories that ended up empty
	for i := len(dirs) - 1; i >= 0; i-- {
		os.Remove(dirs[i]) // fails on non-empty, which is what we want
	}
	return nil
}

// gitDiff is the workspace's state against git, when git and a repository
// are there.
func gitDiff(dir string) (string, bool) {
	git, err := exec.LookPath("git")
	if err != nil {
		return "", false
	}
	out, err := exec.Command(git, "-C", dir, "rev-parse", "--is-inside-work-tree").Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return "", false
	}
	var b strings.Builder
	if st, err := exec.Command(git, "-C", dir, "status", "--porcelain=v1", "-uall").Output(); err == nil {
		if lines := nonEmpty(st); len(lines) > 0 {
			b.WriteString("status:\n")
			for i, ln := range lines {
				if i >= 40 {
					fmt.Fprintf(&b, "… %d more\n", len(lines)-40)
					break
				}
				b.WriteString("  " + ln + "\n")
			}
		}
	}
	diff, err := exec.Command(git, "-C", dir, "diff", "--no-color", "HEAD").Output()
	if err != nil {
		diff, _ = exec.Command(git, "-C", dir, "diff", "--no-color").Output()
	}
	if len(diff) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(capLines(string(diff), stateMaxLines, "… diff capped"))
	}
	if b.Len() == 0 {
		return "no changes", true
	}
	return strings.TrimRight(b.String(), "\n"), true
}

// minidiff is a compact unified diff of old and new: the common prefix
// and suffix are trimmed and only the changed block is shown.
func minidiff(path string, old, nw []byte) string {
	a := splitLines(string(old))
	b := splitLines(string(nw))
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	if pre == len(a) && pre == len(b) {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n@@ -%d,%d +%d,%d @@\n",
		path, path, pre+1, len(a)-pre-suf, pre+1, len(b)-pre-suf)
	for _, l := range a[pre : len(a)-suf] {
		out.WriteString("-" + l + "\n")
	}
	for _, l := range b[pre : len(b)-suf] {
		out.WriteString("+" + l + "\n")
	}
	return out.String()
}

// splitLines splits s into lines (a trailing newline does not make an
// extra empty line; the empty text is no lines at all).
func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// capLines keeps at most n lines of s, then appends marker.
func capLines(s string, n int, marker string) string {
	lines := splitLines(s)
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + "\n" + marker
}

// nonEmpty is the non-empty lines of out.
func nonEmpty(out []byte) []string {
	var out2 []string
	for _, ln := range strings.Split(string(out), "\n") {
		if ln != "" {
			out2 = append(out2, ln)
		}
	}
	return out2
}

// readFileLimited reads a file up to max bytes.
func readFileLimited(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}
