// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// IDBackupOverdue is the dead-man's switch: no successful backup within
// the schedule's allowance (PRD 7.9).
const IDBackupOverdue msg.ID = "PTM-8002"

// deadManRecheck is how often an overdue target's backups are read again,
// so a backup taken outside the schedule clears the alert.
const deadManRecheck = 10 * time.Minute

// idleWake is how long the loop sleeps when nothing is scheduled.
const idleWake = 24 * time.Hour

// Store keeps a target's schedule state in the repository.
type Store interface {
	// Load returns a job's newest state, or nil.
	Load(ctx context.Context, job string) (*repo.ScheduleState, error)
	Save(ctx context.Context, s repo.ScheduleState) error
}

// RunFunc runs one job once.
type RunFunc func(ctx context.Context) error

// JournalFunc starts a journal entry for a job; the returned function
// records how it ended. A skip starts and ends at once.
type JournalFunc func(job string) func(ctx context.Context, result string, err error)

// Options configure one target's scheduler.
type Options struct {
	// Target names the target in logs; TargetID is its repository ID,
	// which fixes its jitter.
	Target, TargetID string
	// Location is the target's time zone.
	Location *time.Location
	// Specs are the target's schedules, by job.
	Specs map[string]*Spec
	// Runs are the jobs this agent can run; a scheduled job without one
	// is skipped, with a journaled reason.
	Runs map[string]RunFunc
	// Limiter is shared by the agent's heavy jobs; nil means no limit.
	Limiter *Limiter
	Store   Store
	Journal JournalFunc
	Clock   Clock
	// Generation is the capture-lease generation this agent holds: only
	// the lease holder runs a target's schedules.
	Generation    uint64
	Host, AgentID string
	Log           *slog.Logger
	// LastBackup returns when the newest successful backup of the target
	// ended, scheduled or not, or the zero time if there is none.
	LastBackup func(ctx context.Context) (time.Time, error)
	// Start is when the dead-man's switch's clock starts if the target
	// has no backup yet, such as when the repository was created; zero
	// means when the scheduler starts.
	Start time.Time
	// OnDeadMan is told when the dead-man's switch fires and when it
	// clears.
	OnDeadMan func(DeadMan)
}

// Scheduler runs one target's schedules (SDD 9.2) while this agent holds
// the target's capture lease.
type Scheduler struct {
	o        Options
	order    []string
	jobs     map[string]*job
	finished chan finished
	running  int

	dm        *DeadMan
	raised    bool
	dmChecked time.Time

	mu     sync.Mutex
	status Status

	// idle, if set, is called each time the loop waits: with the time it
	// waits for and how many runs are in progress. Tests use it.
	idle func(deadline time.Time, running int)
}

type job struct {
	name string
	spec *Spec
	// root is the timed job at the head of an after chain.
	root string
	// interval is the shortest gap between slots, and jit the jitter.
	interval, jit time.Duration
	// handled is the newest slot started or skipped; next the slot after.
	handled, next time.Time
	running       bool
	slot          time.Time
	journal       func(ctx context.Context, result string, err error)
	// last is the newest state recorded.
	last repo.ScheduleState
}

type finished struct {
	job string
	err error
}

// JobStatus is where a scheduled job stands.
type JobStatus struct {
	Job      string `json:"job"`
	Schedule string `json:"schedule"`
	// Next is when the next timed run is due, jitter included.
	Next        time.Time `json:"next,omitzero"`
	Running     bool      `json:"running"`
	LastState   string    `json:"last_state,omitempty"`
	LastSlot    time.Time `json:"last_slot,omitzero"`
	LastSuccess time.Time `json:"last_success,omitzero"`
}

// Status is a target's schedules.
type Status struct {
	Jobs []JobStatus `json:"jobs"`
	// BackupOverdue is the dead-man's switch.
	BackupOverdue bool `json:"backup_overdue"`
}

