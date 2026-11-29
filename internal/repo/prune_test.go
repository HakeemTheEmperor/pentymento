// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/backend/backendtest"
	"github.com/HakeemTheEmperor/pentymento/internal/chunker"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// later is a time past every pack's safety margin.
func later() time.Time { return time.Now().Add(72 * time.Hour) }

// readBack checks a snapshot still reads back as its stream.
func readBack(t *testing.T, r *Repository, s *Snapshot, seed uint64, size int64, ins map[int64][]byte) {
	t.Helper()
	hw := newHashWriter()
	if err := r.ReadSnapshot(context.Background(), loadIndex(t, r), s, hw); err != nil {
		t.Fatalf("snapshot %s: %v", s.ID, err)
	}
	if hw.sum() != hashOf(t, newStream(seed, size, ins)) {
		t.Fatalf("snapshot %s reads back different data", s.ID)
	}
}

// dataProblems counts check's problems other than the fixture's single
// full key slot.
func dataProblems(rep *CheckReport) int {
	n := 0
	for _, p := range rep.Problems {
		if p.Kind != ProblemSlots {
			n++
		}
	}
	return n
}

// gcFixture holds three snapshots: s1, s2 (unrelated) and s3 (s1 with a
// change, sharing most of its chunks), plus the packs of an abandoned
// backup, which no index lists.
type gcFixture struct {
	*fixture
	s1, s2, s3 *Snapshot
}

// gcIns is s3's change to s1; a stream uses up its inserts, so each gets
// a new map.
func gcIns() map[int64][]byte { return map[int64][]byte{gcSize / 2: []byte("changed")} }

const gcSize = 3 << 20

func newGCFixture(t *testing.T) *gcFixture {
	t.Helper()
	f := newFixture(t)
	g := &gcFixture{fixture: f}
	g.s1, _ = writeSnap(t, f.repo, loadIndex(t, f.repo), newStream(1, gcSize, nil))
	g.s2, _ = writeSnap(t, f.repo, loadIndex(t, f.repo), newStream(2, gcSize, nil))
	g.s3, _ = writeSnap(t, f.repo, loadIndex(t, f.repo), newStream(1, gcSize, gcIns()))
	putStrayPack(t, f.repo, 9)
	return g
}

// putStrayPack uploads a pack no index lists, as an abandoned backup
// leaves.
func putStrayPack(t *testing.T, r *Repository, seed uint64) {
	t.Helper()
	raw := randomBytes(seed, 64<<10)
	p := r.newPack()
	p.add(chunker.NewHasher(r.chunkID.Array()).Sum(raw), raw, len(raw))
	data, id, _, err := p.finish()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.be.Put(context.Background(), packKey(id), bytes.NewReader(data), backend.PutOptions{IfNotExists: true}); err != nil {
		t.Fatal(err)
	}
}

// tryOpen opens the repository on be with the admin slot, as a new
// process, returning the error a crash causes.
func (f *fixture) tryOpen(t *testing.T, be backend.Backend) (*Repository, error) {
	t.Helper()
	r, err := Open(context.Background(), be)
	if err != nil {
		return nil, err
	}
	u, err := f.full.UnlockPassphrase(secrets.New([]byte("admin")))
	if err != nil {
		t.Fatal(err)
	}
	return r, r.Unlock(context.Background(), *u)
}

func (g *gcFixture) packs(t *testing.T) int {
	t.Helper()
	ps, _, err := g.repo.listPacks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(ps)
}

