// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Command fuzzall runs every fuzz target in the repository, one after the
// other, for the same time each (PRD 10.1). go test fuzzes one target at a
// time, so a target someone adds would otherwise have to be added to the
// nightly pipeline too.
//
// Usage, from the repository root:
//
//	go run ./internal/devtools/fuzzall [-time 10s]
//
// It runs every target even when one fails, and leaves the input that
// failed in the package's testdata/fuzz, as go test does.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// target is a fuzz target and the package it is in.
type target struct{ pkg, name string }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fuzzall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	each := fs.Duration("time", 10*time.Second, "how long to fuzz each target")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: fuzzall [-time <duration>]")
		return 2
	}
	var list bytes.Buffer
	cmd := exec.Command("go", "test", "-list", "^Fuzz", "./...")
	cmd.Stdout, cmd.Stderr = &list, stderr
	if err := cmd.Run(); err != nil {
		_, _ = fmt.Fprintf(stderr, "fuzzall: list the fuzz targets: %v\n%s", err, list.String())
		return 2
	}
	targets, err := parseList(&list)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fuzzall: %v\n", err)
		return 2
	}
	var failed []target
	for _, t := range targets {
		_, _ = fmt.Fprintf(stdout, "== %s %s for %s\n", t.pkg, t.name, *each)
		cmd := exec.Command("go", "test", "-run", "^$", "-fuzz", "^"+t.name+"$", "-fuzztime", each.String(), t.pkg) // #nosec G204 -- names go test listed
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if err := cmd.Run(); err != nil {
			failed = append(failed, t)
		}
	}
	if len(failed) > 0 {
		for _, t := range failed {
			_, _ = fmt.Fprintf(stdout, "✗ %s %s failed\n", t.pkg, t.name)
		}
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "✓ %d fuzz targets ran for %s each\n", len(targets), *each)
	return 0
}

// parseList reads what go test -list prints: each package's matching names,
// one a line, then a line "ok <package> <time>".
func parseList(r io.Reader) ([]target, error) {
	var out []target
	var names []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "Fuzz") {
			names = append(names, line)
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "ok" {
			continue // such as "? <package> [no test files]"
		}
		for _, n := range names {
			out = append(out, target{pkg: f[1], name: n})
		}
		names = nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(names) > 0 {
		return nil, fmt.Errorf("no package line follows %s", strings.Join(names, ", "))
	}
	if len(out) == 0 {
		return nil, errors.New("there are no fuzz targets")
	}
	return out, nil
}
