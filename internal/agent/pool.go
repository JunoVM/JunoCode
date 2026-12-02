// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// SlotStatus is what a pool reports about one slot's cell.
type SlotStatus struct {
	State string // running, stopped
	Disk  string // bytes used by the slot's layer, as the cell reports it
	Exit  int    // exit status of an exited cell, -1 when unknown
}

// Pool is a fixed set of named long-running child cells (s1..sN) whose
// workspace is a copy-on-write view of the real one. Cells are created on
// first Exec.
type Pool interface {
	Size() int
	// Exec runs argv in the slot, creating its cell first when create is set.
	Exec(ctx context.Context, slot string, create bool, argv []string, out *os.File) (int, error)
	Status(ctx context.Context, slot string) (SlotStatus, error)
	// Stop ends the slot's processes but keeps its layer.
	Stop(ctx context.Context, slot string) error
	// Reset removes the slot's cell and drops its layer; absent is fine.
	Reset(ctx context.Context, slot string) error
	// Upper locates the slot's writable layer on the host.
	Upper(ctx context.Context, slot string) (Layer, error)
}

// Layer is a slot's overlay upper directory, untrusted. Whiteout tells a
// deletion marker from a file; nil means an overlay whiteout (char device 0:0).
type Layer struct {
	Dir      string
	Whiteout func(path string, fi os.FileInfo) bool
}

// SlotDeadError is what a Pool returns from Exec when the slot's cell is gone
// or not running; Exit is its exit status when known, else -1.
type SlotDeadError struct {
	Slot   string
	Exit   int
	Detail string
}

func (e *SlotDeadError) Error() string {
	x := "exit unknown"
	if e.Exit >= 0 {
		x = fmt.Sprint("exit ", e.Exit)
	}
	s := fmt.Sprintf("slot %s died (%s): its cell is not running; changes made so far are kept in the slot layer (cell_diff), cell_reset drops them and frees the slot", e.Slot, x)
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

type slotState struct {
	dead                string
	live, busy, stopped bool
	last                string
	created             time.Time
}

func slotName(i int) string { return "s" + strconv.Itoa(i+1) }

// slotIndex parses "s3" or "3".
func (a *Agent) slotIndex(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "s"))
	if err != nil || n < 1 || n > len(a.slots) {
		return 0, fmt.Errorf("no such slot %q: slot quota is %d (s1..s%d)", s, len(a.slots), len(a.slots))
	}
	return n - 1, nil
}

func (a *Agent) liveLocked() int {
	n := 0
	for _, s := range a.slots {
		if s.live {
			n++
		}
	}
	return n
}

func (a *Agent) usage() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return fmt.Sprintf("slots: %d/%d used", a.liveLocked(), len(a.slots))
}

// withUsage ends a cell_* result (or error) with the slot usage line.
func (a *Agent) withUsage(out string, err error) (string, error) {
	u := a.usage()
	if err != nil {
		return out, fmt.Errorf("%v\n%s", err, u)
	}
	return strings.TrimRight(out, "\n") + "\n" + u, nil
}

// claim picks and marks a slot for a command. Named: it must be idle and not
// stopped. Omitted: the first unused slot, else the first idle live one.
// fresh limits the choice to slots that have no cell yet.
func (a *Agent) claim(name string, fresh bool) (i int, create bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.slots) == 0 {
		return 0, false, fmt.Errorf("cell slots are not available")
	}
	if name != "" {
		if i, err = a.slotIndex(name); err != nil {
			return 0, false, err
		}
		s := &a.slots[i]
		if s.busy {
			return 0, false, fmt.Errorf("slot %s is busy", slotName(i))
		}
		if s.stopped {
			return 0, false, fmt.Errorf("slot %s is stopped: cell_reset it first", slotName(i))
		}
		if s.dead != "" {
			return 0, false, fmt.Errorf("%s; cell_reset it first", s.dead)
		}
		if fresh && s.live {
			return 0, false, fmt.Errorf("slot %s is in use", slotName(i))
		}
		s.busy, create = true, !s.live
		if create {
			s.created = time.Now()
		}
		s.live = true
		return i, create, nil
	}
	pick := func(want func(s *slotState) bool) bool {
		for j := range a.slots {
			if want(&a.slots[j]) {
				i, create = j, !a.slots[j].live
				a.slots[j].busy, a.slots[j].live = true, true
				if create {
					a.slots[j].created = time.Now()
				}
				return true
			}
		}
		return false
	}
	if pick(func(s *slotState) bool { return !s.live }) {
		return i, create, nil
	}
	if !fresh && pick(func(s *slotState) bool { return s.live && !s.busy && !s.stopped && s.dead == "" }) {
		return i, create, nil
	}
	return 0, false, fmt.Errorf("slot quota used up: all %d slots are busy or stopped", len(a.slots))
}

// markDead records that slot i's cell died, when err says so.
func (a *Agent) markDead(i int, err error) bool {
	var d *SlotDeadError
	if !errors.As(err, &d) {
		return false
	}
	a.mu.Lock()
	a.slots[i].dead = d.Error()
	a.mu.Unlock()
	return true
}

