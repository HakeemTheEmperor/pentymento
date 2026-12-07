// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Cmd is one command the harness runs.
type Cmd struct {
	Name string
	Args []string
	// User runs it as that system user (through runuser), such as
	// postgres or bench; empty runs it as the harness.
	User string
	Env  []string
	// Shell runs Name as a bash script, for pipelines.
	Shell  bool
	Stdin  io.Reader
	Stdout io.Writer
}

// Measure is what running a command cost.
type Measure struct {
	Seconds    float64 `json:"seconds"`
	CPUSeconds float64 `json:"cpu_seconds"`
	// PeakRSS is the largest resident set of the command and the
	// children it waited for, in bytes (getrusage's maximum RSS).
	PeakRSS int64 `json:"peak_rss_bytes"`
}

// argv is the command line, wrapped for its user.
func (c Cmd) argv() []string {
	inner := append([]string{c.Name}, c.Args...)
	if c.Shell {
		inner = []string{"bash", "-o", "pipefail", "-c", c.Name}
	}
	if c.User == "" {
		return inner
	}
	out := []string{"runuser", "-u", c.User, "--", "env"}
	out = append(out, c.Env...)
	return append(out, inner...)
}

func (c Cmd) String() string { return strings.Join(c.argv(), " ") }

// logf writes progress for whoever watches a run.
func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

// run runs a command to its end and measures it. Its output is returned
// unless Stdout takes it; stderr is kept for errors. When ctx ends, every
// process the command started is stopped, not only the first: bash does
// not pass SIGTERM on to a pipeline, which would otherwise run on.
func run(ctx context.Context, c Cmd) (string, Measure, error) {
	argv := c.argv()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- the harness's own commands
	ownGroup(cmd)
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 30 * time.Second
	if c.User == "" {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	cmd.Stdin = c.Stdin
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	}
	cmd.Stderr = &errb
	start := time.Now()
	err := cmd.Run()
	m := Measure{Seconds: time.Since(start).Seconds()}
	if ps := cmd.ProcessState; ps != nil {
		m.CPUSeconds = (ps.UserTime() + ps.SystemTime()).Seconds()
		m.PeakRSS = maxRSS(ps)
	}
	if err != nil {
		// Some tools report errors on stdout (pgBackRest with
		// log-level-console): say what either stream ended with.
		why := errb.String()
		if strings.TrimSpace(why) == "" && c.Stdout == nil {
			why = out.String()
		}
		return out.String(), m, fmt.Errorf("%s: %w: %s", c.Name, err, tail(why, 2000))
	}
	return out.String(), m, nil
}

// must runs a command and returns its trimmed output.
func must(ctx context.Context, c Cmd) (string, error) {
	out, _, err := run(ctx, c)
	return strings.TrimSpace(out), err
}

// start starts a long-running command, such as the agent; stop it with
// the returned function, which sends SIGTERM and waits.
func start(ctx context.Context, c Cmd, logFile string) (func() error, error) {
	argv := c.argv()
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the harness's own commands
	if c.User == "" {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	f, err := os.Create(logFile) // #nosec G304 -- the run's own log
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = f, f
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var once sync.Once
	var stopErr error
	// stop signals the whole group: runuser and the command it started.
	stop := func() error {
		once.Do(func() {
			logf("stopping %s", filepath.Base(c.Name))
			_ = signalGroup(cmd, syscall.SIGTERM)
			select {
			case err := <-done:
				stopErr = ignoreSignal(err)
			case <-time.After(60 * time.Second):
				_ = signalGroup(cmd, syscall.SIGKILL)
				err := <-done
				stopErr = fmt.Errorf("%s did not stop within 60 s and was killed: %v", c.Name, err)
			}
			_ = f.Close()
		})
		return stopErr
	}
	go func() {
		<-ctx.Done()
		_ = signalGroup(cmd, syscall.SIGTERM)
	}()
	return stop, nil
}

// ignoreSignal treats an exit by SIGTERM as a clean stop.
func ignoreSignal(err error) error {
	if ee, ok := err.(*exec.ExitError); ok && !ee.Exited() {
		return nil
	}
	return err
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// final is an error that ends a wait at once: what it waits for can no
// longer happen.
type final struct{ error }

// stopWaiting marks err as final for waitFor.
func stopWaiting(err error) error { return final{err} }

// waitFor calls check every interval until it returns nil, for at most
// limit. A wait is never silent: it logs what it waits for, every minute
// what still stands in the way, and on timeout the last reason.
func waitFor(ctx context.Context, what string, limit, interval time.Duration, check func() error) error {
	start := time.Now()
	deadline, note := start.Add(limit), start.Add(time.Minute)
	logf("waiting for %s", what)
	for {
		err := check()
		if err == nil {
			logf("  ready after %s", time.Since(start).Round(time.Second))
			return nil
		}
		var stop final
		if errors.As(err, &stop) {
			return fmt.Errorf("waiting for %s: %w", what, stop.error)
		}
		now := time.Now()
		if now.After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s: %w", limit, what, err)
		}
		if now.After(note) {
			logf("  still waiting for %s after %s: %v", what, now.Sub(start).Round(time.Second), err)
			note = now.Add(time.Minute)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
