// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const tid = "0123456789abcdef"

// memStore keeps schedule state in memory, fenced like the repository.
type memStore struct {
	mu   sync.Mutex
	gen  uint64
	recs map[string][]repo.ScheduleState
}

func newMemStore() *memStore { return &memStore{recs: map[string][]repo.ScheduleState{}} }

func (m *memStore) Load(_ context.Context, job string) (*repo.ScheduleState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.recs[job]
	if len(r) == 0 {
		return nil, nil
	}
	s := r[len(r)-1]
	return &s, nil
}

func (m *memStore) Save(_ context.Context, s repo.ScheduleState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.Generation < m.gen {
		return repo.ErrFenced
	}
	m.recs[s.Job] = append(m.recs[s.Job], s)
	return nil
}

func (m *memStore) setGen(g uint64) {
	m.mu.Lock()
	m.gen = g
	m.mu.Unlock()
}

func (m *memStore) last(job string) repo.ScheduleState {
	s, _ := m.Load(context.Background(), job)
	if s == nil {
		return repo.ScheduleState{}
	}
	return *s
}

type entry struct {
	job, result, detail string
}

// journal records journal entries.
type journal struct {
	mu      sync.Mutex
	entries []entry
}

func (j *journal) fn(job string) func(context.Context, string, error) {
	return func(_ context.Context, result string, err error) {
		e := entry{job: job, result: result}
		if err != nil {
			e.detail = err.Error()
		}
		j.mu.Lock()
		j.entries = append(j.entries, e)
		j.mu.Unlock()
	}
}

func (j *journal) count(job, result string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := 0
	for _, e := range j.entries {
		if e.job == job && e.result == result {
			n++
		}
	}
	return n
}

func (j *journal) find(job, result string) []entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []entry
	for _, e := range j.entries {
		if e.job == job && e.result == result {
			out = append(out, e)
		}
	}
	return out
}

// runner is a job function that counts its runs and can be held.
type runner struct {
	mu      sync.Mutex
	runs    int
	hold    chan struct{}
	fail    error
	active  atomic.Int32
	maxSeen atomic.Int32
}

func (r *runner) run(ctx context.Context) error {
	n := r.active.Add(1)
	defer r.active.Add(-1)
	for {
		m := r.maxSeen.Load()
		if n <= m || r.maxSeen.CompareAndSwap(m, n) {
			break
		}
	}
	r.mu.Lock()
	r.runs++
	hold, fail := r.hold, r.fail
	r.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fail
}

func (r *runner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs
}

// harness runs one scheduler against a fake clock.
type harness struct {
	t      *testing.T
	clk    *FakeClock
	store  *memStore
	jr     *journal
	s      *Scheduler
	cancel context.CancelFunc
	done   chan error

	mu       sync.Mutex
	deadline time.Time
	running  int
	waits    int
}

type setup struct {
	specs map[string]string
	runs  map[string]RunFunc
	gen   uint64
	loc   *time.Location
	store *memStore
	jr    *journal
	clk   *FakeClock
	lim   *Limiter
	id    string
	// lastBackup is returned for the dead-man's switch.
	lastBackup time.Time
	onDeadMan  func(DeadMan)
}

func start(t *testing.T, now time.Time, su setup) *harness {
	t.Helper()
	if su.store == nil {
		su.store = newMemStore()
	}
	if su.jr == nil {
		su.jr = &journal{}
	}
	if su.clk == nil {
		su.clk = NewFakeClock(now)
	} else {
		su.clk.Set(now)
	}
	if su.gen == 0 {
		su.gen = 1
	}
	if su.id == "" {
		su.id = tid
	}
	su.store.setGen(su.gen)
	specs := map[string]*Spec{}
	for job, text := range su.specs {
		specs[job] = mustParse(t, text)
	}
	h := &harness{t: t, clk: su.clk, store: su.store, jr: su.jr, done: make(chan error, 1)}
	s, err := New(Options{
		Target: "prod", TargetID: su.id, Location: su.loc, Specs: specs, Runs: su.runs,
		Limiter: su.lim, Store: su.store, Journal: su.jr.fn, Clock: su.clk, Generation: su.gen,
		Host: "test", LastBackup: func(context.Context) (time.Time, error) { return su.lastBackup, nil },
		OnDeadMan: su.onDeadMan,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.idle = func(deadline time.Time, running int) {
		h.mu.Lock()
		h.deadline, h.running = deadline, running
		h.waits++
		h.mu.Unlock()
	}
	h.s = s
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- s.Run(ctx) }()
	t.Cleanup(h.stop)
	return h
}

func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	if err := <-h.done; err != nil {
		h.t.Errorf("Run: %v", err)
	}
	h.cancel = nil
}

