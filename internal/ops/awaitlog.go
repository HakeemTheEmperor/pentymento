// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// EventLogWait is how long a restore to before an event waits for the log
// holding the event to be stored: three times the 10 seconds capture
// takes to store what it read (PRD 9.1).
const EventLogWait = 30 * time.Second

// awaitLogPoll is how often AwaitLog looks at what is stored.
const awaitLogPoll = time.Second

// AwaitLog waits until the target's stored log holds the entry at pos, an
// event's position, for up to wait. The agent alerts as soon as it sees an
// event, and stores the log holding it seconds later, so a restore can
// come before the log it replays. onWait is called once if it has to wait.
//
// Running out of time is not an error: planning the restore then explains
// what can be reached.
func AwaitLog(ctx context.Context, r *repo.Repository, tid, engineName string, pos engine.Position, wait time.Duration, onWait func()) error {
	deadline := time.Now().Add(wait)
	for waited := false; ; waited = true {
		stored, err := logHolds(ctx, r, tid, engineName, pos)
		if err != nil || stored || !time.Now().Before(deadline) {
			return err
		}
		if !waited {
			onWait()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(awaitLogPoll):
		}
	}
}

// logHolds reports whether the newest stored log reaches the entry at pos.
// A position it cannot read is left to planning to refuse.
func logHolds(ctx context.Context, r *repo.Repository, tid, engineName string, pos engine.Position) (bool, error) {
	if engineName == "mongodb" {
		ts, ok := oplogTS(string(pos))
		if !ok {
			return true, nil
		}
		batches, err := r.OplogBatches(ctx, tid)
		if err != nil {
			return false, err
		}
		for _, b := range batches {
			if !b.Last.Less(ts) {
				return true, nil
			}
		}
		return false, nil
	}
	lsn, ok := pointLSN(pos)
	if !ok {
		return true, nil
	}
	segs, err := r.WALSegments(ctx, tid)
	if err != nil {
		return false, err
	}
	all, err := r.Snapshots(ctx)
	if err != nil {
		return false, err
	}
	var snaps []repo.Snapshot
	for _, s := range all {
		if s.Target == tid {
			snaps = append(snaps, s)
		}
	}
	// WAL ending at the position does not hold the record that starts
	// there, and Postgres stops replay only on reaching the record.
	for _, run := range layoutWAL(snaps, segs, nil).runs {
		if run.end > lsn {
			return true, nil
		}
	}
	return false, nil
}
