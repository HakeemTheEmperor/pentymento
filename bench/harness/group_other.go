// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build !unix

package main

import (
	"os/exec"
	"syscall"
)

// ownGroup does nothing off Unix; the benchmarks run on Linux.
func ownGroup(*exec.Cmd) {}

// signalGroup signals the command alone off Unix.
func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	return cmd.Process.Signal(sig)
}
