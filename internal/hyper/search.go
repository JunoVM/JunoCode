// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package hyper

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	MaxOutput    = 16 << 10
	DefaultK     = 8
	MaxK         = 20
	MaxMeaning   = 300
	noteBoost    = 2
	finalChars   = 300
	maxLineChars = 200
)

// Note is a meaning written against a hit id.
type Note struct {
	Meaning string
	Hash    string // content hash of the file when written
}

func loadNotes(o Options) map[string]Note {
	m := map[string]Note{}
	if b, err := os.ReadFile(NotesPath(o.State, o.Root)); err == nil {
		json.Unmarshal(b, &m)
	}
	if m == nil {
		m = map[string]Note{}
	}
	return m
}

func saveNotes(o Options, m map[string]Note) error {
	if err := os.MkdirAll(o.State, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", " ")
	return atomicWrite(NotesPath(o.State, o.Root), b)
}

// pruneNotes drops notes whose document is gone or, for files, changed.
func pruneNotes(o Options, ix *Index) {
	m := loadNotes(o)
	drop := false
	for id, n := range m {
		d := ix.Docs[id]
		if d == nil || d.Kind == "file" && d.Hash != n.Hash {
			delete(m, id)
			drop = true
		}
	}
	if drop {
		saveNotes(o, m)
	}
}

// SetNote stores a one-line meaning against the id of a known document.
func SetNote(o Options, id, meaning string) error {
	if err := o.norm(); err != nil {
		return err
	}
	meaning = strings.Join(strings.Fields(meaning), " ")
	if meaning == "" {
		return fmt.Errorf("empty meaning")
	}
	if utf8.RuneCountInString(meaning) > MaxMeaning {
		return fmt.Errorf("meaning is over %d characters", MaxMeaning)
	}
	ix := load(o)
	d := ix.Docs[id]
	if d == nil {
		return fmt.Errorf("unknown id %q (take it from a recall hit)", id)
	}
	m := loadNotes(o)
	m[id] = Note{Meaning: meaning, Hash: d.Hash}
	return saveNotes(o, m)
}

// Search updates the index and returns the k best documents for query.
func Search(o Options, query string, k int) ([]Hit, error) {
	if k <= 0 {
		k = DefaultK
	}
	if k > MaxK {
		k = MaxK
	}
	ix, _, err := Update(o)
	if err != nil {
		return nil, err
	}
	return ix.search(o, query, k), nil
}

func (ix *Index) search(o Options, query string, k int) []Hit {
	q := Tokenize(query)
	ids, out := ix.graph()
	notes := loadNotes(o)
	docs := make([]bmDoc, len(ids))
	for i, id := range ids {
		d := ix.Docs[id]
		b := bmDoc{tf: make(map[string]float64, len(d.Terms)), len: float64(d.Len)}
		for t, n := range d.Terms {
			b.tf[t] = float64(n)
		}
		if n, ok := notes[id]; ok {
			for _, t := range Tokenize(n.Meaning) {
				b.tf[t] += noteBoost
				b.len += noteBoost
			}
		}
		docs[i] = b
	}
	sc := bm25(docs, q)
	pr := PageRank(len(ids), out, damp, prIter)
	mx := 0.0
	for _, v := range pr {
		mx = max(mx, v)
	}
	var hits []Hit
	for i, id := range ids {
		if sc[i] <= 0 {
			continue
		}
		norm := 0.0
		if mx > 0 {
			norm = pr[i] / mx
		}
		h := Hit{ID: id, Score: sc[i] * (1 + alpha*norm), Meaning: notes[id].Meaning}
		hits = append(hits, h)
	}
	sortHits(hits)
	if len(hits) > k {
		hits = hits[:k]
	}
	for i := range hits {
		d := ix.Docs[hits[i].ID]
		if d.Kind == "turn" {
			hits[i].User = d.User
			hits[i].Final = clip(d.Final, finalChars)
		} else {
			hits[i].Lines = bestLines(ix.Root, filepath.Join(ix.Root, strings.TrimPrefix(d.ID, "file:")), q, 3)
		}
	}
	return hits
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// bestLines returns the n lines holding the most distinct query terms, in
// file order.
func bestLines(root, file string, q []string, n int) []string {
	f, err := openIn(root, file)
	if err != nil {
		return nil
	}
	defer f.Close()
	want := map[string]bool{}
	for _, t := range q {
		want[t] = true
	}
	type cand struct {
		no, score int
		text      string
	}
	var cs []cand
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for no := 1; sc.Scan(); no++ {
		got := map[string]bool{}
		for _, t := range Tokenize(sc.Text()) {
			if want[t] {
				got[t] = true
			}
		}
		if len(got) > 0 {
			cs = append(cs, cand{no, len(got), sc.Text()})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].score > cs[j].score })
	if len(cs) > n {
		cs = cs[:n]
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].no < cs[j].no })
	var out []string
	for _, c := range cs {
		out = append(out, fmt.Sprintf("%d: %s", c.no, clip(strings.TrimSpace(c.text), maxLineChars)))
	}
	return out
}

// Render formats hits, capped at MaxOutput bytes.
func Render(hits []Hit) string {
	if len(hits) == 0 {
		return "no hits"
	}
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "%s  %.3f\n", h.ID, h.Score)
		if h.Meaning != "" {
			fmt.Fprintf(&b, "  meaning: %s\n", h.Meaning)
		}
		for _, l := range h.Lines {
			fmt.Fprintf(&b, "  %s\n", l)
		}
		if h.User != "" || h.Final != "" {
			fmt.Fprintf(&b, "  user: %s\n  final: %s\n", clip(h.User, maxLineChars), h.Final)
		}
	}
	s := b.String()
	if len(s) > MaxOutput {
		const tail = "\n[output cut at 16 KiB]"
		cut := MaxOutput - len(tail)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + tail
	}
	return strings.TrimRight(s, "\n")
}
