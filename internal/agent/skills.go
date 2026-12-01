// Copyright 2026, Dario Casalinuovo. All rights reserved.

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	maxProjectBytes = 32 << 10
	maxSkillBytes   = 64 << 10
)

// Skill is a named instruction file the model can load on demand.
type Skill struct {
	Name, Desc, Path string
	root             string // workspace root the file must stay in; "" for the user dir
}

// readCapped returns up to max bytes of the file and whether it was cut.
func readCapped(p string, max int) (string, bool, error) {
	// the daemon reads on the host: never follow a link the agent planted
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s: not a regular file", p)
	}
	b := make([]byte, max+1)
	n, _ := readFull(f, b)
	if n > max {
		return string(b[:max]), true, nil
	}
	return string(b[:n]), false, nil
}

func readFull(f *os.File, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := f.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// within reports whether dir resolves inside root.
func within(root, dir string) bool {
	r, err1 := filepath.EvalSymlinks(root)
	d, err2 := filepath.EvalSymlinks(dir)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(r, d)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// loadProjectInstructions reads JUNOCODE.md, else AGENTS.md, from the workspace root.
func loadProjectInstructions(ws string) (name, text string) {
	for _, n := range []string{"JUNOCODE.md", "AGENTS.md"} {
		s, cut, err := readCapped(filepath.Join(ws, n), maxProjectBytes)
		if err != nil {
			continue
		}
		if cut {
			s += "\n[truncated at 32 KiB]"
		}
		return n, s
	}
	return "", ""
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return strings.TrimSpace(strings.TrimLeft(l, "#"))
		}
	}
	return ""
}

func skillDirs(ws string) []string {
	dirs := []string{filepath.Join(ws, ".junocode", "skills")}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		if h, err := os.UserHomeDir(); err == nil {
			cfg = filepath.Join(h, ".config")
		}
	}
	if cfg != "" {
		dirs = append(dirs, filepath.Join(cfg, "junocode", "skills"))
	}
	return dirs
}

// loadSkills lists *.md files in the skill dirs; earlier dirs win on a name clash.
func loadSkills(ws string) []Skill {
	seen := map[string]bool{}
	var out []Skill
	for i, d := range skillDirs(ws) {
		root := ""
		if i == 0 {
			if root = ws; !within(ws, d) {
				continue
			}
		}
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || !strings.HasSuffix(n, ".md") {
				continue
			}
			name := strings.TrimSuffix(n, ".md")
			if seen[name] {
				continue
			}
			p := filepath.Join(d, n)
			s, _, err := readCapped(p, 4096)
			if err != nil {
				continue
			}
			seen[name] = true
			out = append(out, Skill{Name: name, Desc: firstLine(s), Path: p, root: root})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// buildPrompt is the system prompt with project instructions and the skill list.
func buildPrompt(base, projName, proj string, skills []Skill) string {
	p := base
	if proj != "" {
		p += "\n\n# Project instructions\n(from " + projName + ")\n" + proj
	}
	if len(skills) > 0 {
		p += "\n\n# Skills\nLoad one with the skill tool when it applies.\n"
		for _, s := range skills {
			p += "- " + s.Name + ": " + s.Desc + "\n"
		}
	}
	return p
}

// Skills lists the loaded skills.
func (a *Agent) Skills() []Skill { return a.skills }

// ProjectInstructions names the instruction file that was loaded, if any.
func (a *Agent) ProjectInstructions() string { return a.projName }

func (a *Agent) skillText(name string) (string, error) {
	var names []string
	for _, s := range a.skills {
		if s.Name == name {
			if s.root != "" && !within(s.root, filepath.Dir(s.Path)) {
				return "", fmt.Errorf("skill %q moved outside the workspace", name)
			}
			t, cut, err := readCapped(s.Path, maxSkillBytes)
			if err != nil {
				return "", err
			}
			if cut {
				t += "\n[truncated at 64 KiB]"
			}
			return t, nil
		}
		names = append(names, s.Name)
	}
	return "", fmt.Errorf("unknown skill %q; available: %s", name, strings.Join(names, ", "))
}

// maxNotesBytes caps the workspace notes file carried in the system prompt.
const maxNotesBytes = 8 << 10

// loadNotes returns the system-prompt section for the workspace notes file
// .junocode/notes.md, which the agent keeps across sessions with write/edit.
// TODO: when the file exists, return "Workspace notes (.junocode/notes.md;
// keep it short and current with write/edit):\n" + its text, capped at
// maxNotesBytes with "\n[truncated at 8 KiB]". When it is missing, return
// "No workspace notes yet: create .junocode/notes.md with write to keep
// facts for later sessions." Never an error.
func loadNotes(ws string) string {
	s, cut, err := readCapped(filepath.Join(ws, ".junocode", "notes.md"), maxNotesBytes)
	if err != nil {
		return "No workspace notes yet: create .junocode/notes.md with write to keep facts for later sessions."
	}
	if cut {
		s += "\n[truncated at 8 KiB]"
	}
	return "Workspace notes (.junocode/notes.md; keep it short and current with write/edit):\n" + s
}
