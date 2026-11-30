// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/scheduler"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// IDScheduleNeedsFullSlot means a target schedules verify, prune or
// check, which read backups, but the agent's key slot cannot read them.
const IDScheduleNeedsFullSlot msg.ID = "PTM-8003"

// JobFunc runs one scheduled job on a target.
type JobFunc func(ctx context.Context, t Target) error

// scheduledOperation is a scheduled run's journal operation, beside the
// entry the job itself writes: scheduled-backup and so on.
func scheduledOperation(job string) string { return "scheduled-" + job }

// checkScheduledJobs refuses schedules this agent's key slot cannot run:
// verify, prune and check read backups, and an agent slot cannot.
func (a *Agent) checkScheduledJobs(cfg *config.Config) error {
	if a.o.Repo.CanRead() || a.o.Repo.Config().Insecure() {
		return nil
	}
	var bad []string
	for _, name := range sortedNames(cfg.Targets) {
		for _, job := range cfg.Targets[name].Schedule.NeedsFullSlot() {
			bad = append(bad, name+" "+job)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return &msg.Error{Code: msg.ExitConfig, Message: msg.Message{
		Level: msg.LevelFailed, ID: IDScheduleNeedsFullSlot,
		Fact:   "the schedule asks the agent to run " + strings.Join(bad, ", ") + ", but its key slot cannot read backups",
		Impact: "verify, prune and check read backups; a write-only agent slot cannot, by design",
		Next:   "remove them from the agent's schedule and run them from cron or CI with a full key slot, or give the agent a full slot with agent.write_only: false",
	}}
}

// scheduleStore keeps a target's schedule state in the repository.
type scheduleStore struct {
	r   *repo.Repository
	tid string
}

func (s scheduleStore) Load(ctx context.Context, job string) (*repo.ScheduleState, error) {
	return s.r.LatestScheduleState(ctx, s.tid, job)
}

func (s scheduleStore) Save(ctx context.Context, st repo.ScheduleState) error {
	return s.r.PutScheduleState(ctx, st)
}

// startSchedules runs the target's schedules while this agent holds its
// lease, and returns a function that stops them and waits. A target
// without schedules runs nothing.
func (a *Agent) startSchedules(ctx context.Context, t Target, log *slog.Logger) (*scheduler.Scheduler, func()) {
	specs, err := t.Config.Schedule.Specs()
	if err == nil && len(specs) == 0 {
		return nil, func() {}
	}
	var loc *time.Location
	if err == nil {
		loc, err = t.Config.Location()
	}
	var s *scheduler.Scheduler
	if err == nil {
		s, err = scheduler.New(a.schedulerOptions(t, specs, loc, log))
	}
	if err != nil {
		// The config was validated when it was loaded, so this is not
		// expected.
		log.Error("the schedule cannot run", "error", err)
		return nil, func() {}
	}
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for sctx.Err() == nil {
			err := s.Run(sctx)
			if err == nil || sctx.Err() != nil {
				return
			}
			// The state could not be read: try again shortly.
			log.Error("the scheduler could not start; trying again", "error", err, "in", captureRetry.String())
			select {
			case <-sctx.Done():
			case <-time.After(captureRetry):
			}
		}
	}()
	return s, func() { cancel(); <-done }
}

func (a *Agent) schedulerOptions(t Target, specs map[string]*scheduler.Spec, loc *time.Location, log *slog.Logger) scheduler.Options {
	runs := map[string]scheduler.RunFunc{}
	for job, fn := range a.o.Jobs {
		runs[job] = func(ctx context.Context) error { return fn(ctx, t) }
	}
	id := repo.CurrentIdentity()
	return scheduler.Options{
		Target: t.Name, TargetID: t.ID, Location: loc, Specs: specs, Runs: runs,
		Limiter: a.heavy, Store: scheduleStore{r: a.o.Repo, tid: t.ID}, Clock: a.o.SchedulerClock,
		Generation: t.Generation, Host: a.o.Host, AgentID: a.id, Log: log,
		Journal: func(job string) func(context.Context, string, error) {
			op := a.o.Repo.BeginOperation(id, scheduledOperation(job), t.ID, "", secrets.Ref{})
			return func(ctx context.Context, result string, err error) {
				if jerr := op.Finish(ctx, result, err); jerr != nil && ctx.Err() == nil {
					log.Warn("could not journal a scheduled run", "job", job, "error", jerr)
				}
			}
		},
		LastBackup: func(ctx context.Context) (time.Time, error) { return LastBackup(ctx, a.o.Repo, t.ID) },
		OnDeadMan:  a.onDeadMan(context.WithoutCancel(a.bgCtx), t),
		Start:      a.o.Repo.Config().Created,
	}
}

// LastBackup returns when a target's newest snapshot ended, or the zero
// time if it has none.
func LastBackup(ctx context.Context, r *repo.Repository, tid string) (time.Time, error) {
	snaps, err := r.Snapshots(ctx)
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for _, s := range snaps {
		if s.Target == tid && s.End.After(last) {
			last = s.End
		}
	}
	return last, nil
}

// heavyJob waits for the agent's heavy-job limit, for work outside the
// scheduler such as forced backups; the returned function releases it.
func (a *Agent) heavyJob(ctx context.Context) (func(), error) {
	if err := a.heavy.Acquire(ctx); err != nil {
		return nil, err
	}
	return a.heavy.Release, nil
}

// scheduleOnly reports whether two target settings differ only in their
// schedule, which the agent applies without restarting capture.
func scheduleOnly(x, y config.Target) bool {
	x.Schedule, y.Schedule = config.Schedule{}, config.Schedule{}
	x.Timezone, y.Timezone = "", ""
	return sameTarget(x, y)
}
