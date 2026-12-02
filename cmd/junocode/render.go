// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"fmt"
	"strings"
)

// color codes the renderer uses; dim and reset live with the ui.
const (
	greenS = "\x1b[32m"
	redS   = "\x1b[31m"
	cyanS  = "\x1b[36m"
	boldS  = "\x1b[1m"
)

// fold appends the count of hidden lines to a result's head: the first
// three lines are shown, the rest of the output is only counted.
func fold(head []string, lines int) []string {
	if lines > len(head) {
		return append(append([]string{}, head...),
			fmt.Sprintf("… %d more lines", lines-len(head)))
	}
	return head
}

// fmtDuration renders a millisecond duration the way the tool lines do.
func fmtDuration(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%dms", ms)
	case ms < 60000:
		return fmt.Sprintf("%d.%ds", ms/1000, (ms%1000)/100)
	default:
		return fmt.Sprintf("%dm%02ds", ms/60000, (ms%60000)/1000)
	}
}

// colorDiff colors a unified diff: file headers dim, hunks cyan, additions
// green, removals red. Without a tty the text comes back unchanged.
func colorDiff(d string, tty bool) string {
	if !tty {
		return d
	}
	lines := strings.Split(strings.TrimRight(d, "\n"), "\n")
	for i, ln := range lines {
		lines[i] = colorDiffLine(ln, true)
	}
	return strings.Join(lines, "\n")
}

func colorDiffLine(ln string, tty bool) string {
	if !tty {
		return ln
	}
	switch {
	case strings.HasPrefix(ln, "+++"), strings.HasPrefix(ln, "---"), strings.HasPrefix(ln, "diff "):
		return dim + ln + reset
	case strings.HasPrefix(ln, "@@"):
		return cyanS + ln + reset
	case strings.HasPrefix(ln, "+"):
		return greenS + ln + reset
	case strings.HasPrefix(ln, "-"):
		return redS + ln + reset
	}
	return ln
}

// md renders assistant text as it streams: fenced code blocks become a
// box (╭─ lang … │ lines … ╰─), headings are bold with the marks
// removed, "- "/"* " bullets become "• ". A line without its newline is
// held until it completes or Flush ends the turn.
type md struct {
	fence   bool
	lang    string
	partial string
}

// Feed renders whatever complete lines delta holds and keeps the tail.
// Without a tty the text is returned untouched.
func (m *md) Feed(delta string, tty bool) string {
	if !tty {
		return delta
	}
	m.partial += delta
	var out strings.Builder
	for {
		i := strings.IndexByte(m.partial, '\n')
		if i < 0 {
			break
		}
		line := m.partial[:i]
		m.partial = m.partial[i+1:]
		out.WriteString(m.render(line))
		out.WriteString("\n")
	}
	return out.String()
}

// Flush renders the held tail at the end of a turn.
func (m *md) Flush() string {
	if m.partial == "" {
		return ""
	}
	line := m.partial
	m.partial = ""
	return m.render(line)
}

// render formats one complete line.
func (m *md) render(line string) string {
	trim := strings.TrimSpace(line)
	if m.fence {
		if strings.HasPrefix(trim, "```") {
			m.fence = false
			return "╰─"
		}
		return "│ " + line
	}
	if strings.HasPrefix(trim, "```") {
		m.fence = true
		m.lang = strings.TrimSpace(strings.TrimPrefix(trim, "```"))
		return "╭─ " + m.lang
	}
	if h := headingLen(line); h > 0 {
		return boldS + line[h+1:] + reset
	}
	if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
		return "• " + line[2:]
	}
	return line
}

// headingLen is the length of the leading run of '#' (a heading marker of
// 1..6 followed by a space), 0 when the line is not a heading.
func headingLen(line string) int {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i >= 1 && i <= 6 && i < len(line) && line[i] == ' ' {
		return i
	}
	return 0
}
