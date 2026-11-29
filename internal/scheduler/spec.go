// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package scheduler

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// Jobs the scheduler runs (PRD 7.9).
const (
	JobBackup = "backup"
	JobVerify = "verify"
	JobPrune  = "prune"
	JobCheck  = "check"
)

// Jobs lists every job, in the order they are reported.
var Jobs = []string{JobBackup, JobVerify, JobPrune, JobCheck}

// MinEvery is the shortest interval a schedule may have.
const MinEvery = time.Minute

// Spec is a parsed schedule: one of
//
//	every <duration>        every 6h, every 30m, every 1d
//	daily HH:MM             daily 02:00
//	weekly <day> HH:MM      weekly sun 04:00
//	after <job>             after backup
//	<5-field cron>          0 */4 * * *
//
// Times of day are in the target's time zone.
type Spec struct {
	text  string
	kind  int
	every time.Duration
	hour  int
	min   int
	day   time.Weekday
	cron  cron.Schedule
	after string
}

const (
	kindEvery = iota
	kindDaily
	kindWeekly
	kindCron
	kindAfter
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

var weekdays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// Parse reads a schedule.
func Parse(text string) (*Spec, error) {
	f := strings.Fields(strings.ToLower(text))
	s := &Spec{text: strings.Join(f, " ")}
	if len(f) == 0 {
		return nil, errors.New("the schedule is empty; write it like daily 02:00, every 6h, after backup or a 5-field cron expression")
	}
	switch f[0] {
	case "every":
		if len(f) != 2 {
			return nil, fmt.Errorf("%q: write every and one duration, such as every 6h", text)
		}
		d, err := parseEvery(f[1])
		if err != nil {
			return nil, fmt.Errorf("%q: %w", text, err)
		}
		s.kind, s.every = kindEvery, d
	case "daily":
		if len(f) != 2 {
			return nil, fmt.Errorf("%q: write daily and a time of day, such as daily 02:00", text)
		}
		h, m, err := parseClock(f[1])
		if err != nil {
			return nil, fmt.Errorf("%q: %w", text, err)
		}
		s.kind, s.hour, s.min = kindDaily, h, m
	case "weekly":
		if len(f) != 3 {
			return nil, fmt.Errorf("%q: write weekly, a day and a time of day, such as weekly sun 04:00", text)
		}
		d, ok := weekdays[f[1]]
		if !ok {
			return nil, fmt.Errorf("%q: %q is not a day; use mon, tue, wed, thu, fri, sat or sun", text, f[1])
		}
		h, m, err := parseClock(f[2])
		if err != nil {
			return nil, fmt.Errorf("%q: %w", text, err)
		}
		s.kind, s.day, s.hour, s.min = kindWeekly, d, h, m
	case "after":
		if len(f) != 2 || !slices.Contains(Jobs, f[1]) {
			return nil, fmt.Errorf("%q: write after and a job: backup, verify, prune or check", text)
		}
		s.kind, s.after = kindAfter, f[1]
	default:
		if len(f) != 5 {
			return nil, fmt.Errorf("%q is not a schedule; write it like daily 02:00, weekly sun 04:00, every 6h, after backup or a 5-field cron expression", text)
		}
		c, err := cronParser.Parse(s.text)
		if err != nil {
			return nil, fmt.Errorf("%q is not a valid cron expression: %w", text, err)
		}
		s.kind, s.cron = kindCron, c
	}
	return s, nil
}

// parseEvery reads the duration of an every schedule: whole days (7d) or
// Go units (6h, 90m, 1h30m).
func parseEvery(v string) (time.Duration, error) {
	var d time.Duration
	if n, ok := strings.CutSuffix(v, "d"); ok {
		days, err := strconv.ParseUint(n, 10, 16)
		if err != nil {
			return 0, fmt.Errorf("%q is not a duration; write it like 6h, 30m or 1d", v)
		}
		d = time.Duration(days) * 24 * time.Hour // #nosec G115 -- at most 65535 days
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, fmt.Errorf("%q is not a duration; write it like 6h, 30m or 1d", v)
		}
	}
	if d < MinEvery {
		return 0, fmt.Errorf("the interval must be at least %s", MinEvery)
	}
	if d%time.Minute != 0 {
		return 0, errors.New("the interval must be whole minutes")
	}
	return d, nil
}

