// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

const planBase = 1_800_000_000

// since writes a time as seconds after planBase.
func since(t time.Time) string { return strconv.FormatInt(t.Unix()-planBase, 10) }

func at(s int64) engine.Point { return engine.Point{Time: time.Unix(planBase+s, 0).UTC()} }

func before(s uint32) engine.Point {
	return engine.Point{Before: engine.Position(fmt.Sprintf("%d:1", planBase+s))}
}

// oplogRepo: batches from 100 to 200 stored without a break, snapshots
// ending at 105 and 150, and a standalone snapshot.
func oplogRepo() ([]repo.Snapshot, []repo.OplogBatch) {
	standalone := repo.Snapshot{End: time.Unix(planBase+120, 0).UTC()}
	return []repo.Snapshot{mgSnap(planBase + 150), mgSnap(planBase + 105), standalone},
		[]repo.OplogBatch{batch(planBase+121, planBase+200), batch(planBase+100, planBase+110), batch(planBase+111, planBase+120)}
}

func batchNames(bs []repo.OplogBatch) string {
	var out []string
	for _, b := range bs {
		out = append(out, fmt.Sprintf("%d-%d", b.First.T-planBase, b.Last.T-planBase))
	}
	return strings.Join(out, ",")
}

func TestPlanMongo(t *testing.T) {
	snaps, batches := oplogRepo()
	for _, tt := range []struct {
		name    string
		point   engine.Point
		anchor  int64
		batches string
	}{
		// The batch starting after the time's second is replayed too: its
		// first entries may have been written before the time.
		{"a time", at(130), 105, "100-110,111-120,121-200"},
		{"a time at a snapshot's end", at(105), 105, "100-110,111-120"},
		{"a time between batches", at(115), 105, "100-110,111-120,121-200"},
		{"a later snapshot", at(160), 150, "121-200"},
		{"the newest stored entry", at(200), 150, "121-200"},
		{"a position", before(115), 105, "100-110,111-120"},
		{"a position at a batch's start", before(121), 105, "100-110,111-120"},
		{"a position after the later snapshot", before(151), 150, "121-200"},
		{"the end", engine.Point{End: true}, 150, "121-200"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := PlanMongo("prod-mg", snaps, batches, nil, tt.point, since)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Snapshot.End.Unix()-planBase != tt.anchor || batchNames(plan.Batches) != tt.batches {
				t.Errorf("plan = snapshot %d, batches %s; want %d, %s", plan.Snapshot.End.Unix()-planBase, batchNames(plan.Batches), tt.anchor, tt.batches)
			}
		})
	}
}

func TestPlanMongoUnreachable(t *testing.T) {
	snaps, batches := oplogRepo()
	gap := repo.Gap{From: fmt.Sprintf("%d:1", planBase+120), Reason: "the oplog rolled over"}
	for _, tt := range []struct {
		name       string
		point      engine.Point
		gaps       []repo.Gap
		fact, next string
	}{
		{"after the newest entry", at(201), nil,
			"cannot restore to 201: it is after the newest stored change, from 200", "restore to a point that can be reached: from 105 to 200"},
		{"before the first snapshot", at(104), nil,
			"cannot restore to 104: it is before the earliest point that can be reached, 105", "restore to a point that can be reached: from 105 to 200"},
		{"in a gap", at(125), []repo.Gap{gap},
			"cannot restore to 125: it falls in a gap in the captured oplog, between 120 and 150: the oplog rolled over",
			"restore to a point that can be reached: from 105 to 120; from 150 to 200"},
		{"a position after the newest entry", before(201), nil,
			"cannot restore to oplog entry 1800000201:1: it is after the newest stored oplog entry, 1800000200:1", "restore to a point that can be reached: from 105 to 200"},
		{"a position at the first snapshot's end", before(105), nil,
			"cannot restore to oplog entry 1800000105:1: it is not after the earliest point that can be reached, 1800000105:1", "restore to a point that can be reached: from 105 to 200"},
		{"a position in a gap", before(130), []repo.Gap{gap},
			"cannot restore to oplog entry 1800000130:1: it falls in a gap in the captured oplog: the oplog rolled over",
			"restore to a point that can be reached: from 105 to 120; from 150 to 200"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := PlanMongo("prod-mg", snaps, batches, tt.gaps, tt.point, since)
			m := unreachableMsg(t, err)
			if m.Fact != tt.fact || m.Next != tt.next || m.Impact != "nothing was restored" || m.Target != "prod-mg" {
				t.Errorf("message = %+v\nwant fact %q\nnext %q", m, tt.fact, tt.next)
			}
		})
	}
	// Either side of the gap is still reachable.
	for _, p := range []engine.Point{at(115), at(160)} {
		if _, err := PlanMongo("prod-mg", snaps, batches, []repo.Gap{gap}, p, since); err != nil {
			t.Errorf("%s across a gap: %v", since(p.Time), err)
		}
	}
	// A gap whose start is not known, or before every batch, splits
	// nothing.
	for _, g := range []repo.Gap{{Reason: "unknown"}, {From: fmt.Sprintf("%d:1", planBase+10), Reason: "long ago"}} {
		if _, err := PlanMongo("prod-mg", snaps, batches, []repo.Gap{g}, at(125), since); err != nil {
			t.Errorf("gap %+v: %v", g, err)
		}
	}
}

