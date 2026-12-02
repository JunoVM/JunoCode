// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package shell

// RC is the bash rc file mounted read-only into the cell. It marks prompts
// with OSC 133 (A prompt start, B input start, C command start, D end with
// status) and reports the directory with OSC 7. Ctrl-X Ctrl-J redraws the
// prompt line; the daemon uses it after printing a reply.
const RC = `# Copyright 2026, Dario Casalinuovo.
# SPDX-License-Identifier: LGPL-2.1-or-later
__jc_pc() {
	local rc=$? p=${PWD//%/%25}
	p=${p// /%20}
	printf '\e]133;D;%d\a\e]7;file://%s%s\a' "$rc" "$HOSTNAME" "$p"
	return $rc
}
PROMPT_COMMAND=__jc_pc
PS0=$'\e]133;C\a'
PS1='\[\e]133;A\a\]\w \$ \[\e]133;B\a\]'
bind '"\C-x\C-j": redraw-current-line'
alias ls='ls --color=auto'
`

// RedrawKeys is what the daemon types to make readline redraw its line.
const RedrawKeys = "\x18\x0a"
