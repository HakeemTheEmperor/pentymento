// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// DefaultPITRWindow is how far back point-in-time recovery reaches when
// retention.pitr_window is not set (PRD 7.10).
const DefaultPITRWindow = 7 * 24 * time.Hour

// Retention defaults (PRD 7.10): the snapshot rules init writes, and how
// long events and the journal are kept.
const (
	DefaultKeepLast    = 3
	DefaultKeepDaily   = 7
	DefaultKeepWeekly  = 4
	DefaultKeepMonthly = 6
	DefaultKeepYearly  = 0
	DefaultEvents      = 90 * 24 * time.Hour
	DefaultJournal     = 365 * 24 * time.Hour
)

// Retention configures what the repository keeps (PRD 7.10).
type Retention struct {
	// PITRWindow is how far back point-in-time recovery must reach; zero
	// means DefaultPITRWindow.
	PITRWindow Duration `yaml:"pitr_window"`
	// Snapshots are the grandfather-father-son rules.
	Snapshots SnapshotRules `yaml:"snapshots"`
	// Events is how long destructive events are kept; zero means
	// DefaultEvents.
	Events Duration `yaml:"events"`
	// Journal is how long journal entries are kept before they are
	// summarised by month; zero means DefaultJournal.
	Journal Duration `yaml:"journal"`
}

// SnapshotRules are the snapshot rules (PRD 7.10): a snapshot is kept if
// any rule keeps it. A count left out takes its default; 0 turns the rule
// off.
type SnapshotRules struct {
	KeepLast    *int `yaml:"keep_last"`
	KeepDaily   *int `yaml:"keep_daily"`
	KeepWeekly  *int `yaml:"keep_weekly"`
	KeepMonthly *int `yaml:"keep_monthly"`
	KeepYearly  *int `yaml:"keep_yearly"`
	// KeepWithin keeps every snapshot that ended within this long of the
	// newest one; zero keeps none by this rule.
	KeepWithin Duration `yaml:"keep_within"`
}

// Rules are snapshot rules with their defaults filled in.
type Rules struct {
	Last, Daily, Weekly, Monthly, Yearly int
	Within                               time.Duration
}

// Resolved fills in the defaults.
func (s SnapshotRules) Resolved() Rules {
	get := func(p *int, def int) int {
		if p == nil {
			return def
		}
		return *p
	}
	return Rules{
		Last: get(s.KeepLast, DefaultKeepLast), Daily: get(s.KeepDaily, DefaultKeepDaily),
		Weekly: get(s.KeepWeekly, DefaultKeepWeekly), Monthly: get(s.KeepMonthly, DefaultKeepMonthly),
		Yearly: get(s.KeepYearly, DefaultKeepYearly), Within: time.Duration(s.KeepWithin),
	}
}

func (s SnapshotRules) validate() error {
	for _, r := range []struct {
		name string
		v    *int
	}{{"keep_last", s.KeepLast}, {"keep_daily", s.KeepDaily}, {"keep_weekly", s.KeepWeekly}, {"keep_monthly", s.KeepMonthly}, {"keep_yearly", s.KeepYearly}} {
		if r.v != nil && *r.v < 0 {
			return fmt.Errorf("retention.snapshots.%s must be 0 or more, not %d", r.name, *r.v)
		}
	}
	return nil
}

// Window is the configured PITR window.
func (r Retention) Window() time.Duration {
	if r.PITRWindow == 0 {
		return DefaultPITRWindow
	}
	return time.Duration(r.PITRWindow)
}

// EventsFor is how long events are kept.
func (r Retention) EventsFor() time.Duration {
	if r.Events == 0 {
		return DefaultEvents
	}
	return time.Duration(r.Events)
}

// JournalFor is how long journal entries are kept.
func (r Retention) JournalFor() time.Duration {
	if r.Journal == 0 {
		return DefaultJournal
	}
	return time.Duration(r.Journal)
}

// CatchUp configures catch-up (PRD 5.3).
type CatchUp struct {
	// Auto lets status run catch-up itself when a target's lease has
	// expired; off, status prints the command instead.
	Auto bool `yaml:"auto"`
}

// Duration is a length of time written with days as well as Go's units,
// such as 7d, 36h or 1d12h.
type Duration time.Duration

// ParseDuration reads a Duration: whole days (d) followed by Go duration
// units (h, m, s), at least one of them, greater than zero.
func ParseDuration(s string) (time.Duration, error) {
	bad := fmt.Errorf("%q is not a duration; write it like 7d, 36h or 1d12h", s)
	var d time.Duration
	rest := s
	if days, after, ok := strings.Cut(s, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 16)
		if err != nil || days == "" || days[0] == '+' {
			return 0, bad
		}
		d, rest = time.Duration(n)*24*time.Hour, after // #nosec G115 -- at most 65535 days
	}
	if rest != "" {
		if rest[0] < '0' || rest[0] > '9' {
			return 0, bad
		}
		r, err := time.ParseDuration(rest)
		if err != nil {
			return 0, bad
		}
		d += r
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q: a duration must be greater than zero", s)
	}
	return d, nil
}

// UnmarshalYAML reads a duration such as 7d.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: a duration is a single value, such as 7d", n.Line)
	}
	v, err := ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// String writes the duration in the form ParseDuration reads.
func (d Duration) String() string {
	t := time.Duration(d)
	days := t / (24 * time.Hour)
	rest := t % (24 * time.Hour)
	out := ""
	if days > 0 {
		out = strconv.FormatInt(int64(days), 10) + "d"
	}
	if rest > 0 || days == 0 {
		r := rest.String() // such as 12h0m0s: drop the zero units
		if strings.HasSuffix(r, "m0s") {
			r = strings.TrimSuffix(r, "0s")
		}
		if strings.HasSuffix(r, "h0m") {
			r = strings.TrimSuffix(r, "0m")
		}
		out += r
	}
	return out
}
