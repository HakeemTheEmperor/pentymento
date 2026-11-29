// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package retention

import (
	"fmt"
	"sort"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// Why a snapshot is kept (PRD 7.10, SDD 7.4).
const (
	ReasonLast     = "last"
	ReasonDaily    = "daily"
	ReasonWeekly   = "weekly"
	ReasonMonthly  = "monthly"
	ReasonYearly   = "yearly"
	ReasonWithin   = "within"
	ReasonPinned   = "pinned"
	ReasonAnchor   = "anchor"
	ReasonNewest   = "newest"
	ReasonVerified = "newest verified"
	ReasonFailing  = "backups failing"
)

// FailingBackups is how many backups in a row must fail before prune
// stops deleting a target's older snapshots (PRD 9.1).
const FailingBackups = 3

// Policy is the retention policy for one target.
type Policy struct {
	Rules config.Rules
	// Window is the PITR window.
	Window time.Duration
	// Location is the time zone days, weeks, months and years are
	// counted in.
	Location *time.Location
}

// Target is what policy evaluation knows of one target.
type Target struct {
	ID, Name, Engine string
	Snapshots        []repo.Snapshot
	// Pinned and Verified are snapshot IDs pinned, and with a passed
	// verify run.
	Pinned, Verified map[string]bool
	// FailedBackups is how many backups failed since the newest snapshot.
	FailedBackups int
}

// Decision is what the policy does with one snapshot.
type Decision struct {
	Snapshot repo.Snapshot
	// Reasons are why it is kept; none means it is forgotten.
	Reasons []string
}

// Keep reports whether the snapshot is kept.
func (d Decision) Keep() bool { return len(d.Reasons) > 0 }

// TargetPlan is the policy applied to one target.
type TargetPlan struct {
	ID, Name, Engine string
	// Decisions are newest first.
	Decisions []Decision
	// Anchor is the newest snapshot that ended before the PITR window
	// starts: the target's log is kept from its start position. Nil when
	// no snapshot is that old.
	Anchor *repo.Snapshot
	// FailedBackups and Refused: with FailingBackups or more failures in a
	// row, no snapshot of the target is forgotten.
	FailedBackups int
	Refused       bool
}

// Forgotten returns the snapshots the plan forgets.
func (t TargetPlan) Forgotten() []repo.Snapshot {
	var out []repo.Snapshot
	for _, d := range t.Decisions {
		if !d.Keep() {
			out = append(out, d.Snapshot)
		}
	}
	return out
}

// Evaluate applies the policy to a target's snapshots (SDD 7.4): a
// snapshot is kept if any rule keeps it. Pins, the anchor and the safety
// rules always keep theirs, whatever the counts say.
func Evaluate(p Policy, t Target, now time.Time) TargetPlan {
	loc := p.Location
	if loc == nil {
		loc = time.UTC
	}
	snaps := append([]repo.Snapshot(nil), t.Snapshots...)
	sort.SliceStable(snaps, func(i, j int) bool {
		if !snaps[i].End.Equal(snaps[j].End) {
			return snaps[i].End.After(snaps[j].End)
		}
		return snaps[i].ID > snaps[j].ID
	})
	plan := TargetPlan{ID: t.ID, Name: t.Name, Engine: t.Engine, FailedBackups: t.FailedBackups,
		Refused: t.FailedBackups >= FailingBackups}
	reasons := make([][]string, len(snaps))
	keep := func(i int, why string) { reasons[i] = append(reasons[i], why) }

	r := p.Rules
	for i := range snaps {
		if i < r.Last {
			keep(i, ReasonLast)
		}
	}
	for _, b := range []struct {
		n      int
		reason string
		key    func(time.Time) string
	}{
		{r.Daily, ReasonDaily, func(t time.Time) string { return t.Format("2006-01-02") }},
		{r.Weekly, ReasonWeekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprintf("%d-W%02d", y, w) }},
		{r.Monthly, ReasonMonthly, func(t time.Time) string { return t.Format("2006-01") }},
		{r.Yearly, ReasonYearly, func(t time.Time) string { return t.Format("2006") }},
	} {
		// The newest snapshot of each of the n most recent periods that
		// have one.
		last, kept := "", 0
		for i, s := range snaps {
			if kept == b.n {
				break
			}
			if k := b.key(s.End.In(loc)); k != last {
				keep(i, b.reason)
				last = k
				kept++
			}
		}
	}
	if r.Within > 0 && len(snaps) > 0 {
		// Measured from the newest snapshot, not from now, so snapshots
		// are not lost when backups stop.
		from := snaps[0].End.Add(-r.Within)
		for i, s := range snaps {
			if !s.End.Before(from) {
				keep(i, ReasonWithin)
			}
		}
	}
	windowStart := now.Add(-p.Window)
	newestVerified := -1
	for i, s := range snaps {
		if t.Pinned[s.ID] {
			keep(i, ReasonPinned)
		}
		if plan.Anchor == nil && !s.End.After(windowStart) {
			keep(i, ReasonAnchor)
			plan.Anchor = &snaps[i]
		}
		if newestVerified < 0 && t.Verified[s.ID] {
			newestVerified = i
			keep(i, ReasonVerified)
		}
		if plan.Refused {
			keep(i, ReasonFailing)
		}
	}
	if len(snaps) > 0 {
		keep(0, ReasonNewest)
	}
	for i, s := range snaps {
		plan.Decisions = append(plan.Decisions, Decision{Snapshot: s, Reasons: reasons[i]})
	}
	if plan.Anchor != nil {
		a := *plan.Anchor
		plan.Anchor = &a
	}
	return plan
}
