// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Checkpoints copy the workspace beside the session record. juno's own
// snapshot works on an overlay root, and an agent cell has a read-only host
// root with the workspace bound in, so the bind is what must be saved.

const (
	maxCheckpointBytes = 512 << 20
	maxCheckpointFiles = 50000
)

var tagRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type copier struct {
	bytes int64
	files int
}

func (c *copier) tree(src, dst string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range ents {
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		st, err := os.Lstat(s)
		if err != nil {
			return err
		}
		c.files++
		if c.files > maxCheckpointFiles {
			return fmt.Errorf("workspace has more than %d entries", maxCheckpointFiles)
		}
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			t, err := os.Readlink(s)
			if err != nil {
				return err
			}
			if err := os.Symlink(t, d); err != nil {
				return err
			}
		case st.IsDir():
			if err := os.Mkdir(d, st.Mode().Perm()|0o700); err != nil {
				return err
			}
			if err := c.tree(s, d); err != nil {
				return err
			}
			os.Chmod(d, st.Mode().Perm())
		case st.Mode().IsRegular():
			c.bytes += st.Size()
			if c.bytes > maxCheckpointBytes {
				return fmt.Errorf("workspace is larger than %d MiB", maxCheckpointBytes>>20)
			}
			if err := copyFile(s, d, st.Mode().Perm()); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(s, d string, perm os.FileMode) error {
	in, err := os.Open(s)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(d, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(d, perm)
}

// Checkpoint saves the workspace under tag.
func (a *Agent) Checkpoint(tag string) error {
	if !tagRe.MatchString(tag) || strings.HasPrefix(tag, ".") {
		return fmt.Errorf("bad tag %q: 1-64 characters of A-Za-z0-9_.-", tag)
	}
	if a.cfg.CheckpointDir == "" {
		return fmt.Errorf("checkpoints are not configured")
	}
	dst := filepath.Join(a.cfg.CheckpointDir, tag)
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("checkpoint %q exists", tag)
	}
	tmp := dst + ".tmp"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	if err := (&copier{}).tree(a.cfg.Workspace, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// Checkpoints lists the saved tags.
func (a *Agent) Checkpoints() []string {
	ents, _ := os.ReadDir(a.cfg.CheckpointDir)
	var out []string
	for _, e := range ents {
		if e.IsDir() && !strings.HasSuffix(e.Name(), ".tmp") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// Restore puts the workspace back to the state saved under tag.
func (a *Agent) Restore(tag string) error {
	if !tagRe.MatchString(tag) || strings.HasPrefix(tag, ".") || strings.HasSuffix(tag, ".tmp") {
		return fmt.Errorf("bad tag %q", tag)
	}
	src := filepath.Join(a.cfg.CheckpointDir, tag)
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		return fmt.Errorf("no checkpoint %q (have: %s)", tag, strings.Join(a.Checkpoints(), ", "))
	}
	ents, err := os.ReadDir(a.cfg.Workspace)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := os.RemoveAll(filepath.Join(a.cfg.Workspace, e.Name())); err != nil {
			return err
		}
	}
	return (&copier{}).tree(src, a.cfg.Workspace)
}
