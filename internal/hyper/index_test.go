// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package hyper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	os.Chtimes(p, future, future) // force a visible mtime change
}

func opts(t *testing.T) Options {
	return Options{Root: t.TempDir(), State: t.TempDir()}
}

func TestIncremental(t *testing.T) {
	o := opts(t)
	write(t, o.Root, "a.txt", "alpha unique1")
	write(t, o.Root, "sub/b.txt", "beta unique2")
	write(t, o.Root, ".git/x", "hidden")
	write(t, o.Root, "bin/y", "hidden")
	write(t, o.Root, ".try1/z", "hidden")
	_, st, err := Update(o)
	if err != nil || st.Files != 2 || st.Added != 2 {
		t.Fatalf("first: %+v %v", st, err)
	}
	write(t, o.Root, "a.txt", "alpha changed")
	write(t, o.Root, "c.txt", "gamma")
	os.Remove(filepath.Join(o.Root, "sub/b.txt"))
	ix, st, _ := Update(o)
	if st.Added != 1 || st.Changed != 1 || st.Removed != 1 || st.Files != 2 {
		t.Fatalf("second: %+v", st)
	}
	if ix.Docs["file:a.txt"].Terms["changed"] == 0 || ix.Docs["file:sub/b.txt"] != nil {
		t.Fatal("content not refreshed")
	}
	_, st, _ = Update(o)
	if st.Added+st.Changed+st.Removed != 0 {
		t.Fatalf("idle update did work: %+v", st)
	}
}

const fixture = `{"ts":1,"kind":"created"}
{"ts":2,"kind":"user","text":"fix the frobnicate bug\nplease"}
{"ts":3,"kind":"assistant","text":"looking","tools":["read"]}
{"ts":4,"kind":"tool_call","id":"1","name":"read","args":{"filePath":"pkg/frob.go"}}
{"ts":5,"kind":"tool_result","id":"1","name":"read","ok":true,"summary":"smallresult","bytes":100}
{"ts":6,"kind":"tool_result","id":"2","name":"read","ok":true,"summary":"hugeresult","bytes":5000}
{"ts":7,"kind":"assistant","text":"done with it"}
{"ts":8,"kind":"turn_end","reason":"done","steps":2,"text":"fixed frobnicate"}
{"ts":9,"kind":"user","text":"second turn"}
{"ts":10,"kind":"assistant","text":"partial"}
`

func TestParseTurns(t *testing.T) {
	turns, n, err := ParseTurns(strings.NewReader(fixture))
	if err != nil || len(turns) != 1 {
		t.Fatalf("%v %v", turns, err)
	}
	u := turns[0]
	if u.User != "fix the frobnicate bug" || u.Final != "fixed frobnicate" ||
		len(u.Paths) != 1 || u.Paths[0] != "pkg/frob.go" {
		t.Fatalf("%+v", u)
	}
	if !strings.Contains(u.Text, "smallresult") || strings.Contains(u.Text, "hugeresult") || !strings.Contains(u.Text, "please") {
		t.Fatalf("text: %q", u.Text)
	}
	if want := int64(strings.Index(fixture, `{"ts":9`)); n != want {
		t.Fatalf("consumed %d want %d", n, want)
	}
}

