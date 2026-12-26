// Copyright 2026, Dario Casalinuovo. All rights reserved.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package nexusns is the Go side of the nexus port-namespace ioctls
// (NEXUS_NS_CREATE, _JOIN, _TEAM_INFO) on /dev/nexus.
package nexusns

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	nexusMagic = 0x6e // 'n'
	iocRead    = 2
	iocWrite   = 1
)

func ioc(dir, nr, size uintptr) uintptr {
	return dir<<30 | size<<16 | nexusMagic<<8 | nr
}

type createReq struct {
	ID     uint32
	Parent uint32
	Key    uint64
	Ret    int32
	_      uint32
}

type joinReq struct {
	ID  uint32
	_   uint32
	Key uint64
	Ret int32
	_   uint32
}

type infoReq struct {
	ID       int32
	UID      uint32
	GID      uint32
	NSID     uint32
	Elevated int32
	Parent   uint32
	Depth    uint32
	Ret      int32
}

// Info is a team's kernel-stamped identity.
type Info struct {
	UID, GID, NS uint32
	Elevated     bool
	Parent       uint32
	Depth        uint32
}

var (
	// ErrQuota: the per-uid or per-parent namespace quota is exhausted.
	ErrQuota = errors.New("nexus: namespace quota exhausted")
	// ErrTooDeep: the caller's namespace is already at the nesting limit.
	ErrTooDeep = errors.New("nexus: namespace nesting too deep")
)

// Dev is an open /dev/nexus.
type Dev struct{ f *os.File }

// Open opens /dev/nexus.
func Open() (*Dev, error) {
	f, err := os.OpenFile("/dev/nexus", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	return &Dev{f}, nil
}

// Close closes the device.
func (d *Dev) Close() error { return d.f.Close() }

func (d *Dev) ioctl(req uintptr, p unsafe.Pointer) error {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, d.f.Fd(), req, uintptr(p))
	if e != 0 {
		return e
	}
	return nil
}

func status(op string, ret int32) error {
	switch ret {
	case 0:
		return nil
	case -int32(syscall.EDQUOT):
		return ErrQuota
	case -int32(syscall.ELOOP):
		return ErrTooDeep
	}
	return fmt.Errorf("nexus %s: status %#x", op, uint32(ret))
}

// Create mints a keyed namespace as a child of the caller's own; parent is
// that namespace. The kernel refuses unless nexus_ns_enforce is set.
func (d *Dev) Create() (id, parent uint32, key uint64, err error) {
	var r createReq
	if err = d.ioctl(ioc(iocRead|iocWrite, 55, unsafe.Sizeof(r)), unsafe.Pointer(&r)); err != nil {
		return 0, 0, 0, err
	}
	if err = status("ns create", r.Ret); err != nil {
		return 0, 0, 0, err
	}
	return r.ID, r.Parent, r.Key, nil
}

// Join moves the calling team into namespace id.
func (d *Dev) Join(id uint32, key uint64) error {
	r := joinReq{ID: id, Key: key}
	if err := d.ioctl(ioc(iocWrite, 56, unsafe.Sizeof(r)), unsafe.Pointer(&r)); err != nil {
		return err
	}
	return status("ns join", r.Ret)
}

// TeamInfo reports the team (thread-group) id, its parent namespace and
// nesting depth.
func (d *Dev) TeamInfo(team int32) (Info, error) {
	r := infoReq{ID: team}
	if err := d.ioctl(ioc(iocRead|iocWrite, 58, unsafe.Sizeof(r)), unsafe.Pointer(&r)); err != nil {
		return Info{}, err
	}
	if err := status("team info", r.Ret); err != nil {
		return Info{}, err
	}
	return Info{r.UID, r.GID, r.NSID, r.Elevated != 0, r.Parent, r.Depth}, nil
}
