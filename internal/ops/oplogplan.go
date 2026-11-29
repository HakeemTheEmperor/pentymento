// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// OplogPlan is what a MongoDB point-in-time restore replays (SDD 6.4 step
// 2): the anchor snapshot, and the stored oplog batches from its end to
// the point, oldest first.
type OplogPlan struct {
	Snapshot repo.Snapshot
	Batches  []repo.OplogBatch
}

// oplogReach is a span of oplog stored without a gap, with the snapshots
// it continues from, oldest first.
type oplogReach struct {
	span
	batches []repo.OplogBatch
	snaps   []repo.Snapshot
	// fromTS is the earliest snapshot's end; last the newest stored entry.
	fromTS, last repo.OplogTS
}

func (r oplogReach) spanOf() span { return r.span }

// oplogRuns splits the stored batches, oldest first, where a gap broke
// capture: a gap from the last entry stored before it starts a new run at
// the first batch after that entry. Each run's reason is the gap before it.
func oplogRuns(batches []repo.OplogBatch, gaps []repo.Gap) (runs [][]repo.OplogBatch, reasons []string) {
	bs := append([]repo.OplogBatch(nil), batches...)
	sort.Slice(bs, func(i, j int) bool {
		if bs[i].First != bs[j].First {
			return bs[i].First.Less(bs[j].First)
		}
		return bs[i].Last.Less(bs[j].Last)
	})
	breaks := map[int]string{}
	for _, g := range gaps {
		from, ok := oplogTS(g.From)
		if !ok {
			continue
		}
		i := sort.Search(len(bs), func(i int) bool { return from.Less(bs[i].First) })
		if i > 0 && i < len(bs) {
			if _, seen := breaks[i]; !seen {
				breaks[i] = g.Reason
			}
		}
	}
	for i, b := range bs {
		if reason, ok := breaks[i]; ok || i == 0 {
			runs, reasons = append(runs, nil), append(reasons, reason)
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], b)
	}
	return runs, reasons
}

// oplogReachable lists what a restore can reach: each run of stored
// oplog with a snapshot it continues, from that snapshot's end to the
// newest stored entry. A snapshot continues a run when the run holds
// every entry after it: the run starts at or before the entry after the
// snapshot's end, and ends at or after it.
func oplogReachable(snaps []repo.Snapshot, batches []repo.OplogBatch, gaps []repo.Gap) []oplogReach {
	runs, reasons := oplogRuns(batches, gaps)
	var out []oplogReach
	for i, run := range runs {
		first, last := run[0].First, run[0].Last
		for _, b := range run {
			if last.Less(b.Last) {
				last = b.Last
			}
		}
		r := oplogReach{batches: run, last: last}
		for _, s := range snaps {
			end, ok := oplogTS(s.EndPosition)
			if ok && !end.Less(prevTS(first)) && !last.Less(end) {
				r.snaps = append(r.snaps, s)
			}
		}
		if len(r.snaps) == 0 {
			continue
		}
		sort.Slice(r.snaps, func(i, j int) bool { return r.snaps[i].End.Before(r.snaps[j].End) })
		r.fromTS, _ = oplogTS(r.snaps[0].EndPosition)
		r.from, r.to = r.snaps[0].End, time.Unix(int64(last.T), 0).UTC()
		if r.to.Before(r.from) {
			r.to = r.from
		}
		if i+1 < len(runs) {
			r.breakAfter = reasons[i+1]
		}
		out = append(out, r)
	}
	return out
}

