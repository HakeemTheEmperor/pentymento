// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package retention

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/lock"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
)

// Message IDs.
const (
	// IDBackupsFailing: a target's last backups failed, so prune kept all
	// its snapshots.
	IDBackupsFailing msg.ID = "PTM-3006"
	// IDIndexIncomplete: a snapshot references a chunk the index does not
	// list, so garbage collection deleted nothing.
	IDIndexIncomplete msg.ID = "PTM-3007"
)

// MinMargin is the least safety margin for packs (PRD 9.1): garbage
// collection never deletes a pack stored more recently, and twice the
// longest backup run raises it.
const MinMargin = 24 * time.Hour

// Prune applies the retention policy (PRD 7.10, SDD 6.6).
type Prune struct {
	// Repo is open and unlocked with a full key slot.
	Repo       *repo.Repository
	Config     *config.Config
	Identity   repo.Identity
	Credential secrets.Ref
	Telemetry  *telemetry.Telemetry
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Notifier reports refusals and the summary; nil reports nothing.
	Notifier *notify.Notifier
}

func (p *Prune) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Plan is what a prune deletes, worked out without changing anything.
type Plan struct {
	Time time.Time `json:"time"`
	// Margin is the pack safety margin used.
	Margin  time.Duration `json:"-"`
	Targets []TargetPlan  `json:"-"`
	// Forget are the snapshot records phase 1 deletes; Logs the WAL
	// segments and oplog batches; Meta the metadata records.
	Forget []repo.Deletion `json:"-"`
	Logs   []repo.Deletion `json:"-"`
	Meta   []repo.Deletion `json:"-"`
	// Journal are the months of journal entries summarised.
	Journal []repo.JournalMonth `json:"-"`
	// GC estimates garbage collection after phase 1.
	GC *repo.GCStats `json:"-"`
}

// Empty reports whether the plan deletes nothing.
func (pl *Plan) Empty() bool {
	return len(pl.Forget) == 0 && len(pl.Logs) == 0 && len(pl.Meta) == 0 && len(pl.Journal) == 0 &&
		(pl.GC == nil || pl.GC.Deleted == 0)
}

// Refused returns the targets whose snapshots were all kept because their
// last backups failed.
func (pl *Plan) Refused() []TargetPlan {
	var out []TargetPlan
	for _, t := range pl.Targets {
		if t.Refused {
			out = append(out, t)
		}
	}
	return out
}

// Plan works out what a prune deletes, including a garbage-collection
// estimate, without changing anything. It reads every snapshot's chunk
// lists, so it needs a full key slot.
func (p *Prune) Plan(ctx context.Context) (*Plan, error) {
	r := p.Repo
	now := p.now().UTC()
	pl := &Plan{Time: now}
	ret := p.Config.Retention
	snaps, err := r.Snapshots(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the snapshots: %w", err)
	}
	targets, err := r.Targets(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the targets: %w", err)
	}
	pins, err := r.Pins(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the pins: %w", err)
	}
	byTarget := map[string][]repo.Snapshot{}
	var longest time.Duration
	for _, s := range snaps {
		byTarget[s.Target] = append(byTarget[s.Target], s)
		longest = max(longest, s.End.Sub(s.Start))
	}
	failed, longestFailed, err := p.failedBackups(ctx, byTarget)
	if err != nil {
		return nil, err
	}
	pl.Margin = max(MinMargin, 2*max(longest, longestFailed))

	tids := make([]string, 0, len(targets))
	for tid := range targets {
		tids = append(tids, tid)
	}
	for tid := range byTarget {
		if _, ok := targets[tid]; !ok {
			tids = append(tids, tid) // snapshots of a target without an info record
		}
	}
	sort.Strings(tids)
	remain := map[string]bool{}
	anchors := map[string]time.Time{}
	for _, tid := range tids {
		info := targets[tid]
		verified, err := p.verified(ctx, tid)
		if err != nil {
			return nil, err
		}
		pinned := map[string]bool{}
		for _, s := range byTarget[tid] {
			if pn, ok := pins[s.ID]; ok && pn.Pinned {
				pinned[s.ID] = true
			}
		}
		policy := Policy{Rules: ret.Snapshots.Resolved(), Window: ret.Window(), Location: p.location(info.Name)}
		tp := Evaluate(policy, Target{ID: tid, Name: info.Name, Engine: info.Engine, Snapshots: byTarget[tid],
			Pinned: pinned, Verified: verified, FailedBackups: failed[tid]}, now)
		pl.Targets = append(pl.Targets, tp)
		for _, d := range tp.Decisions {
			if d.Keep() {
				remain[d.Snapshot.ID] = true
			} else {
				pl.Forget = append(pl.Forget, repo.ForgetSnapshot(d.Snapshot))
			}
		}
		logs, err := p.staleLogs(ctx, tid, info.Engine, tp.Anchor)
		if err != nil {
			return nil, err
		}
		pl.Logs = append(pl.Logs, logs...)
		if tp.Anchor != nil {
			anchors[tid] = tp.Anchor.Start
		}
	}
	if pl.Meta, err = r.PlanMetadataTrim(ctx, repo.MetaPolicy{
		Before: now.Add(-ret.Window()), Snapshots: remain, Anchors: anchors, EventsBefore: now.Add(-ret.EventsFor()),
	}); err != nil {
		return nil, fmt.Errorf("plan the metadata to trim: %w", err)
	}
	if pl.Journal, err = r.PlanJournalSummaries(ctx, now.Add(-ret.JournalFor())); err != nil {
		return nil, fmt.Errorf("plan the journal summaries: %w", err)
	}
	ignore := map[string]bool{}
	for _, tp := range pl.Targets {
		for _, s := range tp.Forgotten() {
			ignore[s.ID] = true
		}
	}
	if pl.GC, err = r.GarbageCollect(ctx, repo.GCOptions{Margin: pl.Margin, Now: now, Ignore: ignore, DryRun: true}); err != nil {
		return nil, gcError(err)
	}
	return pl, nil
}

