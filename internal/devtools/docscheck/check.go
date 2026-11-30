// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Problem is one thing docscheck found.
type Problem struct {
	File string
	Line int
	Text string
}

func (p Problem) String() string { return fmt.Sprintf("%s:%d: %s", p.File, p.Line, p.Text) }

// allowMarker on a line, or the line above in Markdown, lets a glossary
// phrase stand there, such as when a page quotes another tool's name;
// in Markdown, lines between allowMarker-start and allowMarker-end
// comments are allowed too, such as the glossary's own table.
const allowMarker = "docscheck:allow"

// rule is a phrase the docs and the CLI's messages do not use.
type rule struct {
	re  *regexp.Regexp
	use string
	// docsOnly rules are not applied to Go string literals.
	docsOnly bool
}

// rules are the glossary's "don't call it" terms that are unambiguous
// (Brand 12.3), and the words the brand avoids (Brand 5.4). Terms that
// are also ordinary words elsewhere (lock, dump, archive, source, Docker
// daemon, timeline history file) are left to review.
var rules = []rule{
	{re: regexp.MustCompile(`(?i)\bfull backups?\b`), use: "snapshot"},
	{re: regexp.MustCompile(`(?i)\bbackup sets?\b`), use: "snapshot"},
	{re: regexp.MustCompile(`(?i)\bincremental backups?\b`), use: "log segment"},
	{re: regexp.MustCompile(`(?i)\bbackup locations?\b`), use: "repository"},
	{re: regexp.MustCompile(`(?i)\bscratch (db|database)s?\b`), use: "side instance"},
	{re: regexp.MustCompile(`(?i)\bsandbox(es)?\b`), use: "side instance"},
	{re: regexp.MustCompile(`(?i)\btemp servers?\b`), use: "side instance"},
	{re: regexp.MustCompile(`(?i)\baudit logs?\b`), use: "journal"},
	{re: regexp.MustCompile(`(?i)\brestore ranges?\b`), use: "recovery window"},
	{re: regexp.MustCompile(`(?i)\bbookmarks?\b`), use: "checkpoint"},
	{re: regexp.MustCompile(`(?i)\bresync\b`), use: "catch-up"},
	{re: regexp.MustCompile(`(?i)\bblazing(ly)? fast\b`), use: "a measured number", docsOnly: true},
	{re: regexp.MustCompile(`(?i)\brevolutionary\b`), use: "what it does", docsOnly: true},
	{re: regexp.MustCompile(`(?i)\bseamless(ly)?\b`), use: "what it does", docsOnly: true},
	{re: regexp.MustCompile(`(?i)\bguaranteed\b`), use: "tested, or what is checked", docsOnly: true},
	{re: regexp.MustCompile(`(?i)\bnever lose data\b`), use: "what is recoverable", docsOnly: true},
	{re: regexp.MustCompile(`(?i)\bsimply\b`), use: "nothing: drop the word", docsOnly: true},
	{re: regexp.MustCompile(`(?i)\bjust (run|use|add|set)\b`), use: "the instruction without \"just\"", docsOnly: true},
}

// glossaryLine checks one line of text.
func glossaryLine(file string, line int, text string, docs bool) []Problem {
	var out []Problem
	for _, r := range rules {
		if r.docsOnly && !docs {
			continue
		}
		if m := r.re.FindString(text); m != "" {
			out = append(out, Problem{file, line, fmt.Sprintf("%q is not a glossary term; use %s (Brand 12.3, 5.4), or mark the line %s", m, r.use, allowMarker)})
		}
	}
	return out
}

// markdown is a parsed Markdown file: its links and its anchors.
type markdown struct {
	links   []link
	anchors map[string]bool
	prose   []proseLine
}

type link struct {
	line   int
	target string
}

type proseLine struct {
	line    int
	text    string
	allowed bool
}

var (
	inlineLinkRE = regexp.MustCompile(`!?\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	refDefRE     = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s+<?(\S+?)>?(?:\s|$)`)
	htmlAttrRE   = regexp.MustCompile(`\b(?:href|src|srcset)="([^"]+)"`)
	htmlIDRE     = regexp.MustCompile(`\b(?:id|name)="([^"]+)"`)
	headingRE    = regexp.MustCompile(`^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$`)
	codeSpanRE   = regexp.MustCompile("`+[^`]*`+")
)