func TestGarbageCollect(t *testing.T) {
	g := newGCFixture(t)
	ctx := context.Background()
	before := g.packs(t)

	// Within the safety margin nothing goes, referenced or not.
	st, err := g.repo.GarbageCollect(ctx, GCOptions{Margin: 24 * time.Hour})
	if err != nil || st.Deleted != 0 || st.Young == 0 {
		t.Fatalf("within the margin: %+v, %v", st, err)
	}
	// Past it, only the abandoned backup's packs are unreferenced.
	dry, err := g.repo.GarbageCollect(ctx, GCOptions{Margin: 24 * time.Hour, Now: later(), DryRun: true})
	if err != nil || dry.Deleted == 0 || dry.Unindexed != dry.Deleted || dry.Snapshots != 3 {
		t.Fatalf("dry run: %+v, %v", dry, err)
	}
	if g.packs(t) != before {
		t.Fatal("a dry run deleted packs")
	}
	// Forgetting s2 frees its packs too; a dry run that ignores it says so.
	withS2, err := g.repo.GarbageCollect(ctx, GCOptions{Margin: 24 * time.Hour, Now: later(), DryRun: true, Ignore: map[string]bool{g.s2.ID: true}})
	if err != nil || withS2.Deleted <= dry.Deleted || withS2.Snapshots != 2 {
		t.Fatalf("dry run ignoring s2: %+v, %v", withS2, err)
	}
	if err := g.repo.Delete(ctx, []Deletion{ForgetSnapshot(*g.s2)}); err != nil {
		t.Fatal(err)
	}
	st, err = g.repo.GarbageCollect(ctx, GCOptions{Margin: 24 * time.Hour, Now: later()})
	if err != nil || st.Deleted != withS2.Deleted || st.DeletedBytes != withS2.DeletedBytes || st.IndexFiles == 0 {
		t.Fatalf("collect: %+v, %v (dry run said %+v)", st, err, withS2)
	}
	if g.packs(t) != before-st.Deleted {
		t.Errorf("%d packs left of %d, after deleting %d", g.packs(t), before, st.Deleted)
	}
	r := g.reopen(t, g.full, "admin")
	readBack(t, r, g.s1, 1, gcSize, nil)
	readBack(t, r, g.s3, 1, gcSize, gcIns())
	if rep := check(t, r, CheckOptions{Full: true}); dataProblems(rep) != 0 {
		t.Fatalf("check after garbage collection:\n%s", problemsText(rep))
	}
	// Nothing more to collect; running again changes nothing.
	if st, err := r.GarbageCollect(ctx, GCOptions{Margin: 24 * time.Hour, Now: later()}); err != nil || st.Deleted != 0 {
		t.Errorf("second run: %+v, %v", st, err)
	}
	// Forgetting everything frees every pack.
	if err := r.Delete(ctx, []Deletion{ForgetSnapshot(*g.s1), ForgetSnapshot(*g.s3)}); err != nil {
		t.Fatal(err)
	}
	if st, err := r.GarbageCollect(ctx, GCOptions{Margin: 24 * time.Hour, Now: later()}); err != nil || g.packs(t) != 0 || st.Used != 0 {
		t.Errorf("all forgotten: %+v, %v, %d packs left", st, err, g.packs(t))
	}
	if keys := listKeysOf(t, g.be, indexPrefix); len(keys) != 0 {
		t.Errorf("index files left with no packs: %v", keys)
	}
}