// location is a target's time zone, which its daily to yearly rules count
// in; UTC for a target no longer configured.
func (p *Prune) location(name string) *time.Location {
	if t, ok := p.Config.Targets[name]; ok {
		if loc, err := t.Location(); err == nil {
			return loc
		}
	}
	return time.UTC
}

// verified returns the snapshots of a target with a passed verify run.
func (p *Prune) verified(ctx context.Context, tid string) (map[string]bool, error) {
	results, err := p.Repo.VerifyResults(ctx, tid)
	if err != nil {
		return nil, fmt.Errorf("read the verify results: %w", err)
	}
	out := map[string]bool{}
	for _, v := range results {
		if v.Passed {
			out[v.Snapshot] = true
		}
	}
	return out, nil
}

// failedBackups counts, per target, the backups journaled as failed since
// its newest snapshot, and finds the longest of them.
func (p *Prune) failedBackups(ctx context.Context, byTarget map[string][]repo.Snapshot) (map[string]int, time.Duration, error) {
	newest := map[string]time.Time{}
	var since time.Time
	for tid, ss := range byTarget {
		for _, s := range ss {
			if s.End.After(newest[tid]) {
				newest[tid] = s.End
			}
		}
		if since.IsZero() || newest[tid].Before(since) {
			since = newest[tid]
		}
	}
	out := map[string]int{}
	if since.IsZero() {
		return out, 0, nil
	}
	entries, err := p.Repo.Journal(ctx, since, "")
	if err != nil {
		return nil, 0, fmt.Errorf("read the journal: %w", err)
	}
	var longest time.Duration
	for _, e := range entries {
		if e.Operation != "backup" || e.Result != repo.ResultFailed {
			continue
		}
		longest = max(longest, e.End.Sub(e.Start))
		if n, ok := newest[e.Target]; ok && e.Start.After(n) {
			out[e.Target]++
		}
	}
	return out, longest, nil
}

// staleLogs lists a target's log segments older than its anchor.
func (p *Prune) staleLogs(ctx context.Context, tid, engineName string, anchor *repo.Snapshot) ([]repo.Deletion, error) {
	var out []repo.Deletion
	switch engineName {
	case "postgres":
		segs, err := p.Repo.WALSegments(ctx, tid)
		if err != nil {
			return nil, fmt.Errorf("list the WAL: %w", err)
		}
		out = staleWAL(segs, anchor)
	case "mongodb":
		batches, err := p.Repo.OplogBatches(ctx, tid)
		if err != nil {
			return nil, fmt.Errorf("list the oplog: %w", err)
		}
		out = staleOplog(batches, anchor)
	}
	for i := range out {
		out[i].Target = tid
	}
	return out, nil
}

// Result is what a prune did.
type Result struct {
	*Plan
	// GCDone is the garbage collection that ran.
	GCDone *repo.GCStats
	// StaleLocks is how many stale or released lock records were removed.
	StaleLocks int
	// TempFiles is how many temporary files of interrupted writes were
	// removed.
	TempFiles int
	RunID     string
}

