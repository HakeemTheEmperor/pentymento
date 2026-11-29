// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package scheduler

import (
	"hash/fnv"
	"time"
)

// Scheduling defaults (PRD 9.1).
const (
	// MaxGrace bounds the missed-run grace window.
	MaxGrace = 6 * time.Hour
	// MaxJitter bounds a target's jitter.
	MaxJitter = 5 * time.Minute
	// DeadManMargin is the least a backup may be late by before the
	// dead-man's switch fires.
	DeadManMargin = time.Hour
	// HeavyJobs is how many heavy jobs an agent runs at once.
	HeavyJobs = 1
)

// Grace is how late a missed run may still start: the smaller of 6 h and
// half the interval.
func Grace(interval time.Duration) time.Duration { return min(MaxGrace, interval/2) }

// Jitter is a target's fixed offset from its slots: the same for every
// run, so it is predictable, but different between targets, so agents do
// not all hit storage at the same instant. It is below the smaller of
// 5 min and 10% of the interval, in whole seconds.
func Jitter(targetID string, interval time.Duration) time.Duration {
	limit := min(MaxJitter, interval/10)
	if limit < time.Second {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(targetID))
	secs := int64(limit / time.Second)
	return time.Duration(int64(h.Sum64()%uint64(secs))) * time.Second // #nosec G115 -- below secs
}

// DeadManAfter is how long after the last successful backup the dead-man's
// switch fires: 1.5× the interval, and at least the interval plus 1 h.
func DeadManAfter(interval time.Duration) time.Duration {
	return max(interval*3/2, interval+DeadManMargin)
}

// DeadMan is the dead-man's switch's reading for a target with a backup
// schedule.
type DeadMan struct {
	// Interval is the backup schedule's longest gap between slots.
	Interval time.Duration
	// After is how long a backup may be missing: DeadManAfter(Interval).
	After time.Duration
	// Since is when the last successful backup ended, or, before the
	// first, when the clock started (such as when the repository was
	// created).
	Since time.Time
	// Deadline is Since plus After.
	Deadline time.Time
	// Overdue is true once now is past the deadline.
	Overdue bool
}

// CheckDeadMan applies the dead-man's switch: it returns nil when spec is
// not a timed schedule.
func CheckDeadMan(spec *Spec, loc *time.Location, since, now time.Time) *DeadMan {
	if spec == nil || spec.After() != "" {
		return nil
	}
	_, longest := spec.Interval(now, loc)
	if longest == 0 {
		return nil
	}
	d := &DeadMan{Interval: longest, After: DeadManAfter(longest), Since: since}
	d.Deadline = since.Add(d.After)
	d.Overdue = now.After(d.Deadline)
	return d
}
