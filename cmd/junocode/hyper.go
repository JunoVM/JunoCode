// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/JunoVM/junocode/internal/hyper"
	"github.com/JunoVM/junocode/internal/store"
)

func hyperOpts(root string) (hyper.Options, error) {
	d, err := store.DefaultDirs()
	if err != nil {
		return hyper.Options{}, err
	}
	return hyper.Options{Root: root, Sessions: d.Sessions()}, nil
}

// runIndex builds or refreshes the recall index of DIR (default: here).
func runIndex(args []string) error {
	fs := flag.NewFlagSet("index", flag.ContinueOnError)
	rebuild := fs.Bool("rebuild", false, "rebuild the index from scratch")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: junocode index [--rebuild] [DIR]")
	}
	root := "."
	if fs.NArg() == 1 {
		root = fs.Arg(0)
	}
	o, err := hyperOpts(root)
	if err != nil {
		return err
	}
	o.Rebuild = *rebuild
	t0 := time.Now()
	ix, st, err := hyper.Update(o)
	if err != nil {
		return err
	}
	size := int64(0)
	if fi, err := os.Stat(hyper.IndexPath(hyper.StateDir(), ix.Root)); err == nil {
		size = fi.Size()
	}
	fmt.Printf("%s: %d files, %d turns (+%d new, %d changed, %d removed), %d bytes, %s\n",
		ix.Root, st.Files, st.Turns, st.Added, st.Changed, st.Removed, size, time.Since(t0).Round(time.Millisecond))
	return nil
}

// runRecall prints what the recall tool would return for QUERY in the
// current directory.
func runRecall(args []string) error {
	fs := flag.NewFlagSet("recall", flag.ContinueOnError)
	k := fs.Int("k", 0, "number of hits (default 8, at most 20)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := strings.Join(fs.Args(), " ")
	if q == "" {
		return fmt.Errorf("usage: junocode recall [-k N] QUERY")
	}
	o, err := hyperOpts(".")
	if err != nil {
		return err
	}
	hits, err := hyper.Search(o, q, *k)
	if err != nil {
		return err
	}
	fmt.Println(hyper.Render(hits))
	return nil
}
