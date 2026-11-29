// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package scheduler

import (
	"strings"
	"testing"
	"time"
)

func mustLoad(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func mustParse(t *testing.T, text string) *Spec {
	t.Helper()
	s, err := Parse(text)
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	return s
}

func TestParse(t *testing.T) {
	good := map[string]string{
		"daily 02:00":        "daily 02:00",
		"  Daily   23:59 ":   "daily 23:59",
		"daily	7:30":         "daily 7:30",
		"weekly sun 04:00":   "weekly sun 04:00",
		"weekly  SAT  00:00": "weekly sat 00:00",
		"every 6h":           "every 6h",
		"every 1m":           "every 1m",
		"every 1h30m":        "every 1h30m",
		"every 7d":           "every 7d",
		"after backup":       "after backup",
		"after   prune ":     "after prune",
		"0 */4 * * *":        "0 */4 * * *",
		"30 2 * * mon-fri":   "30 2 * * mon-fri",
		"15,45 9-17 1 * *":   "15,45 9-17 1 * *",
		"0 2 * jan,jul *":    "0 2 * jan,jul *",
	}
	for in, want := range good {
		s, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		if s.String() != want {
			t.Errorf("Parse(%q).String() = %q, want %q", in, s.String(), want)
		}
	}
	bad := map[string]string{
		"":                    "empty",
		"daily":               "time of day",
		"daily 24:00":         "not a time of day",
		"daily 02:60":         "not a time of day",
		"daily 2:0":           "not a time of day",
		"daily noon":          "not a time of day",
		"weekly 04:00":        "a day and a time",
		"weekly sunday 04:00": "not a day",
		"every":               "one duration",
		"every 30s":           "at least 1m0s",
		"every 0m":            "at least",
		"every -1h":           "at least",
		"every 90s":           "whole minutes",
		"every soon":          "not a duration",
		"every xd":            "not a duration",
		"after":               "after and a job",
		"after restore":       "after and a job",
		"hourly":              "not a schedule",
		"* * * *":             "not a schedule",
		"61 * * * *":          "not a valid cron",
		"0 0 * * * *":         "not a schedule",
		"@daily":              "not a schedule",
	}
	for in, want := range bad {
		_, err := Parse(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want an error containing %q", in, err, want)
		}
	}
}

func TestNext(t *testing.T) {
	utc := time.UTC
	lagos := mustLoad(t, "Africa/Lagos")
	ny := mustLoad(t, "America/New_York")
	at := func(loc *time.Location, y int, mo time.Month, d, h, m int) time.Time {
		return time.Date(y, mo, d, h, m, 0, 0, loc)
	}
	for _, tc := range []struct {
		spec string
		loc  *time.Location
		from time.Time
		want []time.Time
	}{
		{"every 6h", lagos, at(utc, 2026, 5, 1, 7, 0),
			[]time.Time{at(utc, 2026, 5, 1, 12, 0), at(utc, 2026, 5, 1, 18, 0), at(utc, 2026, 5, 2, 0, 0)}},
		{"daily 02:00", lagos, at(lagos, 2026, 5, 1, 1, 59),
			[]time.Time{at(lagos, 2026, 5, 1, 2, 0), at(lagos, 2026, 5, 2, 2, 0)}},
		{"daily 02:00", lagos, at(lagos, 2026, 5, 1, 2, 0),
			[]time.Time{at(lagos, 2026, 5, 2, 2, 0)}},
		{"weekly sun 04:00", lagos, at(lagos, 2026, 5, 1, 0, 0), // a Friday
			[]time.Time{at(lagos, 2026, 5, 3, 4, 0), at(lagos, 2026, 5, 10, 4, 0)}},
		{"weekly fri 04:00", lagos, at(lagos, 2026, 5, 1, 5, 0),
			[]time.Time{at(lagos, 2026, 5, 8, 4, 0)}},
		{"0 */8 * * *", lagos, at(lagos, 2026, 5, 1, 9, 0),
			[]time.Time{at(lagos, 2026, 5, 1, 16, 0), at(lagos, 2026, 5, 2, 0, 0)}},
		// Spring forward in New York: 02:00 to 03:00 on 8 March 2026.
		{"daily 02:30", ny, at(ny, 2026, 3, 7, 12, 0),
			[]time.Time{at(ny, 2026, 3, 8, 3, 30), at(ny, 2026, 3, 9, 2, 30)}},
		{"30 2 * * *", ny, at(ny, 2026, 3, 7, 12, 0),
			[]time.Time{at(ny, 2026, 3, 8, 3, 30), at(ny, 2026, 3, 9, 2, 30)}},
		// Fall back: 01:00 to 01:59 happens twice on 1 November 2026.
		{"daily 01:30", ny, at(ny, 2026, 10, 31, 12, 0),
			[]time.Time{at(ny, 2026, 11, 1, 1, 30), at(ny, 2026, 11, 2, 1, 30)}},
		{"30 1 * * *", ny, at(ny, 2026, 10, 31, 12, 0),
			[]time.Time{at(ny, 2026, 11, 1, 1, 30), at(ny, 2026, 11, 2, 1, 30)}},
		{"after backup", ny, at(ny, 2026, 10, 31, 12, 0), []time.Time{{}}},
	} {
		s := mustParse(t, tc.spec)
		n := tc.from
		for i, want := range tc.want {
			n = s.Next(n, tc.loc)
			if !n.Equal(want) {
				t.Errorf("%s from %s: slot %d = %s, want %s", tc.spec, tc.from, i, n, want)
				break
			}
		}
	}
}

// TestNextDST walks a daily schedule through both daylight-saving changes
// and checks it runs once a day, every day, at the expected local time.
func TestNextDST(t *testing.T) {
	ny := mustLoad(t, "America/New_York")
	for _, tc := range []struct {
		spec string
		from time.Time
		// wantClock is the local time of each slot, by day of month.
		wantClock map[int]string
	}{
		{"daily 02:30", time.Date(2026, 3, 6, 12, 0, 0, 0, ny), map[int]string{7: "02:30", 8: "03:30", 9: "02:30", 10: "02:30"}},
		{"30 2 * * *", time.Date(2026, 3, 6, 12, 0, 0, 0, ny), map[int]string{7: "02:30", 8: "03:30", 9: "02:30", 10: "02:30"}},
		{"daily 01:30", time.Date(2026, 10, 30, 12, 0, 0, 0, ny), map[int]string{31: "01:30", 1: "01:30", 2: "01:30", 3: "01:30"}},
		{"30 1 * * *", time.Date(2026, 10, 30, 12, 0, 0, 0, ny), map[int]string{31: "01:30", 1: "01:30", 2: "01:30", 3: "01:30"}},
		{"weekly sun 02:30", time.Date(2026, 3, 1, 12, 0, 0, 0, ny), map[int]string{8: "03:30", 15: "02:30"}},
	} {
		s := mustParse(t, tc.spec)
		seen := map[int]int{}
		n := tc.from
		for range len(tc.wantClock) {
			n = s.Next(n, ny)
			seen[n.Day()]++
			if got := n.Format("15:04"); got != tc.wantClock[n.Day()] {
				t.Errorf("%s: slot on day %d at %s, want %s", tc.spec, n.Day(), got, tc.wantClock[n.Day()])
			}
		}
		for d := range tc.wantClock {
			if seen[d] != 1 {
				t.Errorf("%s: %d slots on day %d, want 1", tc.spec, seen[d], d)
			}
		}
	}
}

func TestInterval(t *testing.T) {
	at := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		spec          string
		short, longer time.Duration
	}{
		{"every 6h", 6 * time.Hour, 6 * time.Hour},
		{"daily 02:00", 24 * time.Hour, 24 * time.Hour},
		{"weekly sun 04:00", 7 * 24 * time.Hour, 7 * 24 * time.Hour},
		{"0 9,17 * * *", 8 * time.Hour, 16 * time.Hour},
		{"0 2 * * 1-5", 24 * time.Hour, 72 * time.Hour},
		{"after backup", 0, 0},
	} {
		short, longer := mustParse(t, tc.spec).Interval(at, time.UTC)
		if short != tc.short || longer != tc.longer {
			t.Errorf("%s: interval %s to %s, want %s to %s", tc.spec, short, longer, tc.short, tc.longer)
		}
	}
}