// TestGarbageCollectIncompleteIndex: a snapshot whose chunks the index
// does not list stops garbage collection before it deletes anything.
func TestGarbageCollectIncompleteIndex(t *testing.T) {
	g := newGCFixture(t)
	ctx := context.Background()
	before := g.packs(t)
	for _, k := range listKeysOf(t, g.be, indexPrefix) {
		if err := g.be.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	r := g.reopen(t, g.full, "admin")
	if _, err := r.GarbageCollect(ctx, GCOptions{Margin: time.Hour, Now: later()}); !errors.Is(err, ErrIndexIncomplete) {
		t.Fatalf("collect with no index = %v, want ErrIndexIncomplete", err)
	}
	if g.packs(t) != before {
		t.Fatal("packs were deleted although the index was incomplete")
	}
	// Rebuilding the index recovers, and then collection runs.
	if _, err := r.RebuildIndex(ctx); err != nil {
		t.Fatal(err)
	}
	r = g.reopen(t, g.full, "admin")
	if _, err := r.GarbageCollect(ctx, GCOptions{Margin: time.Hour, Now: later()}); err != nil {
		t.Fatal(err)
	}
	readBack(t, r, g.s2, 2, gcSize, nil)
}

func TestGarbageCollectNeedsFullSlot(t *testing.T) {
	g := newGCFixture(t)
	if _, err := g.reopen(t, g.agent, "agent").GarbageCollect(context.Background(), GCOptions{}); !errors.Is(err, ErrNoPrivateKey) {
		t.Errorf("an agent slot = %v", err)
	}
}

// TestKillDuringGarbageCollect crashes garbage collection at every
// storage call in turn: the remaining snapshots always read back, check
// finds no error, and the next run finishes the work.
func TestKillDuringGarbageCollect(t *testing.T) {
	probe := newGCFixture(t)
	if err := probe.repo.Delete(context.Background(), []Deletion{ForgetSnapshot(*probe.s2)}); err != nil {
		t.Fatal(err)
	}
	counter := backendtest.Wrap(probe.be, backendtest.Faults{})
	if _, err := probe.openOn(t, counter, probe.full).GarbageCollect(context.Background(), GCOptions{Margin: time.Hour, Now: later()}); err != nil {
		t.Fatal(err)
	}
	calls := counter.Calls()
	step := 1
	if raceEnabled {
		step = max(1, calls/12)
	}
	for n := 1; n <= calls; n += step {
		g := newGCFixture(t)
		ctx := context.Background()
		if err := g.repo.Delete(ctx, []Deletion{ForgetSnapshot(*g.s2)}); err != nil {
			t.Fatal(err)
		}
		faulty := backendtest.Wrap(g.be, backendtest.Faults{Seed: uint64(n), CrashAtCall: n}) // #nosec G115 -- small
		if r, err := g.tryOpen(t, faulty); err == nil {
			if _, err := r.GarbageCollect(ctx, GCOptions{Margin: time.Hour, Now: later()}); err == nil {
				t.Fatalf("call %d: collection succeeded despite the crash", n)
			}
		}
		r := g.reopen(t, g.full, "admin")
		readBack(t, r, g.s1, 1, gcSize, nil)
		readBack(t, r, g.s3, 1, gcSize, gcIns())
		if rep := check(t, r, CheckOptions{Full: true}); rep.Errors() > 0 {
			t.Fatalf("call %d: check after the crash:\n%s", n, problemsText(rep))
		}
		if _, err := r.GarbageCollect(ctx, GCOptions{Margin: time.Hour, Now: later()}); err != nil {
			t.Fatalf("call %d: the next run: %v", n, err)
		}
		r = g.reopen(t, g.full, "admin")
		if rep := check(t, r, CheckOptions{Full: true}); dataProblems(rep) != 0 {
			t.Fatalf("call %d: check after the next run:\n%s", n, problemsText(rep))
		}
	}
}

func TestMetadataTrim(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.repo
	tid, err := r.PutTargetInfo(ctx, TargetInfo{Name: "prod-pg", Engine: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for seq := uint64(1); seq <= 3; seq++ {
		if err := r.PutCheckpoint(ctx, Checkpoint{Target: tid, Generation: 0, Seq: seq, Position: "1/0/100", Time: t0}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		for _, host := range []string{"db1", "db2"} {
			if err := r.PutHeartbeat(ctx, Heartbeat{Host: host, AgentID: "a", State: StateRunning, Time: t0.Add(time.Duration(i) * time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, job := range []string{"backup", "verify"} {
			if err := r.PutScheduleState(ctx, ScheduleState{Target: tid, Job: job, Slot: t0, State: ScheduleOK}); err != nil {
				t.Fatal(err)
			}
		}
	}
	idx := loadIndex(t, r)
	keep, _ := writeSnap(t, r, idx, newStream(1, 1<<20, nil))
	gone, _ := writeSnap(t, r, idx, newStream(2, 1<<20, nil))
	for _, s := range []*Snapshot{keep, gone} {
		if err := r.SetPin(ctx, Identity{User: "u", Host: "h"}, s.ID, true, "x"); err != nil {
			t.Fatal(err)
		}
		if err := r.PutVerifyResult(ctx, VerifyResult{Target: tid, Snapshot: s.ID, Preset: "quick", Passed: true, End: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	anchor := t0.Add(10 * time.Hour)
	for _, h := range []int{1, 5, 9, 11} {
		if err := r.PutCatalog(ctx, tid, t0.Add(time.Duration(h)*time.Hour), json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.PutEvent(ctx, Event{Target: tid, Type: "DROP TABLE", Object: "t", Position: "0/1", Time: t0.Add(time.Duration(h) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}

	ds, err := r.PlanMetadataTrim(ctx, MetaPolicy{
		Before: time.Now().Add(time.Hour), Snapshots: map[string]bool{keep.ID: true},
		Anchors: map[string]time.Time{tid: anchor}, EventsBefore: t0.Add(6 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, d := range ds {
		got[d.Kind]++
	}
	// Each stream keeps its newest; the catalog keeps the newest before
	// the anchor (9 h) and those after it; events go before 6 h, the
	// earlier of the cut-offs.
	want := map[string]int{KindCheckpoint: 2, KindHeartbeat: 4, KindSchedule: 4, KindPin: 1, KindVerify: 1, KindCatalog: 2, KindEvent: 2}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: %d to delete, want %d (all: %v)", k, got[k], n, got)
		}
	}
	if err := r.Delete(ctx, ds); err != nil {
		t.Fatal(err)
	}
	if c, err := r.LatestCheckpoint(ctx, tid); err != nil || c.Seq != 3 {
		t.Errorf("newest checkpoint after the trim: %+v, %v", c, err)
	}
	if hbs, err := r.LatestHeartbeats(ctx); err != nil || len(hbs) != 2 {
		t.Errorf("heartbeats after the trim: %+v, %v", hbs, err)
	}
	pins, err := r.Pins(ctx)
	if err != nil || len(pins) != 1 || !pins[keep.ID].Pinned {
		t.Errorf("pins after the trim: %+v, %v", pins, err)
	}
	times, err := r.CatalogTimes(ctx, tid)
	if err != nil || len(times) != 2 || !times[0].Equal(t0.Add(9*time.Hour)) {
		t.Errorf("catalogs after the trim: %v, %v", times, err)
	}
	evs, err := r.Events(ctx, tid, time.Time{})
	if err != nil || len(evs) != 2 {
		t.Errorf("events after the trim: %d, %v", len(evs), err)
	}
	// Without an anchor a target keeps its catalog and events.
	ds, err = r.PlanMetadataTrim(ctx, MetaPolicy{Before: t0, Snapshots: map[string]bool{keep.ID: true}, EventsBefore: time.Now()})
	if err != nil || len(ds) != 0 {
		t.Errorf("nothing older and no anchor: %+v, %v", ds, err)
	}
}

func TestJournalSummaries(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.repo
	at := time.Date(2025, 3, 10, 0, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return at }
	for i, e := range []struct {
		op, result string
		day        int
	}{{"backup", ResultOK, 10}, {"backup", ResultFailed, 11}, {"backup", ResultOK, 12}, {"verify", ResultOK, 40}, {"backup", ResultOK, 70}} {
		at = time.Date(2025, 3, e.day, 0, 0, i, 0, time.UTC) // day 40 is in April, 70 in May
		var err error
		if e.result == ResultFailed {
			err = errors.New("refused")
		}
		if err := r.BeginOperation(Identity{User: "u", Host: "h"}, e.op, "tid1", "", secrets.Ref{}).Finish(ctx, ResultOK, err); err != nil {
			t.Fatal(err)
		}
	}
	months, err := r.PlanJournalSummaries(ctx, time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(months) != 2 || months[0].Summary.Month != "2025-03" || months[1].Summary.Month != "2025-04" {
		t.Fatalf("months = %+v", months)
	}
	march := months[0].Summary
	if march.Entries != 3 || len(months[0].Entries) != 3 || !slices.Equal(march.Counts, []JournalCount{
		{Operation: "backup", Target: "tid1", Result: ResultFailed, Count: 1}, {Operation: "backup", Target: "tid1", Result: ResultOK, Count: 2},
	}) {
		t.Errorf("March = %+v", march)
	}
	at = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for range 2 { // a second run changes nothing
		if err := r.SummariseJournal(ctx, months); err != nil {
			t.Fatal(err)
		}
	}
	sums, err := r.JournalSummaries(ctx)
	if err != nil || len(sums) != 2 || sums[0].Entries != 3 || sums[1].Entries != 1 {
		t.Errorf("summaries = %+v, %v", sums, err)
	}
	left, err := r.Journal(ctx, time.Time{}, "")
	if err != nil || len(left) != 1 || left[0].Start.Month() != time.May {
		t.Errorf("entries left = %+v, %v", left, err)
	}
}
