// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// envSoak turns the soak test on (PRD 10.1) and says how long it runs the
// agent, such as 3h. The nightly pipeline sets it.
const envSoak = "PENTYM_TEST_SOAK"

// The metrics the soak test watches for leaks: the agent's own standard
// Go and process metrics.
const (
	mGoroutines = "go_goroutines"
	mFDs        = "process_open_fds"
	mHeap       = "go_memstats_heap_alloc_bytes"
	mRSS        = "process_resident_memory_bytes"
)

// TestSoak (PRD 10.1) runs the agent for hours while both databases are
// under load, with scheduled backups, prunes, checks and verifies. For the
// first two thirds it is killed at random and started again, and must
// catch up each time. For the last third it runs undisturbed: its memory,
// goroutines and open files must stay flat, its lag bounded, and its
// scheduled jobs must succeed. In the end the captured logs must have no
// gap, and every row must restore.
func TestSoak(t *testing.T) {
	v := os.Getenv(envSoak)
	if v == "" {
		t.Skipf("set %s to a duration, such as 3h, to run the soak test", envSoak)
	}
	total, err := time.ParseDuration(v)
	if err != nil || total < 10*time.Minute {
		t.Fatalf("%s=%q is not a duration of at least 10m", envSoak, v)
	}
	seed := rand.Uint64() // #nosec G404 -- test choices
	t.Logf("%s, seed %d", total, seed)
	rng := rand.New(rand.NewPCG(seed, 0)) // #nosec G404 -- test choices

	bin := buildPentym(t)
	pg, mg := demoPostgres(t), demoMongoDB(t)
	// The jobs' intervals at 3h: backups every 10 minutes, a check and a
	// prune every 20, a verify every 30.
	every := func(part time.Duration) string {
		return fmt.Sprintf("every %dm", max(1, int((total/part).Minutes())))
	}
	schedule := "    schedule:\n      backup: " + every(18) + "\n      verify: " + every(6) + "\n      check: " + every(9) + "\n"
	r := newRig(t, bin, "  path: "+strconv.Quote(filepath.Join(t.TempDir(), "repo"))+"\n", "  write_only: false\n",
		"retention:\n  pitr_window: 1h\n  snapshots: {keep_last: 3, keep_daily: 0, keep_weekly: 0, keep_monthly: 0}\n"+
			"targets:\n"+pgTargetConfig(pg.addr())+schedule+"      prune: "+every(9)+"\n"+mgTargetConfig(mg.TargetURI)+schedule)
	r.agentKey = "env:DEMO_KEY1" // scheduled verify, check and prune read backups
	targets := []string{"demo-pg", "demo-mg"}
	for _, name := range targets {
		r.must(t, "backup", name)
	}
	events := demoEvents(t, mg.URI)

	a := r.startAgent(t)
	r.waitCapture(t, a, 3*time.Minute, targets...)
	load := &demoLoad{pg: pg, mongoURI: mg.URI}
	t.Cleanup(load.stop)
	if err := load.start(); err != nil {
		t.Fatal(err)
	}

	const sampleEvery = 30 * time.Second
	// behindLimit is how long capture may lag beyond maxLag while the
	// agent runs undisturbed.
	const behindLimit = 2 * time.Minute
	start := time.Now()
	killsEnd, end := start.Add(total*2/3), start.Add(total)
	kills := 0
	for {
		next := time.Now().Add(total/24 + time.Duration(rng.Int64N(int64(total/12))))
		if next.After(killsEnd) {
			break
		}
		for time.Now().Before(next) {
			r.waitCapture(t, a, behindLimit, targets...)
			time.Sleep(min(sampleEvery, max(0, time.Until(next))))
		}
		a.kill()
		kills++
		a = r.startAgent(t)
		// The killed agent's lease must expire first: two minutes.
		took := r.waitCapture(t, a, 6*time.Minute, targets...)
		t.Logf("%s: kill %d; capture caught up in %s", time.Since(start).Round(time.Second), kills, took.Round(time.Second))
	}
	if kills == 0 {
		t.Error("the agent was never killed")
	}

	// Undisturbed from here.
	quiet := time.Now()
	half := quiet.Add(end.Sub(quiet) / 2)
	early, late := map[string][]float64{}, map[string][]float64{}
	worst := 0.0
	for time.Now().Before(end) {
		time.Sleep(sampleEvery)
		r.waitCapture(t, a, behindLimit, targets...)
		m := r.metrics()
		for _, name := range targets {
			worst = max(worst, m[lagMetric(name)])
		}
		samples := early
		if time.Now().After(half) {
			samples = late
		}
		line := ""
		for _, name := range []string{mGoroutines, mFDs, mHeap, mRSS} {
			v, ok := m[name]
			if !ok {
				t.Fatalf("the agent does not report %s", name)
			}
			samples[name] = append(samples[name], v)
			line += fmt.Sprintf(" %s %.0f", name, v)
		}
		t.Logf("%s:%s", time.Since(start).Round(time.Second), line)
	}
	t.Logf("worst lag undisturbed: %.0f s", worst)
	// Jobs come and go, so the low end of each half is the agent at rest.
	// It is the 10th percentile, not the lowest sample: the heap dips
	// now and then, about 20 MB below its usual low of about 43 MB, and
	// a dip in only one half made the lowest samples differ by 2x
	// without any growth. The slack is for what rest itself varies by.
	for _, c := range []struct {
		name          string
		factor, slack float64
	}{{mGoroutines, 1, 5}, {mFDs, 1, 5}, {mHeap, 1.25, 8 << 20}, {mRSS, 1.25, 16 << 20}} {
		if len(early[c.name]) == 0 || len(late[c.name]) == 0 {
			t.Errorf("%s: no samples in one half of the undisturbed run", c.name)
			continue
		}
		e, l := lowTenth(early[c.name]), lowTenth(late[c.name])
		t.Logf("%s at rest: %.0f, then %.0f", c.name, e, l)
		if l > e*c.factor+c.slack {
			t.Errorf("%s grew from %.0f to %.0f", c.name, e, l)
		}
	}

	load.stop()
	if load.mongoErr != nil {
		t.Errorf("the MongoDB load: %v", load.mongoErr)
	}
	p := r.markRestorePoint(t, pg, events)
	a.stop(t)
	soakJobs(t, r, quiet, end)
	r.noGaps(t)
	r.check(t, "at the end")
	r.restoreAndCompare(t, p, pg, events)
	for _, name := range targets {
		r.must(t, "verify", name, "--level", "standard")
	}
	if t.Failed() {
		t.Logf("the agent's log ends:\n%s", a.log.tail(30000))
	}
}