func TestSessionsIncrementalAndGraph(t *testing.T) {
	o := opts(t)
	o.Sessions = t.TempDir()
	write(t, o.Root, "pkg/frob.go", "package pkg\n\nfunc Frobnicate() {}\n")
	write(t, o.Root, "other.txt", "unrelated text")
	sd := filepath.Join(o.Sessions, "s1")
	os.MkdirAll(sd, 0o755)
	os.WriteFile(filepath.Join(sd, "transcript.jsonl"), []byte(fixture), 0o600)
	ix, st, _ := Update(o)
	if st.Turns != 1 || ix.Sess["s1"].Seq != 1 {
		t.Fatalf("%+v %+v", st, ix.Sess)
	}
	// finish the open turn: only it is added
	f, _ := os.OpenFile(filepath.Join(sd, "transcript.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"ts":11,"kind":"turn_end","reason":"done","steps":1,"text":"second answer"}` + "\n")
	f.Close()
	ix, st, _ = Update(o)
	if st.Turns != 2 || ix.Docs["turn:s1/2"] == nil || ix.Docs["turn:s1/2"].Final != "second answer" {
		t.Fatalf("%+v", st)
	}
	ids, out := ix.graph()
	var ti, fi int
	for i, id := range ids {
		switch id {
		case "turn:s1/1":
			ti = i
		case "file:pkg/frob.go":
			fi = i
		}
	}
	if len(out[ti]) != 1 || out[ti][0] != fi {
		t.Fatalf("turn edge missing: %v", out[ti])
	}
	hits, _ := Search(o, "frobnicate", 8)
	if len(hits) < 2 {
		t.Fatalf("%v", hits)
	}
	r := Render(hits)
	if !strings.Contains(r, "file:pkg/frob.go") || !strings.Contains(r, "3: func Frobnicate") || !strings.Contains(r, "final: fixed frobnicate") {
		t.Fatalf("render:\n%s", r)
	}
}

func TestGraphMentionsAndImports(t *testing.T) {
	o := opts(t)
	write(t, o.Root, "go.mod", "module example.com/m\n\ngo 1.24\n")
	write(t, o.Root, "a/a.go", "package a\n\nimport \"example.com/m/b\"\n\nvar _ = b.X\n")
	write(t, o.Root, "b/b.go", "package b\n\nvar X = 1\n")
	write(t, o.Root, "doc.md", "see a/a.go for details")
	ix, _, _ := Update(o)
	ids, out := ix.graph()
	edge := func(from, to string) bool {
		for i, id := range ids {
			if id != from {
				continue
			}
			for _, j := range out[i] {
				if ids[j] == to {
					return true
				}
			}
		}
		return false
	}
	if !edge("file:a/a.go", "file:b/b.go") || !edge("file:doc.md", "file:a/a.go") {
		t.Fatalf("edges: %v %v", ids, out)
	}
}

func TestNotes(t *testing.T) {
	o := opts(t)
	write(t, o.Root, "a.txt", "plain content")
	write(t, o.Root, "b.txt", "other content")
	Update(o)
	if err := SetNote(o, "file:a.txt", "xyzzy marker meaning"); err != nil {
		t.Fatal(err)
	}
	if SetNote(o, "file:nope", "x") == nil || SetNote(o, "file:a.txt", strings.Repeat("x", 301)) == nil {
		t.Fatal("bad notes accepted")
	}
	hits, _ := Search(o, "xyzzy", 8)
	if len(hits) != 1 || hits[0].ID != "file:a.txt" || hits[0].Meaning == "" {
		t.Fatalf("%+v", hits)
	}
	write(t, o.Root, "a.txt", "different now")
	hits, _ = Search(o, "xyzzy", 8)
	if len(hits) != 0 || len(loadNotes(o)) != 0 {
		t.Fatalf("note survived: %+v", hits)
	}
}

func TestCaps(t *testing.T) {
	o := opts(t)
	for i := 0; i < 40; i++ {
		write(t, o.Root, filepath.Join("d", strings.Repeat("n", 50)+string(rune('a'+i%26))+string(rune('a'+i/26))+".txt"),
			strings.Repeat("needle "+strings.Repeat("w", 150)+"\n", 5))
	}
	hits, _ := Search(o, "needle", 100)
	if len(hits) != MaxK {
		t.Fatalf("k cap: %d", len(hits))
	}
	if hits, _ = Search(o, "needle", 0); len(hits) != DefaultK {
		t.Fatalf("default k: %d", len(hits))
	}
	long := make([]Hit, 20)
	for i := range long {
		long[i] = Hit{ID: "file:x", Score: 1, Lines: []string{strings.Repeat("y", 1000)}}
	}
	if s := Render(long); len(s) > MaxOutput || !strings.HasSuffix(s, "[output cut at 16 KiB]") {
		t.Fatalf("render cap: %d", len(s))
	}
	if len(clip(strings.Repeat("a", 500), 300)) != 300 {
		t.Fatal("clip")
	}
}

func TestSymlinkOutsideRootNotRead(t *testing.T) {
	root, out := t.TempDir(), t.TempDir()
	secret := filepath.Join(out, "secret.txt")
	os.WriteFile(secret, []byte("zebrapassword"), 0o600)
	os.Symlink(secret, filepath.Join(root, "link.txt"))
	os.Symlink(out, filepath.Join(root, "dirlink"))
	if _, err := readIn(root, filepath.Join(root, "link.txt"), 1<<20); err == nil {
		t.Fatal("read through a file symlink")
	}
	if _, err := readIn(root, filepath.Join(root, "dirlink", "secret.txt"), 1<<20); err == nil {
		t.Fatal("read through a directory symlink")
	}
	os.WriteFile(filepath.Join(root, "ok.txt"), []byte("fine"), 0o644)
	if b, err := readIn(root, filepath.Join(root, "ok.txt"), 1<<20); err != nil || string(b) != "fine" {
		t.Fatalf("regular file: %q %v", b, err)
	}
}
