// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

// PROBE: temporary, for the Windows TestNotifyMonitor flake; not to be
// committed.

import (
	"fmt"
	"os"
	"time"
)

func probeLog(format string, args ...any) {
	p := os.Getenv("PENTYM_PROBE_LOG")
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- probe
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(f, "%s pid%d notify "+format+"\n", append([]any{time.Now().Format("15:04:05.000"), os.Getpid()}, args...)...)
}