// settle waits until the loop waits for a time after the clock's, with
// running runs in progress: nothing more happens until the clock moves.
func (h *harness) settle(running int) {
	h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		h.mu.Lock()
		ok := h.waits > 0 && h.deadline.After(h.clk.Now()) && h.running == running
		h.mu.Unlock()
		if ok {
			return
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.t.Fatalf("the scheduler did not settle with %d running (it waits for %s with %d running; clock %s)", running, h.deadline, h.running, h.clk.Now())
}

// to moves the clock and waits for the scheduler to settle.
func (h *harness) to(t time.Time, running int) {
	h.t.Helper()
	h.clk.Set(t)
	h.settle(running)
}

var t0 = time.Date(2026, 5, 1, 1, 0, 0, 0, time.UTC)

func every6hJitter() time.Duration { return Jitter(tid, 6*time.Hour) }

func TestRunsOnSchedule(t *testing.T) {
	jit := every6hJitter()
	r := &runner{}
	h := start(t, t0, setup{specs: map[string]string{JobBackup: "every 6h"}, runs: map[string]RunFunc{JobBackup: r.run}})
	h.settle(0)
	slot := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	if jit > 0 {
		h.to(slot.Add(jit-time.Second), 0)
		if r.count() != 0 {
			t.Fatalf("ran before the jittered slot (jitter %s)", jit)
		}
	}
	h.to(slot.Add(jit), 0)
	if r.count() != 1 {
		t.Fatalf("%d runs at the slot, want 1", r.count())
	}
	st := h.store.last(JobBackup)
	if st.State != repo.ScheduleOK || !st.Slot.Equal(slot) || st.LastSuccessSlot != slot || st.Generation != 1 {
		t.Errorf("state after the run: %+v", st)
	}
	if h.jr.count(JobBackup, repo.ResultOK) != 1 {
		t.Errorf("journal: %+v", h.jr.entries)
	}
	if js := h.s.Status().Jobs; len(js) != 1 || !js[0].Next.Equal(slot.Add(6*time.Hour+jit)) || js[0].LastState != repo.ScheduleOK {
		t.Errorf("status: %+v", js)
	}
	h.to(slot.Add(6*time.Hour+jit), 0)
	if r.count() != 2 {
		t.Errorf("%d runs after two slots, want 2", r.count())
	}
}

func TestFailedRunIsRecorded(t *testing.T) {
	r := &runner{fail: errors.New("connection refused")}
	h := start(t, t0, setup{specs: map[string]string{JobBackup: "every 6h"}, runs: map[string]RunFunc{JobBackup: r.run}})
	h.settle(0)
	h.to(time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC).Add(every6hJitter()), 0)
	st := h.store.last(JobBackup)
	if st.State != repo.ScheduleFailed || st.Detail != "connection refused" || !st.LastSuccess.IsZero() {
		t.Errorf("state: %+v", st)
	}
	if h.jr.count(JobBackup, repo.ResultFailed) != 1 {
		t.Errorf("journal: %+v", h.jr.entries)
	}
}

func TestOverlapSkips(t *testing.T) {
	jit := every6hJitter()
	r := &runner{hold: make(chan struct{})}
	h := start(t, t0, setup{specs: map[string]string{JobBackup: "every 6h"}, runs: map[string]RunFunc{JobBackup: r.run}})
	h.settle(0)
	first := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	h.to(first.Add(jit), 1)
	h.to(first.Add(6*time.Hour+jit), 1)
	if r.count() != 1 {
		t.Fatalf("%d runs while the first was running, want 1", r.count())
	}
	skips := h.jr.find(JobBackup, repo.ResultSkipped)
	if len(skips) != 1 || !strings.Contains(skips[0].detail, "still running") {
		t.Fatalf("skips: %+v", skips)
	}
	// The run in progress stays the newest record.
	if st := h.store.last(JobBackup); st.State != repo.ScheduleRunning || !st.Slot.Equal(first) {
		t.Errorf("state while running: %+v", st)
	}
	close(r.hold)
	h.settle(0)
	h.to(first.Add(12*time.Hour+jit), 0)
	if r.count() != 2 {
		t.Errorf("%d runs, want 2 (one skipped)", r.count())
	}
}

