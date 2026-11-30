// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build !windows

package telemetry

import "log/slog"

// OpenEventLog returns no handler: the Event Log is Windows only.
func OpenEventLog(string) (slog.Handler, func() error, error) {
	return nil, func() error { return nil }, nil
}
