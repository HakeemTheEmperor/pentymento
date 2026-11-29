// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/scheduler"
)

// scheduledConfig is testConfig with a backup schedule on every target.
func scheduledConfig(spec string, targets ...string) *config.Config {
	c := testConfig(targets...)
	for n, t := range c.Targets {
		t.Schedule.Backup = spec
		c.Targets[n] = t
	}
	return c
}

// jobLog records the scheduled backups each agent ran.
type jobLog struct {
	mu   sync.Mutex
	runs []string
}

func (l *jobLog) jobs(agent string) map[string]JobFunc {
	return map[string]JobFunc{scheduler.JobBackup: func(_ context.Context, t Target) error {
		l.mu.Lock()
		l.runs = append(l.runs, agent+" "+t.Name)
		l.mu.Unlock()
		return nil
	}}
}

func (l *jobLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.runs)
}

func (l *jobLog) list() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.runs, ", ")
}

// slotAfter is when a new hourly schedule, started at now, first runs:
// the first slot whose jittered time is after now.
func slotAfter(t *testing.T, r *repo.Repository, target string, now time.Time) time.Time {
	t.Helper()
	tid, err := r.TargetID(target)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := scheduler.Parse("every 1h")
	if err != nil {
		t.Fatal(err)
	}
	jit := scheduler.Jitter(tid, time.Hour)
	return spec.Next(now.Add(-jit), time.UTC).Add(jit)
}

func TestScheduledRun(t *testing.T) {
	dir := newRepoDir(t)
	r := openAs(t, dir, nil, "agent")
	h := newHolders(t)
	jl := &jobLog{}
	now := time.Now().UTC()
	clk := scheduler.NewFakeClock(now)
	ag := start(t, Options{Config: scheduledConfig("every 1h", "prod-pg"), Repo: r, Host: "a", OnLease: h.hook("a"),
		Jobs: jl.jobs("a"), SchedulerClock: clk})
	waitFor(t, "the lease", 5*time.Second, func() bool { return h.holder("prod-pg") == "a" })
	waitFor(t, "the schedule", 5*time.Second, func() bool {
		ts := ag.a.Status().Targets
		return len(ts) == 1 && ts[0].Schedule != nil && len(ts[0].Schedule.Jobs) == 1
	})
	slot := slotAfter(t, r, "prod-pg", now)
	if next := ag.a.Status().Targets[0].Schedule.Jobs[0].Next; !next.Equal(slot) {
		t.Errorf("status shows the next run at %s, want %s", next, slot)
	}
	clk.Set(slot)
	waitFor(t, "the scheduled backup", 5*time.Second, func() bool { return jl.count() == 1 })
	tid, _ := r.TargetID("prod-pg")
	waitFor(t, "the schedule state", 5*time.Second, func() bool {
		st, err := r.LatestScheduleState(context.Background(), tid, scheduler.JobBackup)
		return err == nil && st != nil && st.State == repo.ScheduleOK
	})
	ag.stop(t)
	entries, err := r.Journal(context.Background(), time.Time{}, tid)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range entries {
		found = found || e.Operation == "scheduled-backup" && e.Result == repo.ResultOK
	}
	if !found {
		t.Errorf("no scheduled-backup journal entry in %+v", entries)
	}
}

// TestScheduleFailover hands a target to a standby agent after its slot
// ran: the standby neither repeats that slot nor drops the next.
func TestScheduleFailover(t *testing.T) {
	dir := newRepoDir(t)
	h := newHolders(t)
	jl := &jobLog{}
	now := time.Now().UTC()
	clk := scheduler.NewFakeClock(now)
	cfg := scheduledConfig("every 1h", "prod-pg")
	ra := openAs(t, dir, nil, "agent")
	a := start(t, Options{Config: cfg, Repo: ra, Host: "a", OnLease: h.hook("a"), Jobs: jl.jobs("a"), SchedulerClock: clk})
	waitFor(t, "a's lease", 5*time.Second, func() bool { return h.holder("prod-pg") == "a" })
	b := start(t, Options{Config: cfg, Repo: openAs(t, dir, nil, "agent"), Host: "b", OnLease: h.hook("b"), Jobs: jl.jobs("b"), SchedulerClock: clk})
	waitFor(t, "a's schedule", 5*time.Second, func() bool {
		ts := a.a.Status().Targets
		return len(ts) == 1 && ts[0].Schedule != nil
	})
	slot := slotAfter(t, ra, "prod-pg", now)
	clk.Set(slot)
	waitFor(t, "a's backup", 5*time.Second, func() bool { return jl.count() == 1 })
	tid, _ := ra.TargetID("prod-pg")
	waitFor(t, "the recorded run", 5*time.Second, func() bool {
		st, err := ra.LatestScheduleState(context.Background(), tid, scheduler.JobBackup)
		return err == nil && st != nil && st.State == repo.ScheduleOK
	})
	a.stop(t)
	waitFor(t, "b's lease", 5*time.Second, func() bool { return h.holder("prod-pg") == "b" })
	waitFor(t, "b's schedule", 5*time.Second, func() bool {
		ts := b.a.Status().Targets
		return len(ts) == 1 && ts[0].Schedule != nil && len(ts[0].Schedule.Jobs) == 1 && !ts[0].Schedule.Jobs[0].Next.IsZero()
	})
	if n := jl.count(); n != 1 {
		t.Fatalf("after the failover: %s; want the slot run once", jl.list())
	}
	clk.Set(slot.Add(time.Hour))
	waitFor(t, "b's backup at the next slot", 5*time.Second, func() bool { return jl.count() == 2 })
	if got := jl.list(); got != "a prod-pg, b prod-pg" {
		t.Errorf("runs: %s", got)
	}
}