// PlanMongo chooses what a restore to p replays, or explains why p cannot
// be reached, naming the gap and the reachable points around it. when
// formats a time for messages.
//
//   - A time: the newest snapshot ending at or before it, in a run of
//     stored oplog that reaches the time; the batches after the
//     snapshot's end up to the first that starts after the time's second,
//     which may still hold entries written before the time.
//   - An oplog entry (a position): the newest snapshot ending before it,
//     in the run holding it; the batches up to it.
func PlanMongo(target string, snaps []repo.Snapshot, batches []repo.OplogBatch, gaps []repo.Gap, p engine.Point, when func(time.Time) string) (*OplogPlan, error) {
	if len(snaps) == 0 {
		return nil, &msg.Error{Code: msg.ExitNotFound, Message: msg.Message{
			Level: msg.LevelFailed, Target: target, Fact: "the repository has no snapshots of " + target, Next: "pentym backup " + target,
		}}
	}
	var before repo.OplogTS
	switch {
	case p.XID != "":
		return nil, &msg.Error{Code: msg.ExitUsage, Message: msg.Message{Level: msg.LevelFailed, Target: target,
			Fact: "MongoDB has no transaction IDs to restore to", Next: "restore to a time with --at"}}
	case p.End:
	case p.Before != "":
		var ok bool
		if before, ok = oplogTS(string(p.Before)); !ok {
			return nil, &msg.Error{Code: msg.ExitUsage, Message: msg.Message{Level: msg.LevelFailed, Target: target,
				Fact: fmt.Sprintf("%q is not an oplog position; write it as <seconds>:<increment>, such as 1732600005:1", p.Before), Next: "pentym restore --help"}}
		}
	case p.Time.IsZero():
		return nil, errors.New("no restore point given")
	}
	point := describeOplogPoint(p, when)
	runs := oplogReachable(snaps, batches, gaps)
	if len(runs) == 0 {
		fact := "no oplog has been captured, so only snapshots can be restored"
		if len(batches) > 0 {
			fact = "no snapshot lies within the captured oplog, so there is nothing to replay from"
		}
		return nil, unreachable(target, point, fact, nil, when)
	}
	if p.End {
		// The newest snapshot of the newest run, and all the oplog after
		// it.
		r := runs[len(runs)-1]
		anchor := r.snaps[len(r.snaps)-1]
		anchorEnd, _ := oplogTS(anchor.EndPosition)
		plan := &OplogPlan{Snapshot: anchor}
		for _, b := range r.batches {
			if anchorEnd.Less(b.Last) {
				plan.Batches = append(plan.Batches, b)
			}
		}
		return plan, nil
	}
	for _, r := range runs {
		var anchor *repo.Snapshot
		var anchorEnd repo.OplogTS
		for i := range r.snaps {
			end, _ := oplogTS(r.snaps[i].EndPosition)
			if p.Time.IsZero() && end.Less(before) || !p.Time.IsZero() && !r.snaps[i].End.After(p.Time) {
				anchor, anchorEnd = &r.snaps[i], end
			}
		}
		if anchor == nil || !p.Time.IsZero() && p.Time.After(r.to) || p.Time.IsZero() && r.last.Less(before) {
			continue
		}
		plan := &OplogPlan{Snapshot: *anchor}
		for _, b := range r.batches {
			if !anchorEnd.Less(b.Last) {
				continue // in the snapshot already
			}
			if p.Time.IsZero() && !b.First.Less(before) {
				break
			}
			plan.Batches = append(plan.Batches, b)
			if !p.Time.IsZero() && int64(b.First.T) > p.Time.Unix() {
				break // every later entry is after the time
			}
		}
		return plan, nil
	}
	if p.Time.IsZero() {
		return nil, unreachable(target, point, positionReason(runs, before), spans(runs), when)
	}
	return nil, unreachable(target, point, timeReason(spans(runs), p.Time, when, "oplog"), spans(runs), when)
}

// positionReason says why an oplog position falls outside what can be
// reached.
func positionReason(runs []oplogReach, ts repo.OplogTS) string {
	first, last := runs[0], runs[len(runs)-1]
	switch {
	case last.last.Less(ts):
		return "it is after the newest stored oplog entry, " + oplogText(last.last)
	case !first.fromTS.Less(ts):
		return "it is not after the earliest point that can be reached, " + oplogText(first.fromTS)
	}
	for i := 0; i+1 < len(runs); i++ {
		if runs[i].last.Less(ts) && !runs[i+1].fromTS.Less(ts) {
			return "it falls in a gap in the captured oplog: " + runs[i].breakAfter
		}
	}
	return "no snapshot precedes it in the oplog that covers it"
}

// oplogText writes an oplog timestamp as pentym takes it.
func oplogText(ts repo.OplogTS) string { return fmt.Sprintf("%d:%d", ts.T, ts.I) }

func describeOplogPoint(p engine.Point, when func(time.Time) string) string {
	if p.End {
		return "the end of the stored oplog"
	}
	if !p.Time.IsZero() {
		return when(p.Time)
	}
	return "oplog entry " + string(p.Before)
}

// oplogSource gives the engine a plan's oplog batches, named
// <first>-<last>.
type oplogSource struct {
	repo  *repo.Repository
	names []string
	keys  map[string]string
}

func newOplogSource(r *repo.Repository, plan *OplogPlan) *oplogSource {
	o := &oplogSource{repo: r, keys: map[string]string{}}
	for _, b := range plan.Batches {
		name := b.First.String() + "-" + b.Last.String()
		o.names, o.keys[name] = append(o.names, name), b.Key
	}
	return o
}

// Names lists the plan's batches, oldest first; the plan already holds
// what replay from the snapshot's end to the point needs.
func (o *oplogSource) Names(context.Context, engine.Position, engine.Position) ([]string, error) {
	return o.names, nil
}

func (o *oplogSource) Segment(ctx context.Context, name string) ([]byte, error) {
	key, ok := o.keys[name]
	if !ok {
		return nil, fmt.Errorf("oplog batch %s is not part of this restore", name)
	}
	return o.repo.GetSegment(ctx, key)
}
