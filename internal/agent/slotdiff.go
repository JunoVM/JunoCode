// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// A slot's changes are read from its overlay upper on the host. The upper is
// written by untrusted code: it is walked with Lstat, never through a symlink,
// files are opened with openat2(RESOLVE_NO_SYMLINKS), and anything but regular
// files, directories and whiteouts is skipped.

const (
	maxDiffBytes  = 256 << 10
	maxMergeBytes = 64 << 20
	maxDiffFile   = 1 << 20
	maxChanges    = 10000
	resolveNoSyml = 0x04
	maxLCSProduct = 4 << 20
	diffContext   = 3
)

type change struct {
	rel  string
	del  bool
	skip string // why the entry is ignored
	mode os.FileMode
}

func isWhiteout(l Layer, p string, fi os.FileInfo) bool {
	if l.Whiteout != nil {
		return l.Whiteout(p, fi)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode()&os.ModeCharDevice != 0 && st.Rdev == 0
}

func opaque(p string) bool {
	buf := make([]byte, 8)
	for _, k := range []string{"trusted.overlay.opaque", "user.overlay.opaque"} {
		if n, err := syscall.Getxattr(p, k, buf); err == nil && n == 1 && buf[0] == 'y' {
			return true
		}
	}
	return false
}

// collect lists the changes in the upper, sorted by path.
func (a *Agent) collect(l Layer, w *workspace) ([]change, bool, error) {
	var out []change
	more := false
	var walk func(rel string) error
	walk = func(rel string) error {
		dir := filepath.Join(l.Dir, rel)
		ents, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, e := range ents {
			have[e.Name()] = true
			if len(out) >= maxChanges {
				more = true
				return nil
			}
			p := filepath.Join(dir, e.Name())
			r := filepath.Join(rel, e.Name())
			if a.inBuild(r) {
				continue
			}
			fi, err := os.Lstat(p)
			if err != nil {
				continue
			}
			switch {
			case isWhiteout(l, p, fi):
				out = append(out, change{rel: r, del: true})
			case fi.Mode()&os.ModeSymlink != 0:
				out = append(out, change{rel: r, skip: "symlink"})
			case fi.IsDir():
				if err := walk(r); err != nil {
					return err
				}
			case fi.Mode().IsRegular():
				out = append(out, change{rel: r, mode: fi.Mode().Perm()})
			default:
				out = append(out, change{rel: r, skip: "special file"})
			}
		}
		if rel != "" && opaque(dir) {
			if abs, err := w.abs(rel); err == nil {
				if wents, err := os.ReadDir(abs); err == nil {
					for _, e := range wents {
						if !have[e.Name()] {
							out = append(out, change{rel: filepath.Join(rel, e.Name()), del: true})
						}
					}
				}
			}
		}
		return nil
	}
	if err := walk(""); err != nil {
		return nil, false, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out, more, nil
}

// readUpper reads one regular file of the upper, refusing any symlink on the way.
func readUpper(l Layer, rel string, max int64) ([]byte, error) {
	d, err := syscall.Open(l.Dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(d)
	fd, err := openat2r(d, rel, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0, resolveBeneath|resolveNoMagic|resolveNoSyml)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("larger than %d bytes", max)
	}
	return b, err
}

// readWS reads a workspace file; ok is false when it does not exist.
func readWS(w *workspace, rel string, max int64) (b []byte, ok bool, err error) {
	f, err := w.open(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if strings.Contains(err.Error(), "no such file") || strings.Contains(err.Error(), "not a directory") {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, true, fmt.Errorf("not a regular file")
	}
	b, err = io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("larger than %d bytes", max)
	}
	return b, true, err
}

func (a *Agent) slotLayer(ctx context.Context, name string) (int, Layer, error) {
	a.mu.Lock()
	i, err := a.slotIndex(name)
	if err == nil && !a.slots[i].live {
		err = fmt.Errorf("slot %s is free", slotName(i))
	}
	a.mu.Unlock()
	if err != nil {
		return 0, Layer{}, err
	}
	l, err := a.cfg.Pool.Upper(ctx, slotName(i))
	if err != nil {
		return 0, Layer{}, fmt.Errorf("%s: %v", slotName(i), err)
	}
	return i, l, nil
}

func (a *Agent) cellDiff(ctx context.Context, name string) (string, error) {
	_, l, err := a.slotLayer(ctx, name)
	if err != nil {
		return a.withUsage("", err)
	}
	w, err := openWorkspace(a.cfg.Workspace)
	if err != nil {
		return a.withUsage("", err)
	}
	defer w.close()
	chs, more, err := a.collect(l, w)
	if err != nil {
		return a.withUsage("", err)
	}
	var b strings.Builder
	for _, c := range chs {
		if b.Len() > maxDiffBytes {
			break
		}
		old, exists, oerr := readWS(w, c.rel, maxDiffFile)
		switch {
		case c.skip != "":
			fmt.Fprintf(&b, "skipped %s: %s\n", c.rel, c.skip)
		case c.del:
			if !exists {
				continue
			}
			if oerr != nil {
				fmt.Fprintf(&b, "deleted %s\n", c.rel)
			} else {
				b.WriteString(unified(c.rel, old, nil, false))
			}
		default:
			nw, err := readUpper(l, c.rel, maxDiffFile)
			if err != nil {
				fmt.Fprintf(&b, "changed %s: not compared: %v\n", c.rel, err)
				continue
			}
			if exists && oerr != nil {
				fmt.Fprintf(&b, "changed %s: not compared: %v\n", c.rel, oerr)
				continue
			}
			if exists && bytes.Equal(old, nw) {
				continue
			}
			if bytes.IndexByte(nw, 0) >= 0 || bytes.IndexByte(old, 0) >= 0 {
				fmt.Fprintf(&b, "binary file changed: %s\n", c.rel)
				continue
			}
			b.WriteString(unified(c.rel, old, nw, !exists))
		}
	}
	out := b.String()
	if len(out) > maxDiffBytes {
		out = out[:maxDiffBytes] + "\n[diff truncated at 256 KiB]\n"
	}
	if more {
		out += "[more than 10000 changes: listing cut short]\n"
	}
	if out == "" {
		out = "no changes\n"
	}
	return a.withUsage(out, nil)
}

type dop struct {
	k byte
	s string
}

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	s := strings.Split(string(b), "\n")
	if s[len(s)-1] == "" {
		s = s[:len(s)-1]
	}
	return s
}

func diffOps(x, y []string) []dop {
	p := 0
	for p < len(x) && p < len(y) && x[p] == y[p] {
		p++
	}
	s := 0
	for s < len(x)-p && s < len(y)-p && x[len(x)-1-s] == y[len(y)-1-s] {
		s++
	}
	mx, my := x[p:len(x)-s], y[p:len(y)-s]
	var ops []dop
	for _, l := range x[:p] {
		ops = append(ops, dop{' ', l})
	}
	if len(mx)*len(my) > maxLCSProduct {
		for _, l := range mx {
			ops = append(ops, dop{'-', l})
		}
		for _, l := range my {
			ops = append(ops, dop{'+', l})
		}
	} else {
		n, m := len(mx), len(my)
		t := make([][]int32, n+1)
		for i := range t {
			t[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if mx[i] == my[j] {
					t[i][j] = t[i+1][j+1] + 1
				} else {
					t[i][j] = max(t[i+1][j], t[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < n || j < m {
			switch {
			case i < n && j < m && mx[i] == my[j]:
				ops = append(ops, dop{' ', mx[i]})
				i++
				j++
			case j >= m || (i < n && t[i+1][j] >= t[i][j+1]):
				ops = append(ops, dop{'-', mx[i]})
				i++
			default:
				ops = append(ops, dop{'+', my[j]})
				j++
			}
		}
	}
	for _, l := range x[len(x)-s:] {
		ops = append(ops, dop{' ', l})
	}
	return ops
}

// unified renders a unified diff of old to nw (nil nw = deletion).
func unified(rel string, old, nw []byte, added bool) string {
	deleted := nw == nil && !added
	ops := diffOps(splitLines(old), splitLines(nw))
	var b strings.Builder
	from, to := "a/"+rel, "b/"+rel
	if added {
		from = "/dev/null"
	}
	if deleted {
		to = "/dev/null"
	}
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", from, to)
	var idx []int
	for i, o := range ops {
		if o.k != ' ' {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return b.String()
	}
	for g := 0; g < len(idx); {
		lo := max(idx[g]-diffContext, 0)
		e := g
		for e+1 < len(idx) && idx[e+1]-idx[e] <= 2*diffContext+1 {
			e++
		}
		hi := min(idx[e]+diffContext+1, len(ops))
		on, nn := 0, 0
		for _, o := range ops[:lo] {
			if o.k != '+' {
				on++
			}
			if o.k != '-' {
				nn++
			}
		}
		oc, nc := 0, 0
		for _, o := range ops[lo:hi] {
			if o.k != '+' {
				oc++
			}
			if o.k != '-' {
				nc++
			}
		}
		os_, ns := on+1, nn+1
		if oc == 0 {
			os_ = on
		}
		if nc == 0 {
			ns = nn
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", os_, oc, ns, nc)
		for _, o := range ops[lo:hi] {
			b.WriteByte(o.k)
			b.WriteString(o.s)
			b.WriteByte('\n')
		}
		g = e + 1
	}
	return b.String()
}

// wanted reports whether rel is one of the listed paths or below one.
func wanted(rel string, sel []string) bool {
	if len(sel) == 0 {
		return true
	}
	for _, s := range sel {
		if rel == s || strings.HasPrefix(rel, s+"/") {
			return true
		}
	}
	return false
}

// newer reports whether rel (a file or a tree) was modified after t.
func newer(abs string, t time.Time) bool {
	late := false
	filepath.WalkDir(abs, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(t) {
			late = true
			return filepath.SkipAll
		}
		return nil
	})
	return late
}

// cellMerge applies the slot's changes to the workspace. A path is applied
// only when its workspace copy was not modified after the slot was created;
// otherwise it is reported as a conflict and left alone. A full merge with no
// conflict or skipped entry resets the slot.
func (a *Agent) cellMerge(ctx context.Context, name string, paths []string) (string, error) {
	i, l, err := a.slotLayer(ctx, name)
	if err != nil {
		return a.withUsage("", err)
	}
	a.mu.Lock()
	s := &a.slots[i]
	if s.busy {
		a.mu.Unlock()
		return a.withUsage("", fmt.Errorf("slot %s is busy", slotName(i)))
	}
	s.busy = true
	created := s.created
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.slots[i].busy = false
		a.mu.Unlock()
	}()
	w, err := openWorkspace(a.cfg.Workspace)
	if err != nil {
		return a.withUsage("", err)
	}
	defer w.close()
	var sel []string
	for _, p := range paths {
		r, err := w.rel(p)
		if err != nil {
			return a.withUsage("", pathErr("merge", p, err))
		}
		sel = append(sel, r)
	}
	chs, more, err := a.collect(l, w)
	if err != nil {
		return a.withUsage("", err)
	}
	var applied, conflicts, skipped, same int
	var b strings.Builder
	for _, c := range chs {
		if !wanted(c.rel, sel) {
			continue
		}
		if c.skip != "" {
			skipped++
			fmt.Fprintf(&b, "skipped %s: %s\n", c.rel, c.skip)
			continue
		}
		abs, aerr := w.abs(c.rel)
		old, exists, oerr := readWS(w, c.rel, maxMergeBytes)
		if aerr != nil && !exists {
			// parent may not exist yet: only a deletion can be moot
			if c.del {
				continue
			}
			exists, oerr = false, nil
		}
		if c.del {
			if !exists && aerr != nil {
				continue
			}
			if _, err := os.Lstat(abs); err != nil {
				continue
			}
			if newer(abs, created) {
				conflicts++
				fmt.Fprintf(&b, "conflict %s: changed in the workspace since the slot was created\n", c.rel)
				continue
			}
			if err := os.RemoveAll(abs); err != nil {
				skipped++
				fmt.Fprintf(&b, "skipped %s: %v\n", c.rel, err)
				continue
			}
			applied++
			fmt.Fprintf(&b, "deleted %s\n", c.rel)
			continue
		}
		nw, err := readUpper(l, c.rel, maxMergeBytes)
		if err != nil {
			skipped++
			fmt.Fprintf(&b, "skipped %s: %v\n", c.rel, err)
			continue
		}
		if exists && oerr == nil && bytes.Equal(old, nw) {
			same++
			continue
		}
		if fi, err := os.Lstat(abs); err == nil && (fi.ModTime().After(created) || fi.IsDir()) {
			conflicts++
			fmt.Fprintf(&b, "conflict %s: changed in the workspace since the slot was created\n", c.rel)
			continue
		}
		f, err := w.create(c.rel)
		if err != nil {
			skipped++
			fmt.Fprintf(&b, "skipped %s: %v\n", c.rel, err)
			continue
		}
		_, err = f.Write(nw)
		if err == nil {
			err = f.Chmod(c.mode)
		}
		f.Close()
		if err != nil {
			skipped++
			fmt.Fprintf(&b, "skipped %s: %v\n", c.rel, err)
			continue
		}
		applied++
		fmt.Fprintf(&b, "merged %s\n", c.rel)
	}
	if more {
		skipped++
		b.WriteString("more than 10000 changes: the rest was not merged\n")
	}
	fmt.Fprintf(&b, "%s: %d applied, %d conflicts, %d skipped, %d unchanged\n", slotName(i), applied, conflicts, skipped, same)
	if len(sel) == 0 && conflicts == 0 && skipped == 0 {
		if err := a.cfg.Pool.Reset(ctx, slotName(i)); err == nil {
			a.mu.Lock()
			a.slots[i] = slotState{}
			a.mu.Unlock()
			b.WriteString(slotName(i) + " reset\n")
		} else {
			fmt.Fprintf(&b, "reset failed: %v\n", err)
		}
	}
	return a.withUsage(b.String(), nil)
}

// inBuild reports whether rel is the build dir or below it.
func (a *Agent) inBuild(rel string) bool {
	b := a.cfg.BuildDir
	return b != "" && (rel == b || strings.HasPrefix(rel, b+string(filepath.Separator)))
}