// parseMarkdown reads links, anchors and prose, skipping fenced code.
func parseMarkdown(text string) markdown {
	md := markdown{anchors: map[string]bool{}}
	slugs := map[string]int{}
	fence := ""
	prevAllow, inAllow := false, false
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		n := i + 1
		trimmed := strings.TrimSpace(raw)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		switch {
		case strings.Contains(raw, allowMarker+"-start"):
			inAllow = true
		case strings.Contains(raw, allowMarker+"-end"):
			inAllow = false
		}
		block := strings.Contains(raw, allowMarker+"-start") || strings.Contains(raw, allowMarker+"-end")
		allowed := inAllow || prevAllow || (strings.Contains(raw, allowMarker) && !block)
		prevAllow = strings.Contains(raw, allowMarker) && !block && strings.HasPrefix(trimmed, "<!--")
		if m := headingRE.FindStringSubmatch(raw); m != nil {
			slug := githubSlug(m[2])
			if c := slugs[slug]; c > 0 {
				md.anchors[slug+"-"+strconv.Itoa(c)] = true
			} else {
				md.anchors[slug] = true
			}
			slugs[slug]++
		}
		for _, m := range htmlIDRE.FindAllStringSubmatch(raw, -1) {
			md.anchors[m[1]] = true
		}
		// Links in code spans are examples, not links.
		noCode := codeSpanRE.ReplaceAllString(raw, "")
		for _, m := range inlineLinkRE.FindAllStringSubmatch(noCode, -1) {
			md.links = append(md.links, link{n, m[1]})
		}
		if m := refDefRE.FindStringSubmatch(noCode); m != nil {
			md.links = append(md.links, link{n, m[1]})
		}
		for _, m := range htmlAttrRE.FindAllStringSubmatch(noCode, -1) {
			for _, part := range strings.Split(m[1], ",") {
				if f := strings.Fields(part); len(f) > 0 {
					md.links = append(md.links, link{n, f[0]})
				}
			}
		}
		md.prose = append(md.prose, proseLine{n, raw, allowed})
	}
	return md
}

// githubSlug is the anchor GitHub gives a heading: lowercase, inline
// formatting removed, punctuation other than - and _ dropped, spaces
// turned into -.
func githubSlug(heading string) string {
	h := regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`).ReplaceAllString(heading, "$1")
	h = strings.NewReplacer("`", "", "*", "", "<", "", ">", "").Replace(h)
	var b strings.Builder
	for _, r := range strings.ToLower(h) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// external reports a link that leaves the repository: a URL, mail, or a
// site-absolute path; those are checked nightly, not here.
func external(target string) bool {
	if strings.HasPrefix(target, "/") {
		return true
	}
	if i := strings.Index(target, ":"); i > 0 && !strings.ContainsAny(target[:i], "/#.") {
		return true
	}
	return false
}

// repo is the files of the repository, for resolving links.
type repo struct {
	files map[string]string // path (slash form) → content, for .md files; "" for others
	dirs  map[string]bool
	md    map[string]markdown
}

// checkLinks checks each relative link of each Markdown file resolves to
// a file or directory in the repository, and each #anchor to a heading or
// id in its target.
func (r *repo) checkLinks(file string) []Problem {
	var out []Problem
	for _, l := range r.md[file].links {
		t := l.target
		if external(t) || t == "" {
			continue
		}
		p, frag, _ := strings.Cut(t, "#")
		target := file
		if p != "" {
			p, _, _ = strings.Cut(p, "?")
			if u, err := unescape(p); err == nil {
				p = u
			}
			target = path.Clean(path.Join(path.Dir(file), p))
			_, isFile := r.files[target]
			if !isFile && !r.dirs[target] {
				out = append(out, Problem{file, l.line, fmt.Sprintf("broken link: %s does not exist", t)})
				continue
			}
		}
		if frag == "" {
			continue
		}
		md, ok := r.md[target]
		if !ok {
			continue // an anchor in a non-Markdown file, such as a line number
		}
		if !md.anchors[frag] {
			out = append(out, Problem{file, l.line, fmt.Sprintf("broken anchor: %s has no heading #%s", target, frag)})
		}
	}
	return out
}

func unescape(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	return strconv.Unquote(`"` + strings.ReplaceAll(regexp.MustCompile(`%([0-9A-Fa-f]{2})`).ReplaceAllString(s, `\x$1`), `"`, `\"`) + `"`)
}

// checkProse applies the glossary rules to a Markdown file's prose,
// outside code blocks and code spans.
func (r *repo) checkProse(file string) []Problem {
	var out []Problem
	for _, l := range r.md[file].prose {
		if l.allowed {
			continue
		}
		out = append(out, glossaryLine(file, l.line, codeSpanRE.ReplaceAllString(l.text, ""), true)...)
	}
	return out
}

// checkGoStrings applies the glossary rules to a Go file's string
// literals: the CLI's messages, help and output.
func checkGoStrings(file string, src []byte) []Problem {
	var out []Problem
	fset := token.NewFileSet()
	f := fset.AddFile(file, -1, len(src))
	var s scanner.Scanner
	s.Init(f, src, nil, scanner.ScanComments)
	lines := strings.Split(string(src), "\n")
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok != token.STRING {
			continue
		}
		line := fset.Position(pos).Line
		if line-1 < len(lines) && strings.Contains(lines[line-1], allowMarker) {
			continue
		}
		text, err := strconv.Unquote(lit)
		if err != nil {
			text = lit
		}
		out = append(out, glossaryLine(file, line, text, false)...)
	}
}

