// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build unix

package main

import (
	"os"
	"syscall"
)

// maxRSS is a finished process's peak resident set in bytes: Linux
// reports getrusage's ru_maxrss in kilobytes.
func maxRSS(ps *os.ProcessState) int64 {
	if ru, ok := ps.SysUsage().(*syscall.Rusage); ok {
		return int64(ru.Maxrss) * 1024
	}
	return 0
}
