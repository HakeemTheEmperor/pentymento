// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import (
	"context"
	"time"
)

// WithGrace returns a context that outlives ctx by up to grace: work in
// progress when capture is told to stop, such as storing a segment, gets
// that long to finish rather than being abandoned (PRD 7.14). Call cancel
// when the work is done.
func WithGrace(ctx context.Context, grace time.Duration) (gctx context.Context, cancel context.CancelFunc) {
	gctx, gcancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-timer.C:
			gcancel()
		case <-gctx.Done():
		}
	})
	return gctx, func() {
		stop()
		gcancel()
	}
}
