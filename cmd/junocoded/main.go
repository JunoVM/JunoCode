// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

// Command junocoded is the per-user agent daemon (the client is junocode).
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/JunoVM/junocode/internal/daemon"
	"github.com/JunoVM/junocode/internal/store"
	"github.com/JunoVM/junocode/internal/web"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "__fetch" || os.Args[1] == "__req") {
		os.Exit(web.Main(os.Args[1:]))
	}
	cfgPath := flag.String("config", "", "config file (default $XDG_CONFIG_HOME/junocode/config)")
	auto := flag.Bool("autostart", false, "started on demand by a client: exit after daemon-idle-exit minutes unused")
	var lim [3]int64
	flag.Int64Var(&lim[0], "cell-mem", 0, "cap every cell at this many bytes of memory (overrides cell-mem)")
	flag.Int64Var(&lim[1], "cell-disk-max", 0, "cap every cell's disk layer in bytes (overrides cell-disk-max)")
	flag.Int64Var(&lim[2], "cell-pids", 0, "cap every cell's pids (overrides cell-pids)")
	flag.Parse()
	if err := run(*cfgPath, *auto, lim); err != nil {
		fmt.Fprintln(os.Stderr, "junocoded:", err)
		os.Exit(1)
	}
}

func run(cfgPath string, auto bool, lim [3]int64) error {
	dirs, err := store.DefaultDirs()
	if err != nil {
		return err
	}
	if cfgPath == "" {
		if dirs.Config == "" {
			return fmt.Errorf("no config directory (set XDG_CONFIG_HOME or HOME)")
		}
		cfgPath = filepath.Join(dirs.Config, "config")
	}
	cfg, err := store.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	cfg.SetCellLimits(lim[0], lim[1], lim[2])
	srv, err := daemon.New(dirs, cfg)
	if err != nil {
		return err
	}
	srv.SessionIdleStop = cfg.SessionIdleStop
	if auto {
		srv.IdleExit = time.Duration(cfg.DaemonIdleExit) * time.Minute
	}
	if err := srv.Listen(); err != nil {
		return err
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		srv.Close()
	}()
	err = srv.Serve()
	// Close waits for the session and route cells to be removed: leaving
	// Serve without it would let the process exit under a Close that is
	// still running (idle-exit, shutdown op, a signal).
	srv.Close()
	return err
}
