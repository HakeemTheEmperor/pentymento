// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Command docscheck checks the documentation offline, in `make lint`:
// every relative link and #anchor in the Markdown files resolves, and the
// docs and the CLI's messages use the glossary's terms (Brand 12.3) and
// avoid the words the brand avoids (Brand 5.4). External links are
// checked nightly instead, so an outside site never blocks a change.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

func main() {
	problems, files, err := Check(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "✗", err)
		os.Exit(1)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "✗", p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "→ %d problems; the glossary is in docs/reference/glossary.md\n", len(problems))
		os.Exit(1)
	}
	fmt.Printf("✓ %d Markdown files: links, anchors and glossary terms\n", files)
}

// walkDir walks root, giving paths relative to it in slash form.
func walkDir(root string, fn func(p string, dir bool) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() && skipDir(rel) {
			return filepath.SkipDir
		}
		return fn(rel, d.IsDir())
	})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
