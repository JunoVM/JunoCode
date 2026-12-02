// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// barInfo is what the status bar shows.
type barInfo struct {
	Model            string
	Dir, Branch      string
	Prompt, Window   int // last prompt tokens, context window
	Elides, Compacts int // old tool results elided, history compactions
	Stalls           int // streams resent after a stall or cut
	Cells, MaxCells  int
	Spent            int     // session tokens, subagents included
	Cost             float64 // session cost in dollars, 0 when unknown
	Approve          string  // class of the pending approval, if any
	Auto             string  // auto mode, "off" when empty
}

// ctxMeter is a ten-cell meter for a context percentage.
func ctxMeter(pct int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := pct / 10
	return strings.Repeat("▮", filled) + strings.Repeat("▯", 10-filled)
}

// barText renders the bar content truncated to width (runes).
func barText(b barInfo, width int) string {
	p := []string{}
	if b.Model != "" {
		p = append(p, b.Model)
	}
	d := filepath.Base(b.Dir)
	if b.Branch != "" {
		d += " (" + b.Branch + ")"
	}
	p = append(p, d)
	if b.Window > 0 {
		pct := b.Prompt * 100 / b.Window
		if width > 0 && width < 60 {
			if b.Elides > 0 || b.Compacts > 0 || b.Stalls > 0 {
				s := fmt.Sprintf("e%d·c%d", b.Elides, b.Compacts)
				if b.Stalls > 0 {
					s += fmt.Sprintf("·s%d", b.Stalls)
				}
				p = append(p, fmt.Sprintf("ctx %d%% %s", pct, s))
			} else {
				p = append(p, fmt.Sprintf("ctx %d%%", pct))
			}
		} else {
			p = append(p, fmt.Sprintf("ctx %s %d%%", ctxMeter(pct), pct))
			if b.Elides > 0 || b.Compacts > 0 || b.Stalls > 0 {
				s := fmt.Sprintf("e%d·c%d", b.Elides, b.Compacts)
				if b.Stalls > 0 {
					s += fmt.Sprintf("·s%d", b.Stalls)
				}
				p = append(p, s)
			}
		}
	}
	if b.MaxCells > 0 {
		p = append(p, fmt.Sprintf("slots %d/%d", b.Cells, b.MaxCells))
	}
	if b.Spent > 0 {
		p = append(p, kfmt(b.Spent)+" tok")
	}
	if b.Cost > 0 {
		p = append(p, fmt.Sprintf("$%.2f", b.Cost))
	}
	if b.Approve != "" {
		p = append(p, "approve? y/n/a")
	}
	auto := b.Auto
	if auto == "" {
		auto = "off"
	}
	p = append(p, "auto "+auto)
	p = append(p, ":help")
	r := []rune(strings.Join(p, " · "))
	if width > 0 && len(r) > width {
		r = r[:width]
	}
	return string(r)
}

// gitBranch reads .git/HEAD of dir; a detached head yields the short hash.
func gitBranch(dir string) string {
	for ; ; dir = filepath.Dir(dir) {
		if b, err := os.ReadFile(filepath.Join(dir, ".git", "HEAD")); err == nil {
			s := strings.TrimSpace(string(b))
			if r, ok := strings.CutPrefix(s, "ref: refs/heads/"); ok {
				return r
			}
			if len(s) > 7 {
				s = s[:7]
			}
			return s
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

func termSize() (rows, cols int) {
	var ws [4]uint16
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, 1, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if e != 0 {
		return 0, 0
	}
	return int(ws[0]), int(ws[1])
}

// drawBar paints the bar on the last row. The scroll region (rows above
// the bar) is set on the first call and after a resize only: setting it
// homes the cursor, and a cursor left on the bar row would never scroll.
func (u *ui) drawBar() {
	if !u.tty {
		return
	}
	rows, cols := termSize()
	if rows < 3 {
		return
	}
	if rows != u.barRows {
		// reserve the last row: scroll once, step back up, then fence it off
		u.w(fmt.Sprintf("\n\x1b[A\x1b7\x1b[1;%dr\x1b8", rows-1))
		u.barRows = rows
	}
	u.w(fmt.Sprintf("\x1b7\x1b[%d;1H\x1b[2K%s%s%s\x1b8", rows, dim, barText(u.bar, cols), reset))
}

// endBar restores the full scroll region and clears the bar row.
func (u *ui) endBar() {
	if !u.tty {
		return
	}
	if rows, _ := termSize(); rows >= 3 {
		u.w(fmt.Sprintf("\x1b7\x1b[r\x1b[%d;1H\x1b[2K\x1b8", rows))
		u.barRows = 0
	}
}