// skipDir reports directories docscheck does not read: version control
// and fixtures.
func skipDir(p string) bool {
	base := path.Base(p)
	return base == ".git" || base == "testdata" || base == "node_modules"
}

// unchecked reports Markdown files whose own links and words are not
// checked: the design documents, which are the project's source documents
// and keep their own links. Other files may still link to them.
func unchecked(p string) bool { return strings.HasPrefix(p, "docs/design/") }

// load reads the repository under root.
func load(root string, walk func(root string, fn func(p string, dir bool) error) error, read func(string) ([]byte, error)) (*repo, []string, error) {
	r := &repo{files: map[string]string{}, dirs: map[string]bool{".": true}, md: map[string]markdown{}}
	var goFiles []string
	err := walk(root, func(p string, dir bool) error {
		if dir {
			r.dirs[p] = true
			return nil
		}
		r.files[p] = ""
		switch {
		case strings.HasSuffix(p, ".md") && !unchecked(p):
			b, err := read(p)
			if err != nil {
				return err
			}
			r.md[p] = parseMarkdown(string(b))
		case strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") && !strings.HasPrefix(p, "internal/devtools/"):
			goFiles = append(goFiles, p)
		}
		return nil
	})
	return r, goFiles, err
}

// Check runs every check over the repository at root.
func Check(root string) ([]Problem, int, error) {
	walk := func(root string, fn func(string, bool) error) error {
		return walkDir(root, fn)
	}
	read := func(p string) ([]byte, error) { return os.ReadFile(path.Join(root, p)) } // #nosec G304 -- the repository's own files
	r, goFiles, err := load(root, walk, read)
	if err != nil {
		return nil, 0, err
	}
	var out []Problem
	files := sortedKeys(r.md)
	for _, f := range files {
		out = append(out, r.checkLinks(f)...)
		out = append(out, r.checkProse(f)...)
	}
	for _, f := range goFiles {
		b, err := read(f)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, checkGoStrings(f, b)...)
	}
	diagrams, err := checkDiagrams(r, read)
	if err != nil {
		return nil, 0, err
	}
	return append(out, diagrams...), len(files), nil
}

// checkDiagrams checks each diagram source in docs/diagrams (Brand 9.1)
// is shown, as it is, in a mermaid block of some page, so the source and
// what readers see never drift apart.
func checkDiagrams(r *repo, read func(string) ([]byte, error)) ([]Problem, error) {
	var blocks []string
	for _, f := range sortedKeys(r.md) {
		b, err := read(f)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, mermaidBlocks(string(b))...)
	}
	var out []Problem
	for _, f := range sortedKeys(r.files) {
		if !strings.HasPrefix(f, "docs/diagrams/") || !strings.HasSuffix(f, ".mmd") {
			continue
		}
		b, err := read(f)
		if err != nil {
			return nil, err
		}
		src := normalizeNewlines(string(b))
		found := false
		for _, blk := range blocks {
			found = found || blk == src
		}
		if !found {
			out = append(out, Problem{f, 1, "no page shows this diagram as it is in a mermaid block; copy the source into the page"})
		}
	}
	return out, nil
}

// mermaidBlocks returns the contents of a page's mermaid code blocks.
func mermaidBlocks(text string) []string {
	var out []string
	lines := strings.Split(normalizeNewlines(text), "\n")
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "```mermaid" {
			continue
		}
		var b strings.Builder
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != "```"; i++ {
			b.WriteString(lines[i] + "\n")
		}
		out = append(out, b.String())
	}
	return out
}

func normalizeNewlines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