// New checks the schedules and prepares a scheduler.
func New(o Options) (*Scheduler, error) {
	if o.Clock == nil {
		o.Clock = SystemClock
	}
	if o.Location == nil {
		o.Location = time.UTC
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	s := &Scheduler{o: o, jobs: map[string]*job{}}
	for _, name := range Jobs {
		if spec := o.Specs[name]; spec != nil {
			s.order = append(s.order, name)
			s.jobs[name] = &job{name: name, spec: spec}
		}
	}
	for _, j := range s.jobs {
		root, seen := j, map[string]bool{}
		for root.spec.After() != "" {
			if seen[root.name] {
				return nil, fmt.Errorf("the schedules of %s run after each other in a loop", j.name)
			}
			seen[root.name] = true
			parent, ok := s.jobs[root.spec.After()]
			if !ok {
				return nil, fmt.Errorf("%s runs after %s, which has no schedule", j.name, root.spec.After())
			}
			root = parent
		}
		j.root = root.name
	}
	s.finished = make(chan finished, len(s.jobs))
	return s, nil
}

// Status returns where the target's schedules stand.
func (s *Scheduler) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	st.Jobs = slices.Clone(st.Jobs)
	return st
}

// Run runs the schedules until ctx ends. Runs in progress are cancelled
// with it; their slots stay recorded as running, so the next lease holder
// runs them again if it is still within the grace window.
func (s *Scheduler) Run(ctx context.Context) error {
	now := s.o.Clock.Now()
	for _, name := range s.order {
		j := s.jobs[name]
		st, err := s.o.Store.Load(ctx, name)
		if err != nil {
			return fmt.Errorf("read the schedule state of %s: %w", name, err)
		}
		if st != nil {
			j.last = *st
		}
	}
	s.measure(now)
	s.startDeadMan(ctx, now)
	for _, name := range s.order {
		if j := s.jobs[name]; j.spec.After() == "" {
			s.resume(ctx, j, now)
		}
	}
	for _, name := range s.order {
		if j := s.jobs[name]; j.spec.After() != "" {
			s.resumeAfter(ctx, j, now)
		}
	}
	for {
		deadline := s.wake(now)
		s.publish()
		if s.idle != nil {
			s.idle(deadline, s.running)
		}
		select {
		case <-ctx.Done():
			s.stop(ctx)
			return nil
		case <-s.o.Clock.At(deadline):
		case f := <-s.finished:
			s.done(ctx, f)
		}
		now = s.o.Clock.Now()
		s.tick(ctx, now)
	}
}

// measure fixes each job's interval (its own, or its chain's root's
// shortest) and jitter for this run of the scheduler.
func (s *Scheduler) measure(now time.Time) {
	for _, j := range s.jobs {
		j.interval, _ = s.jobs[j.root].spec.Interval(now, s.o.Location)
		j.jit = Jitter(s.o.TargetID, j.interval)
	}
}

// resume picks up a timed job from its recorded state when the scheduler
// starts: a slot missed while no agent ran it runs once if it is still
// within the grace window, and a run the previous holder did not finish
// runs again on the same terms.
func (s *Scheduler) resume(ctx context.Context, j *job, now time.Time) {
	jit := j.jit
	if j.last.State == "" {
		// Never scheduled: start from now, not from the past.
		j.handled = now.Add(-jit)
		j.next = j.spec.Next(j.handled, s.o.Location)
		return
	}
	j.handled = j.last.Slot
	j.next = j.spec.Next(j.handled, s.o.Location)
	interrupted := j.last.State == repo.ScheduleRunning
	if s.due(j, now) || !interrupted {
		s.tick(ctx, now)
		return
	}
	// No later slot is due: the interrupted one is the newest.
	slot := j.last.Slot
	if late := now.Sub(slot.Add(jit)); late > Grace(j.interval) {
		s.skip(ctx, j, slot, fmt.Sprintf("the run due at %s did not finish (the agent running it stopped) and is now %s late, past the grace window; the next run is at %s",
			stamp(slot.Add(jit)), late.Round(time.Second), stamp(j.next.Add(jit))))
		return
	}
	s.o.Log.Info("running again a scheduled run that did not finish", "target", s.o.Target, "job", j.name, "slot", slot)
	s.start(ctx, j, slot)
}

