// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

func TestSecondDaemonRefused(t *testing.T) {
	_, dirs := startServer(t, store.DefaultConfig())
	s2, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Listen(); err == nil {
		t.Fatal("second daemon for the same dir started")
	}
}

func TestLockSurvivesStaleSocket(t *testing.T) {
	s, dirs := startServer(t, store.DefaultConfig())
	s.Crash()
	s2, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Listen(); err != nil {
		t.Fatal(err)
	}
	s2.Close()
}

func TestHelloBuildAndShutdown(t *testing.T) {
	dirs := isolate(t)
	s, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	s.Build = "abc"
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(s.Close)
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Build != "abc" {
		t.Fatalf("build %q", c.Build)
	}
	if _, _, err := c.Call(proto.Request{Op: "daemon.shutdown"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if _, err := proto.Dial(dirs.Socket()); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("daemon still answers after shutdown")
}

func TestShutdownRefusedWithSession(t *testing.T) {
	_, dirs := startServer(t, store.DefaultConfig())
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, _, err := c.Call(proto.Request{Op: "session.create", Kind: "agent", Cwd: "/"}); err != nil {
		t.Skip("cannot create a session here:", err)
	}
	_, _, err = c.Call(proto.Request{Op: "daemon.shutdown"})
	if pe, ok := err.(*proto.Error); !ok || pe.Code != proto.ErrBusy {
		t.Fatalf("want EBUSY, got %v", err)
	}
}

func TestIdleExit(t *testing.T) {
	dirs := isolate(t)
	s, err := New(dirs, store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	s.IdleExit = 150 * time.Millisecond
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { s.Serve(); close(done) }()
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("exited with a client connected")
	default:
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("no idle exit")
	}
}