// lowTenth is the 10th percentile of samples, which must not be empty:
// the low end, without one unusual sample deciding it.
func lowTenth(samples []float64) float64 {
	s := slices.Sorted(slices.Values(samples))
	return s[(len(s)-1)/10]
}

// TestLowTenth: v1.0.0-rc.1's soak, whose heap did not grow, failed the
// lowest-sample check (20.3 MB, then 42.4 MB); the 10th percentile passes
// it, and still fails a heap that grows by 30 MB.
func TestLowTenth(t *testing.T) {
	const mb = 1 << 20
	steady := func(dip bool) []float64 {
		var s []float64
		for i := range 62 {
			s = append(s, float64(43+i%20)*mb) // 43 to 62 MB
		}
		if dip {
			s[30] = 20.3 * mb
		}
		return s
	}
	grew := func(s []float64) bool { return lowTenth(s) > lowTenth(steady(true))*1.25+8*mb }
	if lowTenth(steady(true)) != lowTenth(steady(false)) {
		t.Errorf("one dip moved the 10th percentile: %.0f, %.0f", lowTenth(steady(true)), lowTenth(steady(false)))
	}
	if grew(steady(false)) {
		t.Error("a steady heap counted as growth")
	}
	leak := steady(false)
	for i := range leak {
		leak[i] += 30 * mb
	}
	if !grew(leak) {
		t.Error("30 MB of growth was not caught")
	}
	if got := lowTenth([]float64{5}); got != 5 {
		t.Errorf("one sample: %v", got)
	}
}

// soakJobs checks the scheduled jobs of the undisturbed part. A lock left
// by the last kill blocks jobs until it is 30 minutes old, so failures
// count only after that.
func soakJobs(t *testing.T, r *rig, quiet, end time.Time) {
	t.Helper()
	const staleLock = 31 * time.Minute
	for name, jobs := range map[string][]string{"demo-pg": {"backup", "verify", "check", "prune"}, "demo-mg": {"backup", "verify", "check"}} {
		var h struct {
			Entries []repo.JournalEntry `json:"entries"`
		}
		if err := json.Unmarshal([]byte(r.must(t, "--json", "history", name)), &h); err != nil {
			t.Fatal(err)
		}
		for _, job := range jobs {
			ok := 0
			for _, e := range h.Entries {
				if e.Operation != "scheduled-"+job || e.Start.Before(quiet) {
					continue
				}
				switch {
				case e.Result == repo.ResultOK:
					ok++
				case e.Result == repo.ResultFailed && e.Start.After(quiet.Add(staleLock)):
					t.Errorf("%s: scheduled %s at %s failed: %s", name, job, e.Start.Format(time.TimeOnly), e.Detail)
				case e.Result == repo.ResultFailed:
					t.Logf("%s: scheduled %s at %s failed: %s", name, job, e.Start.Format(time.TimeOnly), strings.TrimSpace(e.Detail))
				}
			}
			t.Logf("%s: %d scheduled %s runs succeeded undisturbed", name, ok, job)
			if ok == 0 && end.Sub(quiet) > staleLock {
				t.Errorf("%s: no scheduled %s succeeded undisturbed", name, job)
			}
		}
	}
}