// TestPlanMongoQuietStart: on a quiet server the agent's first snapshot
// ends at the entry capture started at, and the next entry comes seconds
// later. Capture stores that start entry, so the snapshot is continued.
func TestPlanMongoQuietStart(t *testing.T) {
	snaps := []repo.Snapshot{mgSnap(planBase + 10)}
	batches := []repo.OplogBatch{batch(planBase+10, planBase+60)}
	plan, err := PlanMongo("prod-mg", snaps, batches, nil, before(40), since)
	if err != nil || plan.Snapshot.EndPosition != mgSnap(planBase+10).EndPosition || batchNames(plan.Batches) != "10-60" {
		t.Fatalf("PlanMongo = %+v, %v", plan, err)
	}
	// Without the start entry nothing shows the oplog from 10 to 13 is
	// whole, so the snapshot cannot be continued.
	_, err = PlanMongo("prod-mg", snaps, []repo.OplogBatch{batch(planBase+13, planBase+60)}, nil, before(40), since)
	if m := unreachableMsg(t, err); !strings.Contains(m.Fact, "no snapshot lies within the captured oplog") {
		t.Errorf("without the start entry: %+v", m)
	}
}

func TestPlanMongoNothingToReplay(t *testing.T) {
	snaps, batches := oplogRepo()
	// No oplog captured.
	m := unreachableMsg(t, func() error { _, err := PlanMongo("prod-mg", snaps, nil, nil, at(130), since); return err }())
	if m.Fact != "cannot restore to 130: no oplog has been captured, so only snapshots can be restored" || m.Next != "pentym status" {
		t.Errorf("no oplog: %+v", m)
	}
	// Only a snapshot taken after the oplog stored.
	m = unreachableMsg(t, func() error {
		_, err := PlanMongo("prod-mg", []repo.Snapshot{mgSnap(planBase + 300)}, batches, nil, at(130), since)
		return err
	}())
	if !strings.Contains(m.Fact, "no snapshot lies within the captured oplog") {
		t.Errorf("no snapshot within: %+v", m)
	}
	// No snapshots at all.
	var me *msg.Error
	if _, err := PlanMongo("prod-mg", nil, batches, nil, at(130), since); !errors.As(err, &me) || me.Code != msg.ExitNotFound || me.Message.Next != "pentym backup prod-mg" {
		t.Errorf("no snapshots = %v", err)
	}
	// Points MongoDB cannot take.
	for _, p := range []engine.Point{{XID: "8812"}, {Before: "0/3A00F128"}} {
		if _, err := PlanMongo("prod-mg", snaps, batches, nil, p, since); !errors.As(err, &me) || me.Code != msg.ExitUsage {
			t.Errorf("point %+v = %v", p, err)
		}
	}
	if _, err := PlanMongo("prod-mg", snaps, batches, nil, engine.Point{}, since); err == nil {
		t.Error("no point was accepted")
	}
}
