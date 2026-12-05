// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunCancelStopsPipeline: when a command's context ends, the processes
// its script started end too, as a baseline backup's pg_dump | gzip |
// upload must when an overhead measurement's window closes.
func TestRunCancelStopsPipeline(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	script := "sleep 60 >/dev/null 2>&1 & echo $! >" + pidFile + "; wait"
	if _, _, err := run(ctx, Cmd{Name: script, Shell: true}); err == nil {
		t.Fatal("run succeeded; want the cancelled command's error")
	}
	b, err := os.ReadFile(pidFile) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	// The stopped sleep is reaped by init a moment later; until then
	// signal 0 still finds it.
	for deadline := time.Now().Add(5 * time.Second); ; {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the script's child %d still runs after run returned", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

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
