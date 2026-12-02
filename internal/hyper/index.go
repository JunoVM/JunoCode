// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package hyper

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	maxFileSize   = 1 << 20
	maxToolResult = 2 << 10
	maxRefs       = 500
	version       = 1
)

// Doc is one indexed document: a repo file or a session turn.
type Doc struct {
	ID, Kind    string
	Size, MTime int64
	Hash        string
	Terms       map[string]int32
	Len         int
	Refs        []string // path-like strings the document mentions
	Imports     []string // Go package directories (files)
	User, Final string   // turns
}

// SessPos is how far a transcript has been read.
type SessPos struct {
	Off int64
	Seq int
}

// Index holds every document of one workspace.
type Index struct {
	Version int
	Root    string
	Docs    map[string]*Doc
	Sess    map[string]SessPos
}

// Options says where things are. Sessions may be empty.
type Options struct {
	Root     string // workspace
	Sessions string // dir of session dirs, each with a transcript.jsonl
	State    string // index dir; empty means StateDir()
	Rebuild  bool
}

// Stats reports one Update.
type Stats struct {
	Files, Turns   int // documents now
	Added, Changed int
	Removed        int
}

// StateDir is $XDG_STATE_HOME/junocode/hyper.
func StateDir() string {
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "junocode", "hyper")
	}
	return filepath.Join(os.Getenv("HOME"), ".local", "state", "junocode", "hyper")
}

func wsHash(root string) string {
	h := sha256.Sum256([]byte(root))
	return hex.EncodeToString(h[:8])
}

// IndexPath and NotesPath name the files for a workspace.
func IndexPath(state, root string) string { return filepath.Join(state, wsHash(root)+".idx") }
func NotesPath(state, root string) string { return filepath.Join(state, wsHash(root)+".notes.json") }

func (o *Options) norm() error {
	r, err := filepath.Abs(o.Root)
	if err != nil {
		return err
	}
	o.Root = filepath.Clean(r)
	if o.State == "" {
		o.State = StateDir()
	}
	return nil
}

func load(o Options) *Index {
	ix := &Index{Version: version, Root: o.Root, Docs: map[string]*Doc{}, Sess: map[string]SessPos{}}
	if o.Rebuild {
		return ix
	}
	f, err := os.Open(IndexPath(o.State, o.Root))
	if err != nil {
		return ix
	}
	defer f.Close()
	var got Index
	if gob.NewDecoder(f).Decode(&got) != nil || got.Version != version || got.Root != o.Root {
		return ix
	}
	if got.Docs == nil || got.Sess == nil {
		return ix
	}
	return &got
}

func (ix *Index) save(state string) error {
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(ix); err != nil {
		return err
	}
	return atomicWrite(IndexPath(state, ix.Root), buf.Bytes())
}

