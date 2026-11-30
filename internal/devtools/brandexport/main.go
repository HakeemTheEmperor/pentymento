// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Command brandexport makes the brand kit's PNG and ICO files from its SVG
// masters (Brand 14): exports are never edited by hand. With -check it
// writes nothing and fails when a committed export no longer matches its
// master, so CI catches a master changed without `make brand`.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

func main() {
	dir := flag.String("dir", filepath.Join("docs", "brand"), "the brand directory")
	check := flag.Bool("check", false, "check the committed exports match their masters; write nothing")
	flag.Parse()
	if err := run(*dir, *check); err != nil {
		fmt.Fprintln(os.Stderr, "✗", err)
		os.Exit(1)
	}
}

func run(dir string, check bool) error {
	stale := 0
	for _, e := range exports() {
		want, err := build(dir, e)
		if err != nil {
			return err
		}
		out := filepath.Join(dir, filepath.FromSlash(e.Out))
		if !check {
			if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
				return err
			}
			if err := os.WriteFile(out, want, 0o600); err != nil {
				return err
			}
			continue
		}
		have, err := os.ReadFile(out) // #nosec G304 -- the brand directory's exports
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "✗ %s is missing; run make brand\n", out)
			stale++
			continue
		}
		if err != nil {
			return err
		}
		ok, err := same(e.Out, want, have)
		if err != nil {
			return fmt.Errorf("%s: %w", out, err)
		}
		if !ok {
			fmt.Fprintf(os.Stderr, "✗ %s does not match %s; run make brand\n", out, e.Source)
			stale++
		}
	}
	if stale > 0 {
		return fmt.Errorf("%d brand exports are out of date", stale)
	}
	if check {
		fmt.Printf("✓ %d brand exports match their masters\n", len(exports()))
	} else {
		fmt.Printf("✓ wrote %d brand exports\n", len(exports()))
	}
	return nil
}
