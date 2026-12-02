// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package shell

// Escape is the front-end's prefix key, Ctrl-].
const Escape = 0x1d

// Action is a front-end command.
type Action int

const (
	ActDetach Action = iota + 1 // Ctrl-] d
	ActChat                     // Ctrl-] ?
)

// KeyFilter strips the front-end commands from the keyboard stream. Ctrl-]
// Ctrl-] sends one Ctrl-]; Ctrl-] and any other key sends both.
type KeyFilter struct{ pending bool }

// Filter returns the bytes to forward and the commands found. After a detach
// the rest of the chunk is dropped.
func (f *KeyFilter) Filter(p []byte) ([]byte, []Action) {
	var out []byte
	var acts []Action
	for _, b := range p {
		if f.pending {
			f.pending = false
			switch b {
			case 'd':
				return out, append(acts, ActDetach)
			case '?':
				acts = append(acts, ActChat)
			case Escape:
				out = append(out, Escape)
			default:
				out = append(out, Escape, b)
			}
			continue
		}
		if b == Escape {
			f.pending = true
			continue
		}
		out = append(out, b)
	}
	return out, acts
}
