// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// fakeClock advances only when the writer sleeps.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return nil
}

func TestLimitWriter(t *testing.T) {
	var buf bytes.Buffer
	clock := &fakeClock{t: time.Unix(0, 0)}
	l := LimitWriter(context.Background(), &buf, 1000).(*limitWriter)
	l.now, l.sleep = clock.now, clock.sleep
	data := bytes.Repeat([]byte("x"), 10_000)
	for i := 0; i < len(data); i += 300 {
		if _, err := l.Write(data[i:min(i+300, len(data))]); err != nil {
			t.Fatal(err)
		}
	}
	if buf.Len() != len(data) {
		t.Fatalf("wrote %d bytes", buf.Len())
	}
	// 10,000 bytes at 1,000 a second, less the first burst: 9.75 s.
	if took := clock.t.Sub(time.Unix(0, 0)); took < 9700*time.Millisecond || took > 9800*time.Millisecond {
		t.Errorf("took %s, want about 9.75s", took)
	}
}

func TestLimitWriterOff(t *testing.T) {
	var buf bytes.Buffer
	if LimitWriter(context.Background(), &buf, 0) != &buf {
		t.Error("a rate of 0 wrapped the writer")
	}
}

func TestLimitWriterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	w := LimitWriter(ctx, &buf, 100)
	_, err := w.Write(make([]byte, 1000))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}