func TestDefaults(t *testing.T) {
	for _, tc := range []struct{ interval, grace, deadMan time.Duration }{
		{time.Hour, 30 * time.Minute, 2 * time.Hour},
		{6 * time.Hour, 3 * time.Hour, 9 * time.Hour},
		{24 * time.Hour, 6 * time.Hour, 36 * time.Hour},
		{7 * 24 * time.Hour, 6 * time.Hour, 252 * time.Hour},
		{10 * time.Minute, 5 * time.Minute, 70 * time.Minute},
	} {
		if g := Grace(tc.interval); g != tc.grace {
			t.Errorf("Grace(%s) = %s, want %s", tc.interval, g, tc.grace)
		}
		if d := DeadManAfter(tc.interval); d != tc.deadMan {
			t.Errorf("DeadManAfter(%s) = %s, want %s", tc.interval, d, tc.deadMan)
		}
	}
}

func TestJitter(t *testing.T) {
	spread := map[time.Duration]bool{}
	for i := range 200 {
		id := strings.Repeat("x", i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		for _, interval := range []time.Duration{time.Minute, 10 * time.Minute, time.Hour, 24 * time.Hour} {
			j := Jitter(id, interval)
			if j != Jitter(id, interval) {
				t.Fatalf("Jitter(%q, %s) is not fixed", id, interval)
			}
			if limit := min(MaxJitter, interval/10); j < 0 || j >= max(limit, time.Second) {
				t.Errorf("Jitter(%q, %s) = %s, outside [0, %s)", id, interval, j, limit)
			}
			if j%time.Second != 0 {
				t.Errorf("Jitter(%q, %s) = %s, not whole seconds", id, interval, j)
			}
			if interval == 24*time.Hour {
				spread[j] = true
			}
		}
	}
	if len(spread) < 50 {
		t.Errorf("200 targets got only %d different jitters", len(spread))
	}
}

func TestCheckDeadMan(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	daily := mustParse(t, "daily 02:00")
	if d := CheckDeadMan(daily, time.UTC, now.Add(-35*time.Hour), now); d == nil || d.Overdue || d.After != 36*time.Hour {
		t.Errorf("35 h after a backup, daily: %+v, want not overdue with a 36 h allowance", d)
	}
	if d := CheckDeadMan(daily, time.UTC, now.Add(-37*time.Hour), now); d == nil || !d.Overdue {
		t.Errorf("37 h after a backup, daily: %+v, want overdue", d)
	}
	hourly := mustParse(t, "every 1h")
	if d := CheckDeadMan(hourly, time.UTC, now.Add(-110*time.Minute), now); d == nil || d.Overdue {
		t.Errorf("110 min after a backup, hourly: %+v, want not overdue (allowance 2 h)", d)
	}
	if d := CheckDeadMan(mustParse(t, "after verify"), time.UTC, now, now); d != nil {
		t.Errorf("an after schedule: %+v, want nil", d)
	}
}
