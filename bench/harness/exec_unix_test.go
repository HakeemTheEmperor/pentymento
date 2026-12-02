// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build unix

package main

import (
	"context"
	"strings"
	"testing"
)

// TestRunFailureSaysWhy: a failed command's error ends with what it wrote
// to stderr, or with its stdout when stderr is empty, as pgBackRest
// reports errors.
func TestRunFailureSaysWhy(t *testing.T) {
	for _, tt := range []struct {
		name, script, want, not string
	}{
		// The error starts with the command, so the stdout it must leave out
		// is written in a form the command does not contain.
		{"stderr", "printf 'step %s\\n' one; echo 'disk full' >&2; exit 3", "disk full", "step one"},
		{"stdout only", "echo 'ERROR: [061]: restore path is not empty'; exit 61", "restore path is not empty", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := run(context.Background(), Cmd{Name: tt.script, Shell: true})
			if err == nil || !strings.Contains(err.Error(), tt.want) || tt.not != "" && strings.Contains(err.Error(), tt.not) {
				t.Errorf("err = %v; want it to contain %q", err, tt.want)
			}
		})
	}
}