// resumeAfter runs an after job that its parent's newest success has not
// yet been followed by, if that success is within the grace window.
func (s *Scheduler) resumeAfter(ctx context.Context, j *job, now time.Time) {
	p := s.jobs[j.spec.After()]
	ps := p.last.LastSuccessSlot
	if ps.IsZero() || p.running {
		return
	}
	if j.last.State != "" && !j.last.Slot.Before(ps) && j.last.State != repo.ScheduleRunning {
		return
	}
	if now.Sub(p.last.LastSuccess) > Grace(j.interval) {
		return
	}
	s.start(ctx, j, ps)
}

// due reports whether a timed job's next slot is due.
func (s *Scheduler) due(j *job, now time.Time) bool {
	return !j.next.IsZero() && !j.next.Add(j.jit).After(now)
}

// tick handles every due slot and the dead-man's switch.
func (s *Scheduler) tick(ctx context.Context, now time.Time) {
	for _, name := range s.order {
		j := s.jobs[name]
		if j.spec.After() != "" || !s.due(j, now) {
			continue
		}
		slot, next := s.dueSlot(j, now)
		j.next = next
		if slot.IsZero() {
			continue
		}
		jit := j.jit
		late := now.Sub(slot.Add(jit))
		switch {
		case late > Grace(j.interval):
			s.skip(ctx, j, slot, fmt.Sprintf("the run due at %s was missed and is now %s late, past the grace window; the next run is at %s",
				stamp(slot.Add(jit)), late.Round(time.Second), stamp(next.Add(jit))))
		case j.running:
			s.skip(ctx, j, slot, fmt.Sprintf("the run due at %s was skipped: the run for %s is still running", stamp(slot.Add(jit)), stamp(j.slot)))
		default:
			s.start(ctx, j, slot)
		}
	}
	s.checkDeadMan(ctx, now)
}

// dueSlot returns the newest slot of j that is due by now and was not
// handled yet (zero if none), and the slot after it. Only that slot can
// run: older missed ones are never replayed.
func (s *Scheduler) dueSlot(j *job, now time.Time) (slot, next time.Time) {
	jit := j.jit
	from := j.handled
	// Slots older than the grace window never run, so there is no need to
	// walk through them one by one.
	if floor := now.Add(-(MaxGrace + jit + j.interval)); from.Before(floor) {
		from = floor
	}
	n := j.spec.Next(from, s.o.Location)
	for !n.IsZero() && !n.Add(jit).After(now) {
		slot = n
		n = j.spec.Next(n, s.o.Location)
	}
	if !slot.IsZero() {
		j.handled = slot
	}
	return slot, n
}

// start records a slot's run as started, then runs it in the background,
// waiting for the agent's heavy-job limit.
func (s *Scheduler) start(ctx context.Context, j *job, slot time.Time) {
	j.handled = maxTime(j.handled, slot)
	run := s.o.Runs[j.name]
	if run == nil {
		s.skip(ctx, j, slot, fmt.Sprintf("the agent cannot run %s: pentym %s is not available in this version", j.name, j.name))
		return
	}
	now := s.o.Clock.Now()
	st := s.record(j, slot, repo.ScheduleRunning)
	st.Start = now
	if err := s.o.Store.Save(ctx, st); err != nil {
		// Running without the record could repeat the slot after a
		// failover, so it does not run.
		s.o.Log.Error("could not record a scheduled run's start, so it does not run", "target", s.o.Target, "job", j.name, "error", err)
		s.o.Journal(j.name)(ctx, repo.ResultFailed, fmt.Errorf("could not record the scheduled run's start: %w", err))
		return
	}
	j.last, j.running, j.slot = st, true, slot
	j.journal = s.o.Journal(j.name)
	s.running++
	s.o.Log.Info("scheduled run starting", "target", s.o.Target, "job", j.name, "slot", slot)
	go func() {
		s.finished <- finished{job: j.name, err: s.exec(ctx, run)}
	}()
}

