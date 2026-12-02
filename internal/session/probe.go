// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package session

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

// checkCellIDMap refuses cell-idmap = full when juno's probe reports no
// subuid range for the user; it runs when an agent session's cell starts.
func checkCellIDMap(ctx context.Context, cfg store.Config) error {
	if cfg.CellIDMap != "full" {
		return nil
	}
	bin := cfg.JunoBin
	if bin == "" {
		bin = os.Getenv("JUNO_BIN")
	}
	if bin == "" {
		bin = "juno"
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "probe").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		if msg == "" {
			msg = err.Error()
		}
		return &proto.Error{Code: proto.ErrInvalid, Msg: "cell-idmap = full: " + bin + " probe: " + msg}
	}
	line := idmapProbeLine(out)
	if !strings.HasPrefix(line, "multi-id maps (idmap = full): available") {
		if line == "" {
			line = "juno probe reports no multi-id maps line"
		}
		return &proto.Error{Code: proto.ErrInvalid, Msg: "cell-idmap = full: " + line}
	}
	return nil
}

// idmapProbeLine is juno probe's multi-id line, trimmed; empty when the
// probe says nothing about idmap = full.
func idmapProbeLine(out []byte) string {
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "multi-id maps (idmap = full):") {
			return strings.TrimSpace(l)
		}
	}
	return ""
}
