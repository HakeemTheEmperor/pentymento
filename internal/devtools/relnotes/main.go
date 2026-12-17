// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Command relnotes prints the release notes for a tag: its section of
// CHANGELOG.md. The release pipeline passes them to GoReleaser, so the
// GitHub release says what the changelog says.
//
// A pre-release tag such as v1.0.0-rc.1 without a section of its own gets
// the section of the release it leads to (1.0.0), marked as a pre-release.
//
// Usage:
//
//	go run ./internal/devtools/relnotes <tag> [changelog]
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: relnotes <tag> [changelog]")
		os.Exit(2)
	}
	path := "CHANGELOG.md"
	if len(os.Args) == 3 {
		path = os.Args[2]
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- the changelog the maintainer names
	if err != nil {
		fmt.Fprintln(os.Stderr, "✗", err)
		os.Exit(1)
	}
	notes, err := Notes(string(data), os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %s: %v\n", path, err)
		os.Exit(1)
	}
	fmt.Print(notes)
}

// Notes returns the release notes for tag from a changelog in the Keep a
// Changelog form: sections headed "## [1.0.0]" or "## [1.0.0] - date".
func Notes(changelog, tag string) (string, error) {
	version := strings.TrimPrefix(tag, "v")
	if version == "" {
		return "", errors.New("no version in the tag")
	}
	sections := parse(changelog)
	if body, ok := sections[version]; ok {
		return finish(version, body)
	}
	base, _, pre := strings.Cut(strings.SplitN(version, "+", 2)[0], "-")
	if !pre {
		return "", fmt.Errorf("no section for %s", version)
	}
	body, ok := sections[base]
	if !ok {
		return "", fmt.Errorf("no section for %s or for %s, the release it leads to", version, base)
	}
	notes, err := finish(base, body)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("A pre-release of %s, for testing; the notes below are for %s.\n\n%s", base, base, notes), nil
}

// finish trims a section's body, and refuses an empty one.
func finish(version, body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", fmt.Errorf("the section for %s is empty", version)
	}
	return body + "\n", nil
}

// parse returns each section's body by version. A section ends at the next
// "## " heading or at the link definitions ("[1.0.0]: https://...") that
// close the file.
func parse(changelog string) map[string]string {
	sections := map[string]string{}
	var (
		cur  string
		body strings.Builder
		in   bool
	)
	flush := func() {
		if in {
			sections[cur] = body.String()
		}
		body.Reset()
		in = false
	}
	for line := range strings.SplitSeq(changelog, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "## "):
			flush()
			rest := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			if strings.HasPrefix(rest, "[") {
				if v, _, ok := strings.Cut(rest[1:], "]"); ok {
					cur, in = strings.TrimSpace(v), true
				}
			}
		case isLinkDefinition(line):
			flush()
		case in:
			body.WriteString(line)
			body.WriteByte('\n')
		}
	}
	flush()
	return sections
}

// isLinkDefinition reports whether line is a Markdown link reference
// definition, such as "[1.0.0]: https://example.com".
func isLinkDefinition(line string) bool {
	if !strings.HasPrefix(line, "[") {
		return false
	}
	_, rest, ok := strings.Cut(line, "]:")
	return ok && strings.TrimSpace(rest) != ""
}