// Run carries out a plan: phase 1 deletes snapshot records, old log
// segments, metadata and journal months without any lock, so capture
// never waits; phase 2 collects garbage under the exclusive lock. It
// journals what it deleted and the bytes freed. When the exclusive lock
// is held elsewhere, phase 1 stands and the error says so; the next run
// collects the garbage.
func (p *Prune) Run(ctx context.Context, pl *Plan) (res *Result, err error) {
	r := p.Repo
	ctx, job := p.Telemetry.StartJob(ctx, "prune", "", "prune")
	res = &Result{Plan: pl, RunID: job.RunID}
	op := r.BeginOperation(p.Identity, "prune", "", job.RunID, p.Credential)
	defer func() { p.notify(ctx, res, err) }()
	defer func() {
		op.Note(res.Summary())
		if jerr := op.Finish(context.WithoutCancel(ctx), repo.ResultOK, scrub(err)); err == nil {
			err = jerr
		}
		job.End(scrub(err))
	}()
	for _, ds := range [][]repo.Deletion{pl.Forget, pl.Logs, pl.Meta} {
		if err := r.Delete(ctx, ds); err != nil {
			return res, err
		}
	}
	if err := r.SummariseJournal(ctx, pl.Journal); err != nil {
		return res, err
	}
	m := lock.NewLocks(r.Backend(), lock.CurrentHolder(p.Identity.User, p.Identity.Host, ""))
	if res.StaleLocks, err = m.RemoveStale(ctx); err != nil {
		return res, fmt.Errorf("remove stale locks: %w", err)
	}
	err = withExclusive(ctx, m, func() error {
		var err error
		res.GCDone, err = r.GarbageCollect(ctx, repo.GCOptions{Margin: pl.Margin, Now: p.now().UTC()})
		if err != nil {
			return err
		}
		// A write in progress may be capture's, which takes no lock: the
		// margin leaves it alone.
		if tc, ok := r.Backend().(backend.TempCleaner); ok {
			if res.TempFiles, err = tc.CleanTemp(ctx, pl.Margin); err != nil {
				return fmt.Errorf("remove temporary files: %w", err)
			}
		}
		return nil
	})
	return res, gcError(err)
}

// notify reports a prune (PRD 7.12): each target whose snapshots were all
// kept because its backups keep failing, as a warning; the summary, as
// info; and a heartbeat ping when it finished.
func (p *Prune) notify(ctx context.Context, res *Result, err error) {
	n := p.Notifier
	if n == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, tp := range res.Refused() {
		n.Raise(ctx, notify.Condition{Event: notify.EventPruneRefused, Target: tp.Name, Severity: notify.Warning, ID: IDBackupsFailing,
			Fact:   fmt.Sprintf("the last %d backups failed, so prune keeps all %d snapshots", tp.FailedBackups, len(tp.Decisions)),
			Impact: "older snapshots are kept until a backup succeeds again, so the repository grows",
			Next:   "pentym backup " + tp.Name + ", and see why the last ones failed"})
	}
	if err != nil {
		return
	}
	n.Raise(ctx, notify.Condition{Event: notify.EventPruneSummary, Severity: notify.Info, Fact: "pruned: " + res.Summary()})
	n.Succeeded(ctx, "prune", "")
}

func withExclusive(ctx context.Context, m *lock.Locks, fn func() error) error {
	l, err := m.AcquireExclusive(ctx)
	if err != nil {
		return err
	}
	stop := l.KeepFresh(ctx, lock.LockRefresh)
	err = fn()
	stop()
	if rerr := l.Release(context.WithoutCancel(ctx)); err == nil {
		err = rerr
	}
	return err
}

// gcError gives an incomplete index its message.
func gcError(err error) error {
	if errors.Is(err, repo.ErrIndexIncomplete) {
		return &msg.Error{Code: msg.ExitIntegrity, Err: err, Message: msg.Message{
			Level: msg.LevelFailed, ID: IDIndexIncomplete,
			Fact:   "garbage collection stopped: " + err.Error(),
			Impact: "no pack was deleted, since what the snapshots use could not be worked out",
			Next:   "pentym repo rebuild-index, then pentym prune again",
		}}
	}
	return err
}

func scrub(err error) error {
	if err == nil {
		return nil
	}
	return secrets.ScrubError(err)
}

// Summary says in one line what the plan or run deletes, for the journal.
func (res *Result) Summary() string {
	if res == nil || res.Plan == nil {
		return ""
	}
	parts := []string{
		fmt.Sprintf("forgot %d %s", len(res.Forget), plural(len(res.Forget), "snapshot", "snapshots")),
		fmt.Sprintf("deleted %d log %s (%s)", len(res.Logs), plural(len(res.Logs), "segment", "segments"), Bytes(sum(res.Logs))),
		fmt.Sprintf("%d metadata %s", len(res.Meta), plural(len(res.Meta), "record", "records")),
		fmt.Sprintf("summarised %d journal %s", len(res.Journal), plural(len(res.Journal), "month", "months")),
	}
	if g := res.GCDone; g != nil {
		parts = append(parts, fmt.Sprintf("deleted %d %s (%s)", g.Deleted, plural(g.Deleted, "pack", "packs"), Bytes(g.DeletedBytes)))
	} else {
		parts = append(parts, "garbage collection did not run")
	}
	if res.TempFiles > 0 {
		parts = append(parts, fmt.Sprintf("removed %d temporary %s of interrupted writes", res.TempFiles, plural(res.TempFiles, "file", "files")))
	}
	return strings.Join(parts, "; ")
}

func sum(ds []repo.Deletion) int64 {
	var n int64
	for _, d := range ds {
		n += d.Size
	}
	return n
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Bytes writes a size in binary units, such as 1.2 GiB.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
