// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/lock"
)

// Schedule run states.
const (
	// ScheduleRunning: the run for Slot has started and not yet ended.
	ScheduleRunning = "running"
	// ScheduleOK, ScheduleFailed and ScheduleSkipped: how the slot ended.
	ScheduleOK      = ResultOK
	ScheduleFailed  = ResultFailed
	ScheduleSkipped = ResultSkipped
)

// ScheduleState is where one of a target's scheduled jobs stands (SDD
// 9.2): written by the lease holder when a slot's run starts and when it
// ends, so whichever agent holds the lease next neither repeats nor drops
// a slot.
type ScheduleState struct {
	Target string `json:"target"`
	Job    string `json:"job"`
	// Generation is the writer's capture-lease generation.
	Generation uint64 `json:"generation"`
	// Slot is the scheduled time the record is about; for an after
	// schedule, the slot of the run it followed.
	Slot  time.Time `json:"slot"`
	State string    `json:"state"`
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
	// Detail says why a run failed or was skipped, scrubbed of secrets.
	Detail string `json:"detail,omitempty"`
	// LastSuccess is when the job's newest successful run ended, carried
	// from record to record.
	LastSuccess time.Time `json:"last_success,omitzero"`
	// LastSuccessSlot is the slot of that run.
	LastSuccessSlot time.Time `json:"last_success_slot,omitzero"`
	Host            string    `json:"host"`
	AgentID         string    `json:"agent_id,omitempty"`
}

func schedulePrefix(tid, job string) string { return targetsPrefix + tid + "/schedule/" + job + "/" }

// scheduleKey sorts by lease generation, then by the writer's clock: only
// the lease holder writes, so within a generation one clock orders them.
func scheduleKey(tid, job string, generation uint64, t time.Time) string {
	return fmt.Sprintf("%s%020d-%s-%s", schedulePrefix(tid, job), generation, sortableTime(t), randomHex(4))
}

// PutScheduleState records a scheduled job's state. Like a checkpoint, it
// is refused with ErrFenced when a newer capture-lease generation exists.
func (r *Repository) PutScheduleState(ctx context.Context, s ScheduleState) error {
	current, err := lock.CurrentGeneration(ctx, r.be, s.Target)
	if err != nil {
		return err
	}
	if s.Generation < current {
		return fmt.Errorf("%w (schedule generation %d, lease generation %d)", ErrFenced, s.Generation, current)
	}
	return r.putMeta(ctx, scheduleKey(s.Target, s.Job, s.Generation, r.now()), s, backend.PutOptions{IfNotExists: true})
}

// LatestScheduleState returns a job's newest schedule state, or nil when
// it has never been scheduled.
func (r *Repository) LatestScheduleState(ctx context.Context, tid, job string) (*ScheduleState, error) {
	k, err := r.lastKey(ctx, schedulePrefix(tid, job))
	if err != nil || k == "" {
		return nil, err
	}
	var s ScheduleState
	return &s, r.getMeta(ctx, k, &s)
}
