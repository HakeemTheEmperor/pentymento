// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/lock"
)

func TestScheduleState(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tid, _ := f.repo.TargetID("prod-pg")
	if s, err := f.repo.LatestScheduleState(ctx, tid, "backup"); err != nil || s != nil {
		t.Fatalf("no state yet: %v, %v", s, err)
	}
	slot := time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC)
	for _, s := range []ScheduleState{
		{Target: tid, Job: "backup", Generation: 1, Slot: slot, State: ScheduleRunning},
		{Target: tid, Job: "backup", Generation: 1, Slot: slot, State: ScheduleOK, LastSuccess: slot.Add(time.Minute), LastSuccessSlot: slot},
		{Target: tid, Job: "verify", Generation: 1, Slot: slot, State: ScheduleSkipped, Detail: "the agent cannot run verify"},
	} {
		if err := f.repo.PutScheduleState(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	s, err := f.repo.LatestScheduleState(ctx, tid, "backup")
	if err != nil || s.State != ScheduleOK || !s.LastSuccessSlot.Equal(slot) {
		t.Errorf("latest backup state = %+v, %v", s, err)
	}
	if s, err := f.repo.LatestScheduleState(ctx, tid, "verify"); err != nil || s.State != ScheduleSkipped {
		t.Errorf("latest verify state = %+v, %v", s, err)
	}
}

// TestScheduleStateFencing: only the lease holder records schedule state,
// and the newest generation's record is the latest even when an older
// holder's clock runs ahead.
func TestScheduleStateFencing(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tid, _ := f.repo.TargetID("prod-pg")
	old := lock.NewLease(f.be, tid, lock.Holder{Host: "old"}, nil, lock.DefaultLeaseTimings)
	if err := old.Tick(ctx); err != nil || old.Generation() != 1 {
		t.Fatalf("first holder: %v", err)
	}
	slot := time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC)
	if err := f.repo.PutScheduleState(ctx, ScheduleState{Target: tid, Job: "backup", Generation: 1, Slot: slot, State: ScheduleRunning}); err != nil {
		t.Fatal(err)
	}
	if err := old.Release(ctx); err != nil {
		t.Fatal(err)
	}
	next := lock.NewLease(f.be, tid, lock.Holder{Host: "new"}, nil, lock.DefaultLeaseTimings)
	if err := next.Tick(ctx); err != nil || next.Generation() != 2 {
		t.Fatalf("second holder: %v", err)
	}
	if err := f.repo.PutScheduleState(ctx, ScheduleState{Target: tid, Job: "backup", Generation: 2, Slot: slot, State: ScheduleOK}); err != nil {
		t.Fatal(err)
	}
	err := f.repo.PutScheduleState(ctx, ScheduleState{Target: tid, Job: "backup", Generation: 1, Slot: slot.Add(time.Hour), State: ScheduleOK})
	if !errors.Is(err, ErrFenced) {
		t.Fatalf("an old holder's state = %v, want ErrFenced", err)
	}
	// A write that slipped past the check still sorts before the new
	// generation's.
	ahead := time.Now().Add(24 * time.Hour)
	if err := f.repo.putMeta(ctx, scheduleKey(tid, "backup", 1, ahead), ScheduleState{Target: tid, Job: "backup", Generation: 1, State: ScheduleFailed}, backend.PutOptions{IfNotExists: true}); err != nil {
		t.Fatal(err)
	}
	if s, err := f.repo.LatestScheduleState(ctx, tid, "backup"); err != nil || s.Generation != 2 {
		t.Errorf("latest = %+v, %v; want generation 2", s, err)
	}
}