// exec runs a job within the heavy-job limit, turning a panic into an
// error.
func (s *Scheduler) exec(ctx context.Context, run RunFunc) (err error) {
	if s.o.Limiter != nil {
		if err := s.o.Limiter.Acquire(ctx); err != nil {
			return err
		}
		defer s.o.Limiter.Release()
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("the run panicked: %v\n%s", p, debug.Stack())
		}
	}()
	return run(ctx)
}

// done records a finished run and starts the jobs that run after it.
func (s *Scheduler) done(ctx context.Context, f finished) {
	j := s.jobs[f.job]
	s.running--
	j.running = false
	stopping := ctx.Err() != nil
	if f.err != nil && stopping {
		// Stopping: the slot stays recorded as running, so the next
		// holder may run it again.
		j.journal(context.WithoutCancel(ctx), repo.ResultFailed, errors.New("the agent stopped before the scheduled run finished"))
		return
	}
	ctx = context.WithoutCancel(ctx) // a run that finished is recorded, even while stopping
	now := s.o.Clock.Now()
	result := repo.ScheduleOK
	if f.err != nil {
		result = repo.ScheduleFailed
	}
	st := s.record(j, j.slot, result)
	st.Start, st.End = j.last.Start, now
	if f.err != nil {
		st.Detail = secrets.Scrub(f.err.Error())
		s.o.Log.Error("scheduled run failed", "target", s.o.Target, "job", j.name, "slot", j.slot, "error", f.err)
	} else {
		st.LastSuccess, st.LastSuccessSlot = now, j.slot
		s.o.Log.Info("scheduled run finished", "target", s.o.Target, "job", j.name, "slot", j.slot)
	}
	if err := s.o.Store.Save(ctx, st); err != nil {
		s.o.Log.Error("could not record how a scheduled run ended", "target", s.o.Target, "job", j.name, "error", err)
	}
	j.last = st
	j.journal(ctx, result, f.err)
	if f.err != nil || stopping {
		// While stopping, the jobs that follow are left to the next
		// holder, which runs them if still within the grace window.
		return
	}
	if j.name == JobBackup {
		s.backedUp(now)
	}
	for _, name := range s.order {
		d := s.jobs[name]
		if d.spec.After() != j.name {
			continue
		}
		if d.running {
			s.skip(ctx, d, j.slot, fmt.Sprintf("the run after %s was skipped: the previous run of %s is still running", j.name, d.name))
			continue
		}
		s.start(ctx, d, j.slot)
	}
}

// skip journals a slot that does not run, and records it unless a run is
// in progress (whose record must stay the newest).
func (s *Scheduler) skip(ctx context.Context, j *job, slot time.Time, reason string) {
	j.handled = maxTime(j.handled, slot)
	s.o.Log.Warn("scheduled run skipped", "target", s.o.Target, "job", j.name, "reason", reason)
	if !j.running {
		st := s.record(j, slot, repo.ScheduleSkipped)
		st.Start, st.End, st.Detail = s.o.Clock.Now(), s.o.Clock.Now(), reason
		if err := s.o.Store.Save(ctx, st); err != nil {
			s.o.Log.Error("could not record a skipped run", "target", s.o.Target, "job", j.name, "error", err)
		} else {
			j.last = st
		}
	}
	s.o.Journal(j.name)(ctx, repo.ResultSkipped, errors.New(reason))
}

// record is a new state record for j, carrying its last success.
func (s *Scheduler) record(j *job, slot time.Time, state string) repo.ScheduleState {
	return repo.ScheduleState{
		Target: s.o.TargetID, Job: j.name, Generation: s.o.Generation, Slot: slot, State: state,
		LastSuccess: j.last.LastSuccess, LastSuccessSlot: j.last.LastSuccessSlot,
		Host: s.o.Host, AgentID: s.o.AgentID,
	}
}

// stop waits for the runs in progress, which ctx's end cancels.
func (s *Scheduler) stop(ctx context.Context) {
	for s.running > 0 {
		s.done(ctx, <-s.finished)
	}
}

