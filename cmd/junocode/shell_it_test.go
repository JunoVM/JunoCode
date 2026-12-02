// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

// End to end: the real junocode binary on a pty against an in-process
// daemon and a real cell. JUNOCODE_IT=1, JUNO_BIN needed (make test-it).

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/JunoVM/junocode/internal/daemon"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

type ptyTerm struct {
	m   *os.File
	mu  sync.Mutex
	buf []byte
}

func openPty(t *testing.T) (*ptyTerm, *os.File) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var unlock int32
	var n uint32
	syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock)))
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		t.Fatal(e)
	}
	ws := struct{ r, c, x, y uint16 }{30, 100, 0, 0}
	syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	s, err := os.OpenFile("/dev/pts/"+itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := &ptyTerm{m: m}
	go func() {
		b := make([]byte, 4096)
		for {
			k, err := m.Read(b)
			p.mu.Lock()
			p.buf = append(p.buf, b[:k]...)
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return p, s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func (p *ptyTerm) has(sub string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Contains(string(p.buf), sub)
}

func (p *ptyTerm) wait(t *testing.T, sub string) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if p.has(sub) {
			return
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	t.Fatalf("timeout waiting for %q; got %q", sub, p.buf)
}

func (p *ptyTerm) reset() {
	p.mu.Lock()
	p.buf = nil
	p.mu.Unlock()
}

func startShell(t *testing.T, bin string, p *ptyTerm, slave *os.File, args ...string) *exec.Cmd {
	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	cmd.Env = append(os.Environ(), "TERM=xterm", "JUNOCODE_NO_AUTOSTART=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func waitExit(t *testing.T, cmd *exec.Cmd) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("junocode did not exit")
	}
}

func TestITFrontEnd(t *testing.T) {
	if os.Getenv("JUNOCODE_IT") != "1" {
		t.Skip("set JUNOCODE_IT=1")
	}
	base := os.TempDir()
	if len(base) > 24 {
		base = "/tmp"
	}
	d, _ := os.MkdirTemp(base, "jc")
	defer os.RemoveAll(d)
	for k, v := range map[string]string{"XDG_RUNTIME_DIR": "xr", "XDG_DATA_HOME": "xd", "XDG_CONFIG_HOME": "xc",
		"JUNO_RUNTIME_DIR": "jr", "JUNO_DATA_DIR": "jd", "TMPDIR": "tmp"} {
		os.MkdirAll(filepath.Join(d, v), 0o700)
		t.Setenv(k, filepath.Join(d, v))
	}
	dirs, _ := store.DefaultDirs()
	os.MkdirAll(dirs.Data, 0o700)
	script := filepath.Join(dirs.Data, "mock.json")
	os.WriteFile(script, []byte(`{"responses":[{"match":"list","text":"here","command":"echo PROP''OSED_RUN"},{"echo":true}]}`), 0o600)
	cfg := store.DefaultConfig()
	cfg.MemFallback = "rlimit" // hosts without a delegated cgroup
	cfg.Provider = "mock:" + script
	srv, err := daemon.New(dirs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	defer srv.Close()

	bin := filepath.Join(d, "junocode")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	work := filepath.Join(d, "w")
	os.MkdirAll(work, 0o700)

	p, slave := openPty(t)
	cmd := startShell(t, bin, p, slave, "shell", "-C", work)
	p.wait(t, "# ")
	p.m.Write([]byte("echo HI''YO\r"))
	p.wait(t, "HIYO\r\n")
	// Ctrl-] Ctrl-] is a literal Ctrl-], other prefixed keys pass both
	p.m.Write([]byte{0x1d, 0x1d, 0x03}) // bash gets Ctrl-] and Ctrl-C
	// detach
	p.m.Write([]byte{0x1d, 'd'})
	waitExit(t, cmd)
	slave.Close()

	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	r, _, _ := c.Call(proto.Request{Op: "session.list"})
	if len(r.Sessions) != 1 || r.Sessions[0].State != "running" || r.Sessions[0].Attached {
		t.Fatalf("%+v", r.Sessions)
	}
	id := r.Sessions[0].ID

	// reattach; the earlier output is replayed
	p2, slave2 := openPty(t)
	cmd2 := startShell(t, bin, p2, slave2, "attach", id[:4])
	p2.wait(t, "HIYO")
	p2.reset()
	p2.m.Write([]byte("?please list files\r"))
	p2.wait(t, "here")
	p2.wait(t, "echo PROP''OSED_RUN")
	time.Sleep(500 * time.Millisecond)
	if p2.has("PROPOSED_RUN") {
		t.Fatal("proposal ran")
	}
	p2.m.Write([]byte("\x03")) // discard the line: bash draws a fresh prompt
	p2.wait(t, "^C")
	time.Sleep(300 * time.Millisecond)
	// chat mode through Ctrl-] ?
	p2.reset()
	p2.m.Write([]byte{0x1d, '?'})
	p2.wait(t, "chat mode on")
	p2.m.Write([]byte("just words\r"))
	p2.wait(t, "question: just words")
	p2.m.Write([]byte{0x1d, '?'})
	p2.wait(t, "chat mode off")
	p2.m.Write([]byte{0x1d, 'd'})
	waitExit(t, cmd2)
	slave2.Close()
	p.m.Close()
	p2.m.Close()

	if _, _, err := c.Call(proto.Request{Op: "session.kill", Session: id}); err != nil {
		t.Fatal(err)
	}
}