func TestScheduleNeedsFullSlot(t *testing.T) {
	dir := newRepoDir(t)
	cfg := testConfig("prod-pg")
	tg := cfg.Targets["prod-pg"]
	tg.Schedule.Verify = "weekly sun 04:00"
	cfg.Targets["prod-pg"] = tg
	_, err := New(Options{Config: cfg, Repo: openAs(t, dir, nil, "agent")})
	var me *msg.Error
	if !errors.As(err, &me) || me.Message.ID != IDScheduleNeedsFullSlot || !strings.Contains(me.Message.Fact, "prod-pg verify") {
		t.Fatalf("a verify schedule with an agent slot = %v", err)
	}
	// Prune reads every snapshot's chunk lists too.
	pruneCfg := testConfig("prod-pg")
	tg = pruneCfg.Targets["prod-pg"]
	tg.Schedule.Prune = "daily 05:00"
	pruneCfg.Targets["prod-pg"] = tg
	if _, err := New(Options{Config: pruneCfg, Repo: openAs(t, dir, nil, "agent")}); !errors.As(err, &me) ||
		me.Message.ID != IDScheduleNeedsFullSlot || !strings.Contains(me.Message.Fact, "prod-pg prune") {
		t.Errorf("a prune schedule with an agent slot = %v", err)
	}
	// A full slot, allowed by write_only: false, can run it.
	off := false
	cfg.Agent.WriteOnly = &off
	if _, err := New(Options{Config: cfg, Repo: openAs(t, dir, nil, "admin")}); err != nil {
		t.Errorf("a verify schedule with a full slot = %v", err)
	}
	// A reload that adds one is refused too.
	ag := start(t, Options{Config: testConfig("prod-pg"), Repo: openAs(t, dir, nil, "agent")})
	next := testConfig("prod-pg")
	tg = next.Targets["prod-pg"]
	tg.Schedule.Check = "daily 03:00"
	next.Targets["prod-pg"] = tg
	if _, err := ag.a.Reload(context.Background(), next); !errors.As(err, &me) || me.Message.ID != IDScheduleNeedsFullSlot {
		t.Errorf("a reload adding a check schedule = %v", err)
	}
}

// TestReloadReschedules: a reload that changes only a target's schedule
// applies it without restarting capture or giving up the lease.
func TestReloadReschedules(t *testing.T) {
	dir := newRepoDir(t)
	h := newHolders(t)
	var starts atomic.Int32
	capture := func(ctx context.Context, _ Target) error {
		starts.Add(1)
		<-ctx.Done()
		return nil
	}
	clk := scheduler.NewFakeClock(time.Now())
	ag := start(t, Options{Config: scheduledConfig("daily 02:00", "prod-pg"), Repo: openAs(t, dir, nil, "agent"), Host: "a",
		OnLease: h.hook("a"), Capture: capture, SchedulerClock: clk})
	schedule := func() string {
		ts := ag.a.Status().Targets
		if len(ts) != 1 || ts[0].Schedule == nil || len(ts[0].Schedule.Jobs) == 0 {
			return ""
		}
		return ts[0].Schedule.Jobs[0].Schedule
	}
	waitFor(t, "the schedule", 5*time.Second, func() bool { return schedule() == "daily 02:00" })
	res, err := ag.a.Reload(context.Background(), scheduledConfig("every 6h", "prod-pg"))
	if err != nil || strings.Join(res.Rescheduled, ",") != "prod-pg" || len(res.Restarted) != 0 {
		t.Fatalf("reload = %+v, %v", res, err)
	}
	waitFor(t, "the new schedule", 5*time.Second, func() bool { return schedule() == "every 6h" })
	ag.stop(t)
	if n := starts.Load(); n != 1 {
		t.Errorf("capture started %d times, want once", n)
	}
	if h.holder("prod-pg") != "" {
		t.Error("the lease is still held after the stop")
	}
}
