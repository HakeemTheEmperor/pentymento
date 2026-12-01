// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build !unix

package main

import "os"

// maxRSS is unknown off Unix; the benchmarks run on Linux.
func maxRSS(*os.ProcessState) int64 { return 0 }