func TestMissedRun(t *testing.T) {
	jit := every6hJitter()
	slot := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// now is when the scheduler starts; the last recorded slot is
		// 00:00.
		now      time.Time
		wantRun  time.Time // the slot run, or zero
		wantSkip bool
	}{
		{"within grace", slot.Add(jit + 2*time.Hour), slot, false},
		{"several missed, runs only the newest", slot.Add(12*time.Hour + jit + time.Hour), slot.Add(12 * time.Hour), false},
		{"past grace", slot.Add(jit + 3*time.Hour + time.Minute), time.Time{}, true},
		{"not yet due", slot.Add(jit - time.Second), time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemStore()
			prev := slot.Add(-6 * time.Hour)
			_ = store.Save(context.Background(), repo.ScheduleState{Target: tid, Job: JobBackup, Generation: 1, Slot: prev, State: repo.ScheduleOK, LastSuccess: prev, LastSuccessSlot: prev})
			r := &runner{}
			h := start(t, tc.now, setup{specs: map[string]string{JobBackup: "every 6h"}, runs: map[string]RunFunc{JobBackup: r.run}, store: store, gen: 2})
			h.settle(0)
			want := 0
			if !tc.wantRun.IsZero() {
				want = 1
			}
			if r.count() != want {
				t.Fatalf("%d runs, want %d", r.count(), want)
			}
			if want == 1 {
				if st := store.last(JobBackup); !st.Slot.Equal(tc.wantRun) || st.State != repo.ScheduleOK {
					t.Errorf("state: %+v, want slot %s ok", st, tc.wantRun)
				}
			}
			skips := h.jr.find(JobBackup, repo.ResultSkipped)
			if tc.wantSkip != (len(skips) == 1) {
				t.Errorf("skips: %+v", skips)
			}
			if tc.wantSkip && !strings.Contains(skips[0].detail, "past the grace window") {
				t.Errorf("skip reason: %s", skips[0].detail)
			}
		})
	}
}

func TestAfterRuns(t *testing.T) {
	jit := every6hJitter()
	backup, prune := &runner{}, &runner{}
	h := start(t, t0, setup{
		specs: map[string]string{JobBackup: "every 6h", JobPrune: "after backup"},
		runs:  map[string]RunFunc{JobBackup: backup.run, JobPrune: prune.run},
	})
	h.settle(0)
	slot := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	h.to(slot.Add(jit), 0)
	if backup.count() != 1 || prune.count() != 1 {
		t.Fatalf("backup ran %d times, prune %d; want 1 each", backup.count(), prune.count())
	}
	if st := h.store.last(JobPrune); st.State != repo.ScheduleOK || !st.Slot.Equal(slot) {
		t.Errorf("prune state: %+v", st)
	}
	// A failed backup is not followed by prune.
	backup.mu.Lock()
	backup.fail = errors.New("disk full")
	backup.mu.Unlock()
	h.to(slot.Add(6*time.Hour+jit), 0)
	if backup.count() != 2 || prune.count() != 1 {
		t.Errorf("after a failed backup: backup ran %d times, prune %d; want 2 and 1", backup.count(), prune.count())
	}
}

func TestAfterResumes(t *testing.T) {
	// The agent stopped after a backup succeeded and before prune ran:
	// the next holder runs prune once.
	store := newMemStore()
	slot := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	end := slot.Add(20 * time.Minute)
	_ = store.Save(context.Background(), repo.ScheduleState{Target: tid, Job: JobBackup, Generation: 1, Slot: slot, State: repo.ScheduleOK, LastSuccess: end, LastSuccessSlot: slot})
	backup, prune := &runner{}, &runner{}
	h := start(t, end.Add(time.Hour), setup{
		specs: map[string]string{JobBackup: "every 6h", JobPrune: "after backup"},
		runs:  map[string]RunFunc{JobBackup: backup.run, JobPrune: prune.run}, store: store, gen: 2,
	})
	h.settle(0)
	if backup.count() != 0 || prune.count() != 1 {
		t.Fatalf("backup ran %d times, prune %d; want 0 and 1", backup.count(), prune.count())
	}
	h.stop()
	// Starting again does not repeat it.
	h2 := start(t, end.Add(2*time.Hour), setup{
		specs: map[string]string{JobBackup: "every 6h", JobPrune: "after backup"},
		runs:  map[string]RunFunc{JobBackup: backup.run, JobPrune: prune.run}, store: store, gen: 3,
	})
	h2.settle(0)
	if prune.count() != 1 {
		t.Errorf("prune ran %d times after a second start, want 1", prune.count())
	}
}

