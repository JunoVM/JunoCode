// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// File tools resolve every path beneath an open descriptor of the workspace
// with openat2(RESOLVE_BENEATH | RESOLVE_NO_MAGICLINKS): the kernel refuses a
// `..` that climbs out, an absolute symlink and a symlink that leads outside,
// and does it on the same bind-mounted tree the cell sees, race-free.

const (
	sysOpenat2     = 437
	resolveBeneath = 0x08
	resolveNoMagic = 0x02
	oPath          = 0x200000
)

type openHow struct{ flags, mode, resolve uint64 }

var errEscape = errors.New("path escapes the workspace")

type workspace struct {
	root string
	fd   int
}

func openWorkspace(root string) (*workspace, error) {
	fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("workspace: %w", err)
	}
	return &workspace{root: root, fd: fd}, nil
}

func (w *workspace) close() { syscall.Close(w.fd) }

// rel turns a model-supplied path into one relative to the workspace. A `..`
// element is refused outright, whatever it would resolve to.
func (w *workspace) rel(p string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("bad path")
	}
	for _, e := range strings.Split(p, "/") {
		if e == ".." {
			return "", errEscape
		}
	}
	if filepath.IsAbs(p) {
		c := filepath.Clean(p)
		if c == w.root {
			return ".", nil
		}
		r, ok := strings.CutPrefix(c, w.root+"/")
		if !ok {
			return "", errEscape
		}
		return r, nil
	}
	return filepath.Clean(p), nil
}

func openat2(dirfd int, path string, flags int, mode uint32) (int, error) {
	return openat2r(dirfd, path, flags, mode, resolveBeneath|resolveNoMagic)
}

func openat2r(dirfd int, path string, flags int, mode uint32, resolve uint64) (int, error) {
	pp, err := syscall.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	how := openHow{flags: uint64(flags | syscall.O_CLOEXEC), mode: uint64(mode), resolve: resolve}
	for {
		fd, _, e := syscall.Syscall6(sysOpenat2, uintptr(dirfd), uintptr(unsafe.Pointer(pp)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
		switch e {
		case 0:
			return int(fd), nil
		case syscall.EINTR:
			continue
		case syscall.EXDEV, syscall.ELOOP:
			return -1, errEscape
		}
		return -1, e
	}
}

func pathErr(op, p string, err error) error {
	if errors.Is(err, errEscape) {
		return fmt.Errorf("%s %s: %w", op, p, err)
	}
	var e syscall.Errno
	if errors.As(err, &e) {
		return fmt.Errorf("%s %s: %s", op, p, strings.ToLower(e.Error()))
	}
	return fmt.Errorf("%s %s: %v", op, p, err)
}

// open opens the model's path p beneath the workspace.
func (w *workspace) open(p string, flags int, mode uint32) (*os.File, error) {
	r, err := w.rel(p)
	if err != nil {
		return nil, pathErr("open", p, err)
	}
	fd, err := openat2(w.fd, r, flags, mode)
	if err != nil {
		return nil, pathErr("open", p, err)
	}
	return os.NewFile(uintptr(fd), p), nil
}

// create opens p for writing, creating missing parent directories.
func (w *workspace) create(p string) (*os.File, error) {
	r, err := w.rel(p)
	if err != nil {
		return nil, pathErr("write", p, err)
	}
	if r == "." {
		return nil, fmt.Errorf("write %s: is a directory", p)
	}
	dir := filepath.Dir(r)
	cur := w.fd
	own := false
	if dir != "." {
		for _, c := range strings.Split(dir, "/") {
			fd, err := openat2(cur, c, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
			if err == syscall.ENOENT {
				if merr := syscall.Mkdirat(cur, c, 0o755); merr != nil && merr != syscall.EEXIST {
					if own {
						syscall.Close(cur)
					}
					return nil, pathErr("write", p, merr)
				}
				fd, err = openat2(cur, c, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
			}
			if own {
				syscall.Close(cur)
			}
			if err != nil {
				return nil, pathErr("write", p, err)
			}
			cur, own = fd, true
		}
	}
	fd, err := openat2(cur, filepath.Base(r), syscall.O_WRONLY|syscall.O_CREAT|syscall.O_TRUNC, 0o644)
	if own {
		syscall.Close(cur)
	}
	if err != nil {
		return nil, pathErr("write", p, err)
	}
	return os.NewFile(uintptr(fd), p), nil
}

// abs returns the absolute path of p inside the workspace after checking that
// it resolves beneath it (for handing to a command running in the cell).
func (w *workspace) abs(p string) (string, error) {
	r, err := w.rel(p)
	if err != nil {
		return "", pathErr("path", p, err)
	}
	fd, err := openat2(w.fd, r, oPath, 0)
	if err != nil {
		return "", pathErr("path", p, err)
	}
	syscall.Close(fd)
	if r == "." {
		return w.root, nil
	}
	return w.root + "/" + r, nil
}
