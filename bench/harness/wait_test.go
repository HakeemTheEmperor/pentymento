// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWaitForReturnsOnceReady(t *testing.T) {
	n := 0
	err := waitFor(context.Background(), "a test", time.Second, time.Millisecond, func() error {
		if n++; n < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	if err != nil || n != 3 {
		t.Fatalf("waitFor = %v after %d checks, want nil after 3", err, n)
	}
}

// A timeout says what was awaited and why it never became ready, so a
// failed run explains itself.
func TestWaitForTimeoutKeepsTheReason(t *testing.T) {
	err := waitFor(context.Background(), "the archive", 20*time.Millisecond, time.Millisecond, func() error {
		return errors.New("last archived 0000000100000000000000AA")
	})
	if err == nil || !strings.Contains(err.Error(), "the archive") || !strings.Contains(err.Error(), "0000000100000000000000AA") {
		t.Fatalf("waitFor = %v, want a timeout naming the wait and the last reason", err)
	}
}
