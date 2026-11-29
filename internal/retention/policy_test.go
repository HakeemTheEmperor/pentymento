// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package retention

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// daily returns one snapshot a day at 02:00 for n days up to now, newest
// first, named by their date.
func daily(n int) []repo.Snapshot {
	var out []repo.Snapshot
	for i := range n {
		end := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC).AddDate(0, 0, -i)
		out = append(out, repo.Snapshot{ID: end.Format("2006-01-02"), Target: "t", Start: end.Add(-time.Hour), End: end})
	}
	return out
}

// kept returns the kept snapshot IDs with their reasons, newest first.
func kept(p TargetPlan) []string {
	var out []string
	for _, d := range p.Decisions {
		if d.Keep() {
			out = append(out, d.Snapshot.ID+" "+strings.Join(d.Reasons, ","))
		}
	}
	return out
}

func rules(last, d, w, m, y int) config.Rules {
	return config.Rules{Last: last, Daily: d, Weekly: w, Monthly: m, Yearly: y}
}

func TestEvaluateRules(t *testing.T) {
	snaps := daily(70) // 29 Nov back to 21 Sep 2026
	for _, tc := range []struct {
		name  string
		rules config.Rules
		want  []string
	}{
		{"last", rules(2, 0, 0, 0, 0), []string{"2026-11-29 last,newest", "2026-11-28 last"}},
		{"daily", rules(0, 3, 0, 0, 0), []string{"2026-11-29 daily,newest", "2026-11-28 daily", "2026-11-27 daily"}},
		// ISO weeks start on Monday: 29 Nov is a Sunday, 22 Nov too.
		{"weekly", rules(0, 0, 3, 0, 0), []string{"2026-11-29 weekly,newest", "2026-11-22 weekly", "2026-11-15 weekly"}},
		{"monthly", rules(0, 0, 0, 3, 0), []string{"2026-11-29 monthly,newest", "2026-10-31 monthly", "2026-09-30 monthly"}},
		{"yearly", rules(0, 0, 0, 0, 5), []string{"2026-11-29 yearly,newest"}},
		{"rules overlap", rules(1, 2, 1, 1, 0), []string{"2026-11-29 last,daily,weekly,monthly,newest", "2026-11-28 daily"}},
		{"within", config.Rules{Within: 36 * time.Hour}, []string{"2026-11-29 within,newest", "2026-11-28 within"}},
		{"nothing but the newest", config.Rules{}, []string{"2026-11-29 newest"}},
	} {
		p := Evaluate(Policy{Rules: tc.rules, Window: 365 * 24 * time.Hour}, Target{Snapshots: snaps}, now)
		if got := kept(p); !slices.Equal(got, tc.want) {
			t.Errorf("%s: kept %q, want %q", tc.name, got, tc.want)
		}
		if p.Anchor != nil {
			t.Errorf("%s: anchor %s, but no snapshot is older than the window", tc.name, p.Anchor.ID)
		}
		if len(p.Forgotten())+len(kept(p)) != len(snaps) {
			t.Errorf("%s: %d forgotten and %d kept of %d", tc.name, len(p.Forgotten()), len(kept(p)), len(snaps))
		}
	}
}

// TestEvaluateTimeZone: days are counted in the target's time zone.
func TestEvaluateTimeZone(t *testing.T) {
	lagos, err := time.LoadLocation("Africa/Lagos") // UTC+1
	if err != nil {
		t.Fatal(err)
	}
	// All three end on 27 Nov in UTC; in Lagos a and b end on the 28th.
	snaps := []repo.Snapshot{
		{ID: "a", End: time.Date(2026, 11, 27, 23, 45, 0, 0, time.UTC)},
		{ID: "b", End: time.Date(2026, 11, 27, 23, 30, 0, 0, time.UTC)},
		{ID: "c", End: time.Date(2026, 11, 27, 22, 30, 0, 0, time.UTC)},
	}
	for _, tc := range []struct {
		loc  *time.Location
		want []string
	}{
		{time.UTC, []string{"a daily,newest"}},
		{lagos, []string{"a daily,newest", "c daily"}},
	} {
		p := Evaluate(Policy{Rules: rules(0, 2, 0, 0, 0), Window: 30 * 24 * time.Hour, Location: tc.loc}, Target{Snapshots: snaps}, now)
		if got := kept(p); !slices.Equal(got, tc.want) {
			t.Errorf("%s: kept %q, want %q", tc.loc, got, tc.want)
		}
	}
}

