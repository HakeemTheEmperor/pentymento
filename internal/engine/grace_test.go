// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// TestWithGrace: the context lives until its parent has been done for the
// grace period, or until it is cancelled.
func TestWithGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, stop := context.WithCancel(t.Context())
		gctx, cancel := WithGrace(parent, 20*time.Second)
		defer cancel()
		time.Sleep(time.Hour)
		if gctx.Err() != nil {
			t.Fatal("ended while its parent runs")
		}
		stop()
		start := time.Now()
		time.Sleep(19 * time.Second)
		if gctx.Err() != nil {
			t.Fatal("ended before the grace period")
		}
		<-gctx.Done()
		if took := time.Since(start); took != 20*time.Second {
			t.Errorf("ended %s after its parent", took)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		parent, stop := context.WithCancel(t.Context())
		gctx, cancel := WithGrace(parent, 20*time.Second)
		stop()
		synctest.Wait()
		cancel()
		if gctx.Err() == nil {
			t.Error("cancel did not end it during the grace period")
		}
	})
}