func TestUnavailableJobIsSkipped(t *testing.T) {
	jit := Jitter(tid, 24*time.Hour)
	h := start(t, t0, setup{specs: map[string]string{JobPrune: "daily 02:00"}})
	h.settle(0)
	h.to(time.Date(2026, 5, 1, 2, 0, 0, 0, time.UTC).Add(jit), 0)
	skips := h.jr.find(JobPrune, repo.ResultSkipped)
	if len(skips) != 1 || !strings.Contains(skips[0].detail, "not available") {
		t.Fatalf("skips: %+v", skips)
	}
	if st := h.store.last(JobPrune); st.State != repo.ScheduleSkipped {
		t.Errorf("state: %+v", st)
	}
}

func TestHeavyJobLimit(t *testing.T) {
	// Two targets share the agent's limit; their jobs fall due together.
	lim := NewLimiter(HeavyJobs)
	clk := NewFakeClock(t0)
	shared := &runner{hold: make(chan struct{})}
	a := start(t, t0, setup{specs: map[string]string{JobBackup: "every 1h"}, runs: map[string]RunFunc{JobBackup: shared.run}, lim: lim, clk: clk, id: "aaaa"})
	b := start(t, t0, setup{specs: map[string]string{JobBackup: "every 1h", JobCheck: "every 1h"}, runs: map[string]RunFunc{JobBackup: shared.run, JobCheck: shared.run}, lim: lim, clk: clk, id: "bbbb"})
	a.settle(0)
	b.settle(0)
	clk.Set(t0.Add(time.Hour + 10*time.Minute))
	a.settle(1)
	b.settle(2)
	if got := shared.active.Load(); got != 1 {
		t.Fatalf("%d heavy jobs running at once, want 1", got)
	}
	close(shared.hold)
	a.settle(0)
	b.settle(0)
	if shared.count() != 3 || shared.maxSeen.Load() != 1 {
		t.Errorf("%d runs with at most %d at once; want 3 runs, 1 at a time", shared.count(), shared.maxSeen.Load())
	}
}

