// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSchedule(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": `
targets:
  prod-pg:
    engine: postgres
    schedule:
      backup: "daily 02:00"
      verify: "weekly sun 04:00"
      prune:  "after backup"
    timezone: Africa/Lagos
`})
	c, err := Load(filepath.Join(dir, "config.yaml"), []string{"PENTYM_TARGETS__PROD_PG__SCHEDULE__CHECK=0 3 * * 1"})
	if err != nil {
		t.Fatal(err)
	}
	tg := c.Targets["prod-pg"]
	want := map[string]string{"backup": "daily 02:00", "verify": "weekly sun 04:00", "prune": "after backup", "check": "0 3 * * 1"}
	if got := tg.Schedule.Jobs(); len(got) != len(want) || got["backup"] != want["backup"] || got["check"] != want["check"] {
		t.Errorf("schedule = %v, want %v", got, want)
	}
	if got := tg.Schedule.NeedsFullSlot(); !slices.Equal(got, []string{"verify", "prune", "check"}) {
		t.Errorf("NeedsFullSlot = %v", got)
	}
	loc, err := tg.Location()
	if err != nil || loc.String() != "Africa/Lagos" {
		t.Errorf("Location = %v, %v", loc, err)
	}
	specs, err := tg.Schedule.Specs()
	if err != nil || specs["prune"].After() != "backup" {
		t.Errorf("Specs = %v, %v", specs, err)
	}
	// No time zone means UTC.
	if loc, _ := (Target{}).Location(); loc != time.UTC {
		t.Errorf("default location = %v", loc)
	}
}

func TestScheduleInvalid(t *testing.T) {
	for _, tt := range []struct{ yaml, want string }{
		{"schedule:\n      backup: daily 25:00", `target t: schedule.backup: "daily 25:00": "25:00" is not a time of day`},
		{"schedule:\n      verify: every 10s", `target t: schedule.verify: "every 10s": the interval must be at least 1m0s`},
		{"schedule:\n      prune: after backup", "target t: schedule: prune runs after backup, which has no schedule"},
		{"schedule:\n      prune: after check\n      check: after prune", "run after each other in a loop"},
		{"schedule:\n      backup: 0 0 30 2 *", `target t: schedule.backup "0 0 30 2 *" never runs`},
		{"schedule:\n      restore: daily 02:00", "restore"},
		{"timezone: Mars/Olympus", `target t: timezone "Mars/Olympus" is not an IANA time zone`},
		{"timezone: Local", `target t: timezone "Local" is not an IANA time zone`},
	} {
		dir := files(t, map[string]string{"config.yaml": "targets:\n  t:\n    engine: postgres\n    " + tt.yaml + "\n"})
		_, err := Load(filepath.Join(dir, "config.yaml"), nil)
		wantConfigError(t, err, IDInvalid, tt.want)
	}
}