func atomicWrite(p string, b []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Update brings the index up to date (files by mtime and size, transcripts
// by byte offset), prunes stale notes and saves.
func Update(o Options) (*Index, Stats, error) {
	if err := o.norm(); err != nil {
		return nil, Stats{}, err
	}
	ix := load(o)
	var st Stats
	ix.scanFiles(&st)
	if o.Sessions != "" {
		ix.scanSessions(o.Sessions, &st)
	}
	for _, d := range ix.Docs {
		if d.Kind == "file" {
			st.Files++
		} else {
			st.Turns++
		}
	}
	if err := ix.save(o.State); err != nil {
		return nil, st, err
	}
	pruneNotes(o, ix)
	return ix, st, nil
}

func skipDir(name string) bool {
	switch name {
	case ".git", "bin", "vendor", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".try")
}

var pathRun = regexp.MustCompile(`[A-Za-z0-9_./-]{3,}`)

func (ix *Index) scanFiles(st *Stats) {
	seen := map[string]bool{}
	mod := modulePath(ix.Root)
	filepath.WalkDir(ix.Root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if p != ix.Root && skipDir(e.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		fi, err := e.Info()
		if err != nil || fi.Size() > maxFileSize {
			return nil
		}
		rel, _ := filepath.Rel(ix.Root, p)
		rel = filepath.ToSlash(rel)
		id := "file:" + rel
		if old := ix.Docs[id]; old != nil && old.Size == fi.Size() && old.MTime == fi.ModTime().UnixNano() {
			seen[id] = true
			return nil
		}
		b, err := readIn(ix.Root, p, maxFileSize)
		if err != nil || int64(len(b)) > maxFileSize || bytes.IndexByte(b[:min(len(b), 8000)], 0) >= 0 {
			return nil
		}
		seen[id] = true
		if ix.Docs[id] == nil {
			st.Added++
		} else {
			st.Changed++
		}
		h := sha256.Sum256(b)
		d := &Doc{ID: id, Kind: "file", Size: fi.Size(), MTime: fi.ModTime().UnixNano(), Hash: hex.EncodeToString(h[:])}
		fillTerms(d, rel+"\n"+string(b))
		d.Refs = pathRefs(string(b), rel)
		if strings.HasSuffix(rel, ".go") {
			d.Imports = goImports(p, b, mod)
		}
		ix.Docs[id] = d
		return nil
	})
	for id, d := range ix.Docs {
		if d.Kind == "file" && !seen[id] {
			delete(ix.Docs, id)
			st.Removed++
		}
	}
}

func fillTerms(d *Doc, text string) {
	d.Terms = map[string]int32{}
	d.Len = 0
	for _, t := range Tokenize(text) {
		d.Terms[t]++
		d.Len++
	}
}

func pathRefs(text, self string) []string {
	set := map[string]bool{}
	var out []string
	for _, r := range pathRun.FindAllString(text, -1) {
		r = strings.Trim(r, "./-")
		if (!strings.ContainsAny(r, "./") && !isPlainName(r)) || r == self || set[r] {
			continue
		}
		set[r] = true
		out = append(out, r)
		if len(out) >= maxRefs {
			break
		}
	}
	return out
}

// isPlainName admits extensionless root names such as Makefile.
func isPlainName(r string) bool { return r != "" && r[0] >= 'A' && r[0] <= 'Z' }

var modRe = regexp.MustCompile(`(?m)^module\s+(\S+)`)

func modulePath(root string) string {
	b, err := readIn(root, filepath.Join(root, "go.mod"), 1<<20)
	if err != nil {
		return ""
	}
	if m := modRe.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// goImports lists the repo directories a Go file imports.
func goImports(file string, src []byte, mod string) []string {
	if mod == "" {
		return nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.ImportsOnly)
	if err != nil || f == nil {
		return nil
	}
	var out []string
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if p == mod {
			out = append(out, ".")
		} else if strings.HasPrefix(p, mod+"/") {
			out = append(out, strings.TrimPrefix(p, mod+"/"))
		}
	}
	return out
}

// transcript records the index reads.
type rec struct {
	Kind    string          `json:"kind"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
	Summary string          `json:"summary"`
	Bytes   int             `json:"bytes"`
}

// Turn is one user message up to its turn_end.
type Turn struct {
	User, Final, Text string
	Paths             []string
}

// ParseTurns reads complete turns from r (a transcript starting at a turn
// boundary) and returns them with the number of bytes consumed up to the
// end of the last turn_end line. A trailing partial turn is left unread.
func ParseTurns(r io.Reader) ([]Turn, int64, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	var turns []Turn
	var cur *Turn
	var lastAsst string
	var b strings.Builder
	var pos, consumed int64
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if err != io.EOF {
				return turns, consumed, err
			}
			break // an unterminated last line is still being written
		}
		pos += int64(len(line))
		var rc rec
		if json.Unmarshal(line, &rc) != nil {
			continue
		}
		switch rc.Kind {
		case "user":
			cur, lastAsst = &Turn{User: firstLine(rc.Text)}, ""
			b.Reset()
			b.WriteString(rc.Text + "\n")
		case "assistant":
			if cur != nil {
				lastAsst = rc.Text
				b.WriteString(rc.Text + "\n")
			}
		case "tool_call":
			if cur != nil {
				strs := argStrings(rc.Args, &cur.Paths)
				b.WriteString(rc.Name + " " + strings.Join(strs, " ") + "\n")
			}
		case "tool_result":
			if cur != nil && rc.Bytes <= maxToolResult {
				b.WriteString(rc.Summary + "\n")
			}
		case "turn_end":
			if cur != nil {
				cur.Final = rc.Text
				if cur.Final == "" {
					cur.Final = lastAsst
				}
				cur.Text = b.String()
				turns = append(turns, *cur)
				cur = nil
			}
			consumed = pos
		}
	}
	return turns, consumed, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

var pathKeys = map[string]bool{"filePath": true, "path": true, "file": true}

// argStrings returns the string values of a tool call's args and adds the
// ones under a path key to paths.
func argStrings(raw json.RawMessage, paths *[]string) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var out []string
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case string:
			out = append(out, x)
			if pathKeys[key] && x != "" {
				*paths = append(*paths, x)
			}
		case map[string]any:
			for _, k := range sortedKeys(x) {
				walk(k, x[k])
			}
		case []any:
			for _, e := range x {
				walk(key, e)
			}
		}
	}
	walk("", v)
	return out
}

func (ix *Index) scanSessions(dir string, st *Stats) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		sid := e.Name()
		f, err := os.Open(filepath.Join(dir, sid, "transcript.jsonl"))
		if err != nil {
			continue
		}
		pos := ix.Sess[sid]
		if fi, err := f.Stat(); err != nil || fi.Size() < pos.Off {
			pos = SessPos{}
		}
		f.Seek(pos.Off, io.SeekStart)
		turns, n, _ := ParseTurns(f)
		f.Close()
		for _, t := range turns {
			pos.Seq++
			id := fmt.Sprintf("turn:%s/%d", sid, pos.Seq)
			d := &Doc{ID: id, Kind: "turn", User: t.User, Final: t.Final, Refs: t.Paths}
			fillTerms(d, t.Text)
			ix.Docs[id] = d
			st.Added++
		}
		pos.Off += n
		ix.Sess[sid] = pos
	}
}

// graph resolves the references of every document into edges.
func (ix *Index) graph() ([]string, [][]int) {
	ids := sortedKeys(ix.Docs)
	at := make(map[string]int, len(ids))
	for i, id := range ids {
		at[id] = i
	}
	byDir := map[string][]int{}
	for i, id := range ids {
		if ix.Docs[id].Kind == "file" && strings.HasSuffix(id, ".go") && !strings.HasSuffix(id, "_test.go") {
			dir := path.Dir(strings.TrimPrefix(id, "file:"))
			byDir[dir] = append(byDir[dir], i)
		}
	}
	out := make([][]int, len(ids))
	for i, id := range ids {
		d := ix.Docs[id]
		seen := map[int]bool{i: true}
		add := func(j int) {
			if !seen[j] {
				seen[j] = true
				out[i] = append(out[i], j)
			}
		}
		for _, r := range d.Refs {
			if j, ok := at["file:"+ix.relPath(r)]; ok {
				add(j)
			}
		}
		for _, dir := range d.Imports {
			for _, j := range byDir[dir] {
				add(j)
			}
		}
	}
	return ids, out
}

// relPath turns a path named by a tool call or a file into a repo path.
func (ix *Index) relPath(p string) string {
	if strings.HasPrefix(p, ix.Root+"/") {
		p = p[len(ix.Root)+1:]
	}
	p = path.Clean(p)
	return strings.TrimPrefix(p, "./")
}

// Hit is one search result.
type Hit struct {
	ID      string
	Score   float64
	Meaning string
	Lines   []string // files: best-matching lines, "N: text"
	User    string   // turns
	Final   string   // turns, first 300 chars
}

func sortHits(h []Hit) {
	sort.Slice(h, func(i, j int) bool {
		if h[i].Score != h[j].Score {
			return h[i].Score > h[j].Score
		}
		return h[i].ID < h[j].ID
	})
}
