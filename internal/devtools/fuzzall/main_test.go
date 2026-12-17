// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"io"
	"slices"
	"strings"
	"testing"
)

func TestParseList(t *testing.T) {
	got, err := parseList(strings.NewReader("FuzzA\nFuzzB\nok  \texample.com/one\t0.01s\n" +
		"ok  \texample.com/none\t0.01s\n?   \texample.com/untested\t[no test files]\nFuzzC\nok  \texample.com/two\t0.02s\n"))
	want := []target{{"example.com/one", "FuzzA"}, {"example.com/one", "FuzzB"}, {"example.com/two", "FuzzC"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("parseList = %v, %v; want %v", got, err, want)
	}
	// Running nothing must not pass for running everything.
	for _, in := range []string{"", "ok  \texample.com/none\t0.01s\n", "FuzzA\n"} {
		if got, err := parseList(strings.NewReader(in)); err == nil {
			t.Errorf("parseList(%q) = %v, want an error", in, got)
		}
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{"-time", "soon"}, {"extra"}} {
		if code := run(args, io.Discard, io.Discard); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
	}
}
