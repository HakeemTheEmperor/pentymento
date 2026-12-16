// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

const awaitTID = "0123456789abcdef"

// TestLogHolds: the log holds an event once what is stored goes past the
// start of its record (Postgres) or includes its entry (MongoDB).
func TestLogHolds(t *testing.T) {
	ctx := context.Background()
	r := newFixture(t).repo
	holds := func(eng string, pos engine.Position, want bool) {
		t.Helper()
		if got, err := logHolds(ctx, r, awaitTID, eng, pos); err != nil || got != want {
			t.Errorf("logHolds(%s, %s) = %v, %v; want %v", eng, pos, got, err, want)
		}
	}
	holds("postgres", "1/0/3000100", false)
	holds("mongodb", "100:1", false)

	if err := r.PutWALPartial(ctx, awaitTID, 1, "000000010000000000000003", 0x3000100, []byte("wal")); err != nil {
		t.Fatal(err)
	}
	holds("postgres", "1/0/30000F8", true)
	holds("postgres", "1/0/3000100", false) // the record starts where the WAL ends
	holds("postgres", "0/3000108", false)
	if err := r.PutWALSegment(ctx, awaitTID, 1, "000000010000000000000003", []byte("wal")); err != nil {
		t.Fatal(err)
	}
	holds("postgres", "1/0/3000100", true)
	holds("postgres", "1/0/4000000", false)

	if err := r.PutOplogBatch(ctx, awaitTID, repo.OplogTS{T: 100, I: 1}, repo.OplogTS{T: 110, I: 3}, []byte("oplog")); err != nil {
		t.Fatal(err)
	}
	holds("mongodb", "110:3", true)
	holds("mongodb", "110:4", false)

	// Planning refuses a position it cannot read; there is no log to wait
	// for.
	holds("postgres", "nonsense", true)
	holds("mongodb", "nonsense", true)
}

// TestAwaitLog: a restore waits for the log holding the event, only as
// long as it must, and gives up without an error.
func TestAwaitLog(t *testing.T) {
	r := newFixture(t).repo
	await := func(ctx context.Context, pos engine.Position) (time.Duration, int, error) {
		waits, start := 0, time.Now()
		err := AwaitLog(ctx, r, awaitTID, "mongodb", pos, EventLogWait, func() { waits++ })
		return time.Since(start), waits, err
	}
	synctest.Test(t, func(t *testing.T) {
		if took, waits, err := await(t.Context(), "200:1"); err != nil || waits != 1 || took != EventLogWait {
			t.Errorf("log never stored: %s, %d waits, %v", took, waits, err)
		}
		go func() {
			time.Sleep(9500 * time.Millisecond)
			if err := r.PutOplogBatch(t.Context(), awaitTID, repo.OplogTS{T: 100, I: 1}, repo.OplogTS{T: 200, I: 1}, []byte("oplog")); err != nil {
				t.Error(err)
			}
		}()
		if took, waits, err := await(t.Context(), "200:1"); err != nil || waits != 1 || took != 10*time.Second {
			t.Errorf("log stored after 9.5 s: %s, %d waits, %v", took, waits, err)
		}
		if took, waits, err := await(t.Context(), "200:1"); err != nil || waits != 0 || took != 0 {
			t.Errorf("log already stored: %s, %d waits, %v", took, waits, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		if took, _, err := await(ctx, "300:1"); !errors.Is(err, context.DeadlineExceeded) || took != 1500*time.Millisecond {
			t.Errorf("cancelled: %s, %v", took, err)
		}
	})
}
