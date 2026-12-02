// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Package opencode holds the opencode integration: the seven command
// files, the guidance file and a starter config, embedded so
// `junocode integrate opencode` can install them without the source tree.
package opencode

import "embed"

// FS is the integration, ready to install.
//
//go:embed opencode.json junocode.md command/*.md
var FS embed.FS