func (a *Agent) release(i int, last string, drop bool) {
	a.mu.Lock()
	s := &a.slots[i]
	s.busy = false
	if drop {
		*s = slotState{}
	} else if last != "" {
		s.last = last
	}
	a.mu.Unlock()
}

// slotExec runs one command in a claimed slot.
func (a *Agent) slotExec(ctx context.Context, name string, fresh bool, r *runArgs, argv []string, oneShot bool) (string, error) {
	i, create, err := a.claim(name, fresh)
	if err != nil {
		return "", err
	}
	slot := slotName(i)
	out, err := a.runIn(ctx, argv, r.MaxOutput, r.Timeout, func(c context.Context, av []string, o *os.File) (int, error) {
		return a.cfg.Pool.Exec(c, slot, create, av, o)
	})
	last := "error"
	if err == nil {
		last = "ok"
		if f := strings.SplitN(out, "\n", 2)[0]; strings.HasPrefix(f, "exit: ") {
			last = strings.TrimPrefix(f, "exit: ")
		}
	}
	dead := a.markDead(i, err)
	// a cell that failed to start is not a live slot
	drop := oneShot || (create && err != nil && !dead)
	if dead && oneShot {
		drop = true
	}
	if drop {
		rctx, cancel := context.WithTimeout(context.Background(), timeDur(15))
		a.cfg.Pool.Reset(rctx, slot)
		cancel()
	}
	a.release(i, last, drop)
	if err != nil {
		if dead {
			return a.withUsage(out, err)
		}
		return a.withUsage(out, fmt.Errorf("%s: %v", slot, err))
	}
	return a.withUsage(slot+" "+out, nil)
}

func (a *Agent) cellList(ctx context.Context) (string, error) {
	a.mu.Lock()
	snap := append([]slotState(nil), a.slots...)
	a.mu.Unlock()
	var b strings.Builder
	for i, s := range snap {
		n := slotName(i)
		if !s.live {
			fmt.Fprintf(&b, "%s free\n", n)
			continue
		}
		st, err := a.cfg.Pool.Status(ctx, n)
		state, disk := st.State, st.Disk
		if err != nil {
			state, disk = "unknown", "?"
		}
		if s.dead != "" {
			state = "dead"
		}
		if s.busy {
			state += " (busy)"
		}
		last := s.last
		if last == "" {
			last = "-"
		}
		fmt.Fprintf(&b, "%s %s disk=%s last exit=%s\n", n, state, disk, last)
	}
	return a.withUsage(b.String(), nil)
}

func (a *Agent) cellDrop(ctx context.Context, name string, reset bool) (string, error) {
	a.mu.Lock()
	i, err := a.slotIndex(name)
	if err == nil && !a.slots[i].live {
		err = fmt.Errorf("slot %s is free", slotName(i))
	}
	a.mu.Unlock()
	if err != nil {
		return a.withUsage("", err)
	}
	slot := slotName(i)
	if reset {
		err = a.cfg.Pool.Reset(ctx, slot)
	} else {
		err = a.cfg.Pool.Stop(ctx, slot)
	}
	a.mu.Lock()
	if err == nil {
		if reset {
			a.slots[i] = slotState{}
		} else {
			a.slots[i].stopped, a.slots[i].busy = true, false
		}
	}
	a.mu.Unlock()
	if err != nil {
		return a.withUsage("", fmt.Errorf("%s: %v", slot, err))
	}
	if reset {
		return a.withUsage(slot+" reset: its changes are dropped", nil)
	}
	return a.withUsage(slot+" stopped: its layer is kept until cell_reset", nil)
}

// closePool removes every live slot (session end).
func (a *Agent) closePool() {
	if a.cfg.Pool == nil {
		return
	}
	a.mu.Lock()
	var names []string
	for i, s := range a.slots {
		if s.live {
			names = append(names, slotName(i))
		}
	}
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), timeDur(30))
	defer cancel()
	for _, n := range names {
		a.cfg.Pool.Reset(ctx, n)
	}
}

// Close stops the background jobs and removes the slot cells (session end).
func (a *Agent) Close() {
	if a.bgCancel != nil {
		a.bgCancel()
	}
	a.closePool()
}

// poolPrepare runs pool-base in the agent cell, on the real workspace.
func (a *Agent) poolPrepare(ctx context.Context) (string, error) {
	a.mu.Lock()
	n := a.liveLocked()
	a.mu.Unlock()
	if n > 0 {
		return "", fmt.Errorf("%d slot(s) exist: cell_reset them first, they would not see the new result", n)
	}
	r := runArgs{Command: a.cfg.PoolBase, Timeout: maxTimeout}
	argv, _, err := r.cmdline()
	if err != nil {
		return "", err
	}
	return a.runIn(ctx, argv, r.MaxOutput, r.Timeout, func(c context.Context, av []string, o *os.File) (int, error) {
		return a.cfg.SB.Exec(c, av, o)
	})
}
