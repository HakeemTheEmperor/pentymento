// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"path"
	"sort"
	"strings"
	"testing"
)

func TestGithubSlug(t *testing.T) {
	for in, want := range map[string]string{
		"`pentym init`": "pentym-init",
		"`pentym agent uninstall`, `start`, `stop`": "pentym-agent-uninstall-start-stop",
		"`pentym doctor [target]`":                  "pentym-doctor-target",
		"8.3 Credentials and secrets":               "83-credentials-and-secrets",
		"Why the name?":                             "why-the-name",
		"Set up [S3](s3.md) or R2":                  "set-up-s3-or-r2",
		"Diátaxis structure":                        "diátaxis-structure",
	} {
		if got := githubSlug(in); got != want {
			t.Errorf("githubSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

// memRepo checks Markdown files held in memory.
func memRepo(t *testing.T, files map[string]string) []Problem {
	t.Helper()
	walk := func(_ string, fn func(string, bool) error) error {
		dirs := map[string]bool{}
		var names []string
		for p := range files {
			names = append(names, p)
			for d := path.Dir(p); d != "."; d = path.Dir(d) {
				dirs[d] = true
			}
		}
		sort.Strings(names)
		for d := range dirs {
			if err := fn(d, true); err != nil {
				return err
			}
		}
		for _, p := range names {
			if err := fn(p, false); err != nil {
				return err
			}
		}
		return nil
	}
	r, goFiles, err := load(".", walk, func(p string) ([]byte, error) { return []byte(files[p]), nil })
	if err != nil {
		t.Fatal(err)
	}
	var out []Problem
	for _, f := range sortedKeys(r.md) {
		out = append(out, r.checkLinks(f)...)
		out = append(out, r.checkProse(f)...)
	}
	for _, f := range goFiles {
		out = append(out, checkGoStrings(f, []byte(files[f]))...)
	}
	return out
}

func texts(ps []Problem) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.String())
	}
	return strings.Join(s, "\n")
}

func TestLinks(t *testing.T) {
	ps := memRepo(t, map[string]string{
		"README.md": "# Pentymento\n\nSee [the guide](docs/guide.md#first-steps), [setup](docs/guide.md#missing),\n" +
			"[gone](docs/gone.md), [the site](https://pentymento.dev), [a folder](deploy/), [here](#pentymento).\n" +
			"<picture><source srcset=\"docs/brand/banner-dark.svg\"><img src=\"docs/brand/banner.svg\" alt=\"\"></picture>\n" +
			"An example in code, `[x](nowhere.md)`, is not a link.\n\n```md\n[y](nowhere.md)\n```\n",
		"docs/guide.md":           "# Guide\n\n## First steps\n\nBack to [the start](../README.md#pentymento). <a id=\"custom\"></a> [Custom](#custom).\n",
		"docs/brand/banner.svg":   "<svg/>",
		"deploy/README.md":        "# Deploy\n",
		"docs/brand/banner-x.svg": "",
	})
	got := texts(ps)
	for _, want := range []string{
		"README.md:3: broken anchor: docs/guide.md has no heading #missing",
		"README.md:4: broken link: docs/gone.md does not exist",
		"README.md:5: broken link: docs/brand/banner-dark.svg does not exist",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if len(ps) != 3 {
		t.Errorf("%d problems, want 3:\n%s", len(ps), got)
	}
}

func TestGlossary(t *testing.T) {
	ps := memRepo(t, map[string]string{
		"docs/a.md": "Take a full backup first.\n\nThe `full backup` flag is code.\n\n<!-- docscheck:allow -->\nOther tools call it a backup set.\n\n" +
			"Simply run it. This is guaranteed.\n\n<!-- docscheck:allow-start -->\n| a sandbox |\n| an audit log |\n<!-- docscheck:allow-end -->\nA sandbox.\n",
		"cmd/pentym/x.go": "package main\n\n// A comment about a full backup is not output.\nvar s = \"restore from the audit log\"\nvar ok = \"guaranteed in a Go string is not flagged\"\n" +
			"var allowed = \"a sandbox\" // docscheck:allow\n",
		"cmd/pentym/x_test.go": "package main\n\nvar s = \"a full backup in a test\"\n",
	})
	got := texts(ps)
	for _, want := range []string{
		`docs/a.md:1: "full backup" is not a glossary term; use snapshot`,
		`docs/a.md:8: "Simply" is not a glossary term`,
		`docs/a.md:8: "guaranteed" is not a glossary term`,
		`cmd/pentym/x.go:4: "audit log" is not a glossary term; use journal`,
		`docs/a.md:14: "sandbox" is not a glossary term`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if len(ps) != 5 {
		t.Errorf("%d problems, want 5:\n%s", len(ps), got)
	}
}

// TestRepository: the repository's own docs pass, as make lint checks.
func TestRepository(t *testing.T) {
	ps, n, err := Check("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 || len(ps) > 0 {
		t.Errorf("%d files, problems:\n%s", n, texts(ps))
	}
}

func TestDiagrams(t *testing.T) {
	src := "flowchart LR\n    a --> b\n"
	page := "# Page\n\n```mermaid\n" + src + "```\n"
	r := &repo{files: map[string]string{"docs/diagrams/a.mmd": "", "docs/diagrams/b.mmd": "", "docs/p.md": ""}, md: map[string]markdown{"docs/p.md": {}}}
	files := map[string]string{"docs/diagrams/a.mmd": src, "docs/diagrams/b.mmd": "flowchart TB\n", "docs/p.md": page}
	ps, err := checkDiagrams(r, func(p string) ([]byte, error) { return []byte(files[p]), nil })
	if err != nil || len(ps) != 1 || ps[0].File != "docs/diagrams/b.mmd" {
		t.Errorf("problems = %v, %v", ps, err)
	}
}
