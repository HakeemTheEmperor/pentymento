// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"os"
	"strings"
	"testing"
)

const changelog = `# Changelog

Intro text that belongs to no release.

## [Unreleased]

## [1.1.0] - 2027-02-01

### Added

- Something new.

## [1.0.0] - 2027-01-05

### Added

- The first release.

[1.1.0]: https://github.com/HakeemTheEmperor/pentymento/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/HakeemTheEmperor/pentymento/releases/tag/v1.0.0
`

func TestNotes(t *testing.T) {
	tests := []struct {
		tag, want, err string
	}{
		{tag: "v1.0.0", want: "### Added\n\n- The first release.\n"},
		{tag: "1.1.0", want: "### Added\n\n- Something new.\n"},
		{tag: "v1.0.0-rc.1", want: "A pre-release of 1.0.0, for testing; the notes below are for 1.0.0.\n\n### Added\n\n- The first release.\n"},
		{tag: "v1.0.0-rc.1+build.5", want: "A pre-release of 1.0.0"},
		{tag: "v2.0.0", err: "no section for 2.0.0"},
		{tag: "v2.0.0-rc.1", err: "no section for 2.0.0-rc.1 or for 2.0.0"},
		{tag: "Unreleased", err: "the section for Unreleased is empty"},
		{tag: "v", err: "no version in the tag"},
	}
	for _, tt := range tests {
		got, err := Notes(changelog, tt.tag)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("Notes(%q) error = %v, want %q", tt.tag, err, tt.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("Notes(%q): %v", tt.tag, err)
			continue
		}
		if !strings.HasPrefix(got, tt.want) {
			t.Errorf("Notes(%q) =\n%q\nwant\n%q", tt.tag, got, tt.want)
		}
	}
}

func TestNotesCRLF(t *testing.T) {
	got, err := Notes(strings.ReplaceAll(changelog, "\n", "\r\n"), "v1.0.0")
	if err != nil || got != "### Added\n\n- The first release.\n" {
		t.Errorf("Notes with CRLF = %q, %v", got, err)
	}
}

// TestChangelog checks the repository's changelog: it parses, and every
// release section has notes.
func TestChangelog(t *testing.T) {
	data, err := os.ReadFile("../../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	sections := parse(string(data))
	if len(sections) == 0 {
		t.Fatal("CHANGELOG.md has no sections")
	}
	for v := range sections {
		if v == "Unreleased" {
			continue
		}
		if _, err := Notes(string(data), "v"+v); err != nil {
			t.Error(err)
		}
	}
}
