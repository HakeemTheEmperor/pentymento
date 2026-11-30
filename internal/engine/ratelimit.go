// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import (
	"context"
	"io"
	"time"
)

// rateBurst is how far ahead of its rate a limited writer may get: a
// quarter of a second's worth, so writes stay smooth.
const rateBurst = 4

// LimitWriter returns a writer that passes writes to w at no more than
// rate bytes per second on average, by sleeping, so a tool writing into
// it through a pipe is slowed too (targets.<name>.max_rate). A rate of 0
// or less returns w. It stops waiting when ctx ends and returns its error.
func LimitWriter(ctx context.Context, w io.Writer, rate int64) io.Writer {
	if rate <= 0 {
		return w
	}
	return &limitWriter{ctx: ctx, w: w, rate: rate, now: time.Now, sleep: sleepCtx}
}

type limitWriter struct {
	ctx   context.Context
	w     io.Writer
	rate  int64
	start time.Time
	sent  int64
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.start.IsZero() {
		l.start = l.now()
	}
	burst := max(l.rate/rateBurst, 1)
	written := 0
	for len(p) > 0 {
		chunk := p
		if int64(len(chunk)) > burst {
			chunk = chunk[:burst]
		}
		// The time by which the bytes sent so far, this chunk included,
		// may have gone out at the rate.
		due := l.start.Add(time.Duration(float64(l.sent+int64(len(chunk))-burst) / float64(l.rate) * float64(time.Second)))
		if wait := due.Sub(l.now()); wait > 0 {
			if err := l.sleep(l.ctx, wait); err != nil {
				return written, err
			}
		}
		n, err := l.w.Write(chunk)
		written += n
		l.sent += int64(n)
		if err != nil {
			return written, err
		}
		p = p[n:]
	}
	return written, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