// parseClock reads HH:MM.
func parseClock(v string) (int, int, error) {
	hs, ms, ok := strings.Cut(v, ":")
	h, herr := strconv.Atoi(hs)
	m, merr := strconv.Atoi(ms)
	if !ok || herr != nil || merr != nil || len(ms) != 2 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("%q is not a time of day; write it as HH:MM, such as 02:00", v)
	}
	return h, m, nil
}

// String is the schedule as written, normalized.
func (s *Spec) String() string { return s.text }

// After is the job this schedule follows, or "" for a timed schedule.
func (s *Spec) After() string { return s.after }

// Next returns the first slot strictly after t, in loc. Slots of daily,
// weekly and cron schedules follow the local wall clock: one whose time
// falls in a daylight-saving gap moves forward with the clock, and a time
// that occurs twice when clocks go back runs once. Every schedules are
// multiples of their interval, whatever the clock says. An after schedule
// has no slots of its own: Next returns the zero time.
func (s *Spec) Next(t time.Time, loc *time.Location) time.Time {
	switch s.kind {
	case kindEvery:
		// Every agent agrees on the slots, whatever its time zone or
		// start time.
		return t.Truncate(s.every).Add(s.every)
	case kindAfter:
		return time.Time{}
	}
	w := wall(t.In(loc))
	for range 8 {
		if w = s.nextWall(w); w.IsZero() {
			return time.Time{}
		}
		// In a repeated hour, the wall-clock time may map to the first
		// instance, before t: move on to the next slot.
		if n := fromWall(w, loc); n.After(t) {
			return n
		}
	}
	return time.Time{}
}

// nextWall returns the first wall-clock slot after w; both are wall-clock
// times written in UTC.
func (s *Spec) nextWall(w time.Time) time.Time {
	y, mo, d := w.Date()
	switch s.kind {
	case kindDaily:
		n := time.Date(y, mo, d, s.hour, s.min, 0, 0, time.UTC)
		if !n.After(w) {
			n = n.AddDate(0, 0, 1)
		}
		return n
	case kindWeekly:
		ahead := (int(s.day) - int(w.Weekday()) + 7) % 7
		n := time.Date(y, mo, d+ahead, s.hour, s.min, 0, 0, time.UTC)
		if !n.After(w) {
			n = n.AddDate(0, 0, 7)
		}
		return n
	case kindCron:
		return s.cron.Next(w)
	}
	return time.Time{}
}

// wall is t's local wall-clock time, written in UTC so it has no
// daylight-saving jumps.
func wall(t time.Time) time.Time {
	y, mo, d := t.Date()
	return time.Date(y, mo, d, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

// fromWall returns the instant loc's clock shows w. A time skipped when
// clocks go forward becomes the instant that far past the jump, as the
// clock moved on.
func fromWall(w time.Time, loc *time.Location) time.Time {
	y, mo, d := w.Date()
	n := time.Date(y, mo, d, w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc)
	if got := wall(n); !got.Equal(w) {
		n = n.Add(w.Sub(got))
	}
	return n
}

// cronSample is how many slots a cron schedule's interval is judged
// from.
const cronSample = 32

// Interval is the schedule's shortest and longest gap between slots,
// judged around at. Grace and jitter use the shortest, so they never let
// one run slip into the next; the dead-man's switch uses the longest, so a
// schedule's quiet stretch does not raise it. An after schedule has none:
// both are zero.
func (s *Spec) Interval(at time.Time, loc *time.Location) (shortest, longest time.Duration) {
	switch s.kind {
	case kindEvery:
		return s.every, s.every
	case kindDaily:
		return 24 * time.Hour, 24 * time.Hour
	case kindWeekly:
		return 7 * 24 * time.Hour, 7 * 24 * time.Hour
	case kindCron:
		prev := s.Next(at, loc)
		for range cronSample {
			n := s.Next(prev, loc)
			if n.IsZero() {
				break
			}
			gap := n.Sub(prev)
			if shortest == 0 || gap < shortest {
				shortest = gap
			}
			longest = max(longest, gap)
			prev = n
		}
	}
	return shortest, longest
}