// TestFailover hands a target from one agent to the next, as the lease
// moves: a slot is never run twice, and a run cut short is run again.
func TestFailover(t *testing.T) {
	jit := every6hJitter()
	slot := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	specs := map[string]string{JobBackup: "every 6h"}

	t.Run("finished run is not repeated", func(t *testing.T) {
		store, r := newMemStore(), &runner{}
		a := start(t, t0, setup{specs: specs, runs: map[string]RunFunc{JobBackup: r.run}, store: store, gen: 1})
		a.settle(0)
		a.to(slot.Add(jit), 0)
		a.stop()
		b := start(t, slot.Add(jit+time.Minute), setup{specs: specs, runs: map[string]RunFunc{JobBackup: r.run}, store: store, gen: 2})
		b.settle(0)
		if r.count() != 1 {
			t.Fatalf("%d runs of one slot across a failover, want 1", r.count())
		}
		b.to(slot.Add(6*time.Hour+jit), 0)
		if r.count() != 2 {
			t.Errorf("the new holder ran %d times in total by the next slot, want 2", r.count())
		}
	})

	t.Run("interrupted run is run again", func(t *testing.T) {
		store := newMemStore()
		ra := &runner{hold: make(chan struct{})}
		a := start(t, t0, setup{specs: specs, runs: map[string]RunFunc{JobBackup: ra.run}, store: store, gen: 1})
		a.settle(0)
		a.to(slot.Add(jit), 1)
		a.stop() // the lease is lost mid-run
		if st := store.last(JobBackup); st.State != repo.ScheduleRunning {
			t.Fatalf("state after the holder stopped mid-run: %+v", st)
		}
		if n := a.jr.count(JobBackup, repo.ResultFailed); n != 1 {
			t.Errorf("the stopped run was journaled %d times as failed, want 1", n)
		}
		rb := &runner{}
		b := start(t, slot.Add(jit+30*time.Minute), setup{specs: specs, runs: map[string]RunFunc{JobBackup: rb.run}, store: store, gen: 2})
		b.settle(0)
		if rb.count() != 1 {
			t.Fatalf("the new holder ran the interrupted slot %d times, want 1", rb.count())
		}
		if st := store.last(JobBackup); st.State != repo.ScheduleOK || !st.Slot.Equal(slot) || st.Generation != 2 {
			t.Errorf("state: %+v", st)
		}
	})

	t.Run("interrupted run past grace waits for the next slot", func(t *testing.T) {
		store := newMemStore()
		_ = store.Save(context.Background(), repo.ScheduleState{Target: tid, Job: JobBackup, Generation: 1, Slot: slot, State: repo.ScheduleRunning})
		r := &runner{}
		b := start(t, slot.Add(jit+4*time.Hour), setup{specs: specs, runs: map[string]RunFunc{JobBackup: r.run}, store: store, gen: 2})
		b.settle(0)
		if r.count() != 0 {
			t.Fatalf("%d runs, want 0", r.count())
		}
		if s := b.jr.find(JobBackup, repo.ResultSkipped); len(s) != 1 || !strings.Contains(s[0].detail, "did not finish") {
			t.Errorf("skips: %+v", s)
		}
		b.to(slot.Add(6*time.Hour+jit), 0)
		if r.count() != 1 {
			t.Errorf("%d runs by the next slot, want 1", r.count())
		}
	})

	t.Run("old holder is fenced", func(t *testing.T) {
		store, r := newMemStore(), &runner{}
		a := start(t, t0, setup{specs: specs, runs: map[string]RunFunc{JobBackup: r.run}, store: store, gen: 1})
		a.settle(0)
		store.setGen(2) // another agent took the lease
		a.to(slot.Add(jit), 0)
		if r.count() != 0 {
			t.Errorf("a fenced holder ran %d times, want 0", r.count())
		}
	})
}

func TestDeadMan(t *testing.T) {
	var mu sync.Mutex
	var fired []DeadMan
	on := func(d DeadMan) { mu.Lock(); fired = append(fired, d); mu.Unlock() }
	got := func() []DeadMan { mu.Lock(); defer mu.Unlock(); return append([]DeadMan(nil), fired...) }
	r := &runner{fail: errors.New("refused")}
	// Hourly backups: the allowance is 2 h. The last one ended 1 h ago.
	h := start(t, t0, setup{specs: map[string]string{JobBackup: "every 1h"}, runs: map[string]RunFunc{JobBackup: r.run},
		lastBackup: t0.Add(-time.Hour), onDeadMan: on})
	h.settle(0)
	h.to(t0.Add(59*time.Minute), 0)
	if len(got()) != 0 || h.s.Status().BackupOverdue {
		t.Fatalf("fired before the deadline: %+v", got())
	}
	h.to(t0.Add(70*time.Minute), 0)
	if f := got(); len(f) != 1 || !f[0].Overdue || f[0].After != 2*time.Hour {
		t.Fatalf("after the deadline: %+v", f)
	}
	if !h.s.Status().BackupOverdue {
		t.Error("status does not show the overdue backup")
	}
	h.to(t0.Add(3*time.Hour), 0)
	if len(got()) != 1 {
		t.Errorf("fired %d times while overdue, want once", len(got()))
	}
	r.mu.Lock()
	r.fail = nil
	r.mu.Unlock()
	h.to(t0.Add(4*time.Hour+Jitter(tid, time.Hour)), 0) // the 05:00 slot
	if f := got(); len(f) != 2 || f[1].Overdue || h.s.Status().BackupOverdue {
		t.Errorf("after a successful backup: %+v", f)
	}
}