func TestEvaluateSafety(t *testing.T) {
	snaps := daily(30)
	week := 7 * 24 * time.Hour
	t.Run("anchor", func(t *testing.T) {
		// The window starts on 22 Nov at 12:00: the 22nd's 02:00 snapshot
		// is the newest that ended before it.
		p := Evaluate(Policy{Rules: rules(1, 0, 0, 0, 0), Window: week}, Target{Snapshots: snaps}, now)
		if p.Anchor == nil || p.Anchor.ID != "2026-11-22" {
			t.Fatalf("anchor = %+v", p.Anchor)
		}
		if got := kept(p); !slices.Equal(got, []string{"2026-11-29 last,newest", "2026-11-22 anchor"}) {
			t.Errorf("kept %q", got)
		}
	})
	t.Run("pins and the newest verified", func(t *testing.T) {
		p := Evaluate(Policy{Rules: rules(1, 0, 0, 0, 0), Window: 365 * 24 * time.Hour}, Target{Snapshots: snaps,
			Pinned: map[string]bool{"2026-11-10": true}, Verified: map[string]bool{"2026-11-20": true, "2026-11-05": true}}, now)
		want := []string{"2026-11-29 last,newest", "2026-11-20 newest verified", "2026-11-10 pinned"}
		if got := kept(p); !slices.Equal(got, want) {
			t.Errorf("kept %q, want %q", got, want)
		}
	})
	t.Run("backups failing", func(t *testing.T) {
		for _, failed := range []int{2, 3} {
			p := Evaluate(Policy{Rules: rules(1, 0, 0, 0, 0), Window: week}, Target{Snapshots: snaps, FailedBackups: failed}, now)
			if p.Refused != (failed >= FailingBackups) {
				t.Errorf("%d failed: refused = %v", failed, p.Refused)
			}
			if wantForgotten := map[bool]int{true: 0, false: 28}[p.Refused]; len(p.Forgotten()) != wantForgotten {
				t.Errorf("%d failed: %d forgotten, want %d", failed, len(p.Forgotten()), wantForgotten)
			}
		}
	})
	t.Run("no snapshots", func(t *testing.T) {
		if p := Evaluate(Policy{Rules: rules(3, 7, 4, 6, 0), Window: week}, Target{}, now); len(p.Decisions) != 0 || p.Anchor != nil {
			t.Errorf("plan = %+v", p)
		}
	})
}

// TestEvaluateDefaults applies the init defaults to a year of daily
// snapshots: the last 3, 7 daily, 4 weekly and 6 monthly, plus the anchor.
func TestEvaluateDefaults(t *testing.T) {
	p := Evaluate(Policy{Rules: (config.SnapshotRules{}).Resolved(), Window: config.DefaultPITRWindow}, Target{Snapshots: daily(365)}, now)
	var ids []string
	for _, k := range kept(p) {
		ids = append(ids, strings.Fields(k)[0])
	}
	want := []string{
		"2026-11-29", "2026-11-28", "2026-11-27", "2026-11-26", "2026-11-25", "2026-11-24", "2026-11-23", // daily (and last 3)
		"2026-11-22", "2026-11-15", "2026-11-08", // weekly, the 22nd also the anchor
		"2026-10-31", "2026-09-30", "2026-08-31", "2026-07-31", "2026-06-30", // monthly
	}
	if !slices.Equal(ids, want) {
		t.Errorf("kept %v\nwant %v", ids, want)
	}
	if p.Anchor == nil || p.Anchor.ID != "2026-11-22" {
		t.Errorf("anchor = %+v", p.Anchor)
	}
}

func TestStaleWAL(t *testing.T) {
	seg := func(n int, partial bool, end repo.LSN) repo.WALSegment {
		name := fmt.Sprintf("00000001%08X%08X", 0, n)
		key := "wal/t/00000001/" + name
		if partial {
			key += fmt.Sprintf(".partial-%016X", uint64(end))
		}
		return repo.WALSegment{Key: key, Timeline: 1, Name: name, Partial: partial, EndLSN: end, Size: 100}
	}
	segs := []repo.WALSegment{
		seg(1, false, 0), seg(2, false, 0),
		seg(3, true, 0x3000100), seg(3, false, 0), // replaced by the complete one
		seg(4, true, 0x4000100), seg(4, true, 0x4000200), // the shorter one is replaced
		seg(5, false, 0),
	}
	keys := func(ds []repo.Deletion) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Key[len("wal/t/00000001/"):])
		}
		return out
	}
	// The anchor started in segment 3: segments 1 and 2 end before it.
	anchor := &repo.Snapshot{StartPosition: "0/3000028"}
	want := []string{
		"000000010000000000000001", "000000010000000000000002",
		"000000010000000000000003.partial-0000000003000100", "000000010000000000000004.partial-0000000004000100",
	}
	if got := keys(staleWAL(segs, anchor)); !slices.Equal(got, want) {
		t.Errorf("stale = %q\nwant %q", got, want)
	}
	// Starting exactly at segment 3's first byte, segment 2 still ends
	// before it; without an anchor only replaced partials go.
	if got := keys(staleWAL(segs, &repo.Snapshot{StartPosition: "0/3000000"})); !slices.Equal(got, want) {
		t.Errorf("at a boundary: %q", got)
	}
	if got := keys(staleWAL(segs, nil)); !slices.Equal(got, want[2:]) {
		t.Errorf("no anchor: %q", got)
	}
	// A larger segment size: 64 MiB segments, so the anchor at 0/3000028
	// is in segment 0 and nothing ends before it.
	if got := keys(staleWAL(segs, &repo.Snapshot{StartPosition: "0/3000028", WALSegmentSize: 64 << 20})); !slices.Equal(got, want[2:]) {
		t.Errorf("64 MiB segments: %q", got)
	}
}

func TestStaleOplog(t *testing.T) {
	b := func(f, l uint32) repo.OplogBatch {
		return repo.OplogBatch{Key: fmt.Sprintf("%d-%d", f, l), First: repo.OplogTS{T: f}, Last: repo.OplogTS{T: l, I: 1}}
	}
	batches := []repo.OplogBatch{b(10, 19), b(20, 29), b(30, 39)}
	got := staleOplog(batches, &repo.Snapshot{StartPosition: "25:1"})
	if len(got) != 1 || got[0].Key != "10-19" {
		t.Errorf("stale = %+v", got)
	}
	if got := staleOplog(batches, &repo.Snapshot{}); got != nil {
		t.Errorf("a standalone snapshot: %+v", got)
	}
	if got := staleOplog(batches, nil); got != nil {
		t.Errorf("no anchor: %+v", got)
	}
}
