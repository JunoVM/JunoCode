// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package hyper

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

var errOutside = errors.New("hyper: not a regular file inside the root")

// openIn opens p for reading only if it is a regular file whose real path is
// under root: the workspace is the agent's, so a symlink swapped in at any
// component must never make the host read a file outside it.
func openIn(root, p string) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, errOutside
	}
	real, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	rr, err2 := filepath.EvalSymlinks(root)
	if err != nil || err2 != nil || !strings.HasPrefix(real, rr+"/") {
		f.Close()
		return nil, errOutside
	}
	return f, nil
}

// readIn is openIn plus a read capped at max bytes.
func readIn(root, p string, max int64) ([]byte, error) {
	f, err := openIn(root, p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max+1))
}