// TestDST runs a daily schedule through both daylight-saving changes, one
// hour at a time, and checks it runs exactly once a day.
func TestDST(t *testing.T) {
	ny := mustLoad(t, "America/New_York")
	for _, tc := range []struct {
		spec  string
		from  time.Time
		days  int
		clock map[int]string
	}{
		{"daily 02:30", time.Date(2026, 3, 6, 12, 0, 0, 0, ny), 4, map[int]string{7: "02:30", 8: "03:30", 9: "02:30", 10: "02:30"}},
		{"30 1 * * *", time.Date(2026, 10, 30, 12, 0, 0, 0, ny), 4, map[int]string{31: "01:30", 1: "01:30", 2: "01:30", 3: "01:30"}},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			r := &runner{}
			h := start(t, tc.from, setup{specs: map[string]string{JobBackup: tc.spec}, runs: map[string]RunFunc{JobBackup: r.run}, loc: ny})
			h.settle(0)
			for now := tc.from; now.Before(tc.from.Add(time.Duration(tc.days) * 24 * time.Hour)); now = now.Add(15 * time.Minute) {
				h.to(now, 0)
			}
			var ran []time.Time
			h.store.mu.Lock()
			for _, st := range h.store.recs[JobBackup] {
				if st.State == repo.ScheduleOK {
					ran = append(ran, st.Slot.In(ny))
				}
			}
			h.store.mu.Unlock()
			if len(ran) != tc.days {
				t.Fatalf("%d runs in %d days: %v", len(ran), tc.days, ran)
			}
			for _, r := range ran {
				if want := tc.clock[r.Day()]; r.Format("15:04") != want {
					t.Errorf("ran on day %d at %s, want %s", r.Day(), r.Format("15:04"), want)
				}
			}
		})
	}
}

func TestNewRejectsBadChains(t *testing.T) {
	for _, tc := range []struct {
		specs map[string]string
		want  string
	}{
		{map[string]string{JobPrune: "after backup"}, "has no schedule"},
		{map[string]string{JobPrune: "after check", JobCheck: "after prune"}, "loop"},
	} {
		specs := map[string]*Spec{}
		for j, s := range tc.specs {
			specs[j] = mustParse(t, s)
		}
		if _, err := New(Options{Specs: specs}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.specs, err, tc.want)
		}
	}
}

func TestStatusLists(t *testing.T) {
	h := start(t, t0, setup{specs: map[string]string{JobBackup: "daily 02:00", JobVerify: "weekly sun 04:00", JobPrune: "after backup"}})
	h.settle(0)
	var jobs []string
	for _, j := range h.s.Status().Jobs {
		jobs = append(jobs, fmt.Sprintf("%s=%s", j.Job, j.Schedule))
	}
	if got := strings.Join(jobs, ","); got != "backup=daily 02:00,verify=weekly sun 04:00,prune=after backup" {
		t.Errorf("status jobs: %s", got)
	}
}

// TestSuccessWhileStopping: a run that succeeds as the agent stops is
// recorded as a success, so it is not repeated, and the job after it is
// left to the next holder, which runs it once.
func TestSuccessWhileStopping(t *testing.T) {
	jit := every6hJitter()
	slot := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)
	specs := map[string]string{JobBackup: "every 6h", JobPrune: "after backup"}
	store, prune := newMemStore(), &runner{}
	release := make(chan struct{})
	backup := func(ctx context.Context) error {
		<-release
		<-ctx.Done()
		return nil // finished just as the agent stopped
	}
	a := start(t, t0, setup{specs: specs, runs: map[string]RunFunc{JobBackup: backup, JobPrune: prune.run}, store: store, gen: 1})
	a.settle(0)
	a.to(slot.Add(jit), 1)
	close(release)
	a.stop()
	if st := store.last(JobBackup); st.State != repo.ScheduleOK || !st.LastSuccessSlot.Equal(slot) {
		t.Fatalf("backup state after stopping: %+v", st)
	}
	if prune.count() != 0 || store.last(JobPrune).State != "" {
		t.Fatalf("prune ran %d times while stopping (state %+v)", prune.count(), store.last(JobPrune))
	}
	b := start(t, slot.Add(jit+time.Minute), setup{specs: specs, runs: map[string]RunFunc{JobBackup: prune.run, JobPrune: prune.run}, store: store, gen: 2})
	b.settle(0)
	if prune.count() != 1 {
		t.Errorf("the next holder ran %d jobs, want only the prune", prune.count())
	}
	if st := store.last(JobPrune); st.State != repo.ScheduleOK || !st.Slot.Equal(slot) {
		t.Errorf("prune state: %+v", st)
	}
}