// wake is when the loop must next look at the clock.
func (s *Scheduler) wake(now time.Time) time.Time {
	w := now.Add(idleWake)
	for _, j := range s.jobs {
		if j.spec.After() == "" && !j.next.IsZero() {
			w = minTime(w, j.next.Add(j.jit))
		}
	}
	if s.dm != nil {
		if s.raised {
			w = minTime(w, s.dmChecked.Add(deadManRecheck))
		} else {
			w = minTime(w, s.dm.Deadline.Add(time.Second))
		}
	}
	return w
}

// startDeadMan starts the dead-man's switch for a timed backup schedule.
func (s *Scheduler) startDeadMan(ctx context.Context, now time.Time) {
	j := s.jobs[JobBackup]
	if j == nil || j.spec.After() != "" {
		return
	}
	since := s.lastBackup(ctx, j)
	if since.IsZero() {
		since = s.o.Start
	}
	if since.IsZero() {
		since = now
	}
	s.dm = CheckDeadMan(j.spec, s.o.Location, since, now)
	s.dmChecked = now
	s.checkDeadMan(ctx, now)
}

// lastBackup is the newest successful backup's end: from the repository's
// snapshots, or the schedule's record, whichever is newer.
func (s *Scheduler) lastBackup(ctx context.Context, j *job) time.Time {
	t := j.last.LastSuccess
	if s.o.LastBackup != nil {
		lb, err := s.o.LastBackup(ctx)
		if err != nil {
			s.o.Log.Warn("could not read the newest backup for the dead-man's switch", "target", s.o.Target, "error", err)
		}
		t = maxTime(t, lb)
	}
	return t
}

// checkDeadMan fires the dead-man's switch once its deadline passes and
// no newer backup has appeared; while it is fired, it looks for one every
// deadManRecheck.
func (s *Scheduler) checkDeadMan(ctx context.Context, now time.Time) {
	if s.dm == nil || !now.After(s.dm.Deadline) {
		return
	}
	if s.raised && now.Sub(s.dmChecked) < deadManRecheck {
		return
	}
	s.dmChecked = now
	if since := s.lastBackup(ctx, s.jobs[JobBackup]); since.After(s.dm.Since) {
		s.dm = CheckDeadMan(s.jobs[JobBackup].spec, s.o.Location, since, now)
	}
	s.dm.Overdue = now.After(s.dm.Deadline)
	switch {
	case s.dm.Overdue && !s.raised:
		s.raised = true
		s.o.Log.Error("no successful backup within the schedule's allowance", "id", string(IDBackupOverdue), "target", s.o.Target,
			"last_backup", s.dm.Since, "allowance", s.dm.After.String())
		if s.o.OnDeadMan != nil {
			s.o.OnDeadMan(*s.dm)
		}
	case !s.dm.Overdue && s.raised:
		s.cleared()
	}
}

// backedUp restarts the dead-man's switch after a successful backup.
func (s *Scheduler) backedUp(now time.Time) {
	if s.dm == nil {
		return
	}
	s.dm = CheckDeadMan(s.jobs[JobBackup].spec, s.o.Location, now, now)
	if s.raised {
		s.cleared()
	}
}

func (s *Scheduler) cleared() {
	s.raised = false
	s.o.Log.Info("a successful backup exists again; the dead-man's switch has cleared", "target", s.o.Target)
	if s.o.OnDeadMan != nil {
		s.o.OnDeadMan(*s.dm)
	}
}

// publish copies the loop's state for Status.
func (s *Scheduler) publish() {
	st := Status{BackupOverdue: s.raised}
	for _, name := range s.order {
		j := s.jobs[name]
		js := JobStatus{Job: name, Schedule: j.spec.String(), Running: j.running,
			LastState: j.last.State, LastSlot: j.last.Slot, LastSuccess: j.last.LastSuccess}
		if !j.next.IsZero() {
			js.Next = j.next.Add(j.jit)
		}
		st.Jobs = append(st.Jobs, js)
	}
	s.mu.Lock()
	s.status = st
	s.mu.Unlock()
}

func stamp(t time.Time) string { return t.Format("2006-01-02 15:04:05 MST") }

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
