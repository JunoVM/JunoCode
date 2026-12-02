// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agenttest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/JunoVM/junocode/internal/agent"
)

// Pool is a slot pool on the host: each slot is a copy of Dir made on first
// use. It isolates nothing.
type Pool struct {
	Dir string
	N   int

	mu    sync.Mutex
	root  string
	Dead  map[string]int // slots whose cell died: Exec fails like a gone cell
	Calls []string       // "create sN", "reset sN", "stop sN" in order
}

func (p *Pool) Size() int { return p.N }

func (p *Pool) path(slot string) string { return filepath.Join(p.root, slot) }

// Kill makes slot's cell die with exit code.
func (p *Pool) Kill(slot string, code int) {
	p.mu.Lock()
	if p.Dead == nil {
		p.Dead = map[string]int{}
	}
	p.Dead[slot] = code
	p.mu.Unlock()
}

func (p *Pool) Exec(ctx context.Context, slot string, create bool, argv []string, out *os.File) (int, error) {
	p.mu.Lock()
	if c, ok := p.Dead[slot]; ok && !create {
		p.mu.Unlock()
		return 0, &agent.SlotDeadError{Slot: slot, Exit: c}
	}
	if p.root == "" {
		p.root, _ = os.MkdirTemp("", "pool")
	}
	if create {
		p.Calls = append(p.Calls, "create "+slot)
		if err := exec.Command("cp", "-a", p.Dir, p.path(slot)).Run(); err != nil {
			p.mu.Unlock()
			return 0, err
		}
		if err := exec.Command("cp", "-a", p.Dir, p.path(slot)+".base").Run(); err != nil {
			p.mu.Unlock()
			return 0, err
		}
	}
	p.mu.Unlock()
	return Local{Dir: p.path(slot)}.Exec(ctx, argv, out)
}

func (p *Pool) Status(ctx context.Context, slot string) (agent.SlotStatus, error) {
	return agent.SlotStatus{State: "running", Disk: "0"}, nil
}

func (p *Pool) Stop(ctx context.Context, slot string) error {
	p.mu.Lock()
	p.Calls = append(p.Calls, "stop "+slot)
	p.mu.Unlock()
	return nil
}

func (p *Pool) Reset(ctx context.Context, slot string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.root == "" {
		return nil
	}
	p.Calls = append(p.Calls, "reset "+slot)
	delete(p.Dead, slot)
	os.RemoveAll(p.path(slot) + ".base")
	return os.RemoveAll(p.path(slot))
}

// whiteoutMark is the content of the regular file that stands for a deletion.
const whiteoutMark = "\x00WHITEOUT"

// Upper builds the slot's changes against Dir: differing and new files are
// copied, deleted ones become regular-file markers.
func (p *Pool) Upper(ctx context.Context, slot string) (agent.Layer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.root == "" {
		return agent.Layer{}, os.ErrNotExist
	}
	up := filepath.Join(p.root, slot+".upper")
	os.RemoveAll(up)
	cp, base := p.path(slot), p.path(slot)+".base"
	put := func(rel string, b []byte, m os.FileMode) {
		os.MkdirAll(filepath.Dir(filepath.Join(up, rel)), 0o755)
		os.WriteFile(filepath.Join(up, rel), b, m)
	}
	filepath.WalkDir(cp, func(f string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(cp, f)
		if err != nil || d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			os.MkdirAll(filepath.Dir(filepath.Join(up, rel)), 0o755)
			t, _ := os.Readlink(f)
			os.Symlink(t, filepath.Join(up, rel))
			return nil
		}
		nb, _ := os.ReadFile(f)
		ob, err := os.ReadFile(filepath.Join(base, rel))
		if err != nil || string(ob) != string(nb) {
			fi, _ := d.Info()
			put(rel, nb, fi.Mode().Perm())
		}
		return nil
	})
	filepath.WalkDir(base, func(f string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(base, f)
		if err != nil || d.IsDir() {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(cp, rel)); err != nil {
			put(rel, []byte(whiteoutMark), 0o644)
		}
		return nil
	})
	os.MkdirAll(up, 0o755)
	return agent.Layer{Dir: up, Whiteout: func(f string, fi os.FileInfo) bool {
		if !fi.Mode().IsRegular() || fi.Size() != int64(len(whiteoutMark)) {
			return false
		}
		b, _ := os.ReadFile(f)
		return string(b) == whiteoutMark
	}}, nil
}
