// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The README's "By the numbers" sits between these markers, and only
// report writes between them, from measured results.
const (
	readmeBegin = "<!-- bench:begin: written by `make bench-report` from bench/results; do not edit -->"
	readmeEnd   = "<!-- bench:end -->"
)

// noResults is the section before anything has been measured: no figure
// appears before it is measured (PRD 10.3).
const noResults = "Benchmarks are measured with `make bench` on documented hardware and published here, with their raw data in [bench/](bench/README.md), alongside v1.0. Until then this section has no figures.\n"

// Stat is a value's median, minimum and maximum over runs.
type Stat struct {
	Median, Min, Max float64
	Runs             int
}

func stat(values []float64) Stat {
	if len(values) == 0 {
		return Stat{}
	}
	v := append([]float64(nil), values...)
	sort.Float64s(v)
	m := v[len(v)/2]
	if len(v)%2 == 0 {
		m = (v[len(v)/2-1] + v[len(v)/2]) / 2
	}
	return Stat{Median: m, Min: v[0], Max: v[len(v)-1], Runs: len(v)}
}

// group is the runs of one measurement.
type groupKey struct {
	Metric, Engine, Tool, Case string
	SizeGB                     float64
}

type group struct {
	key      groupKey
	values   map[string][]float64
	failures []string
}

func (g *group) stat(name string) Stat { return stat(g.values[name]) }

// groups gathers records by measurement, in a stable order.
func groups(recs []Record) []*group {
	byKey := map[groupKey]*group{}
	var order []groupKey
	for _, r := range recs {
		k := groupKey{r.Metric, r.Engine, r.Tool, r.Case, r.SizeGB}
		g, ok := byKey[k]
		if !ok {
			g = &group{key: k, values: map[string][]float64{}}
			byKey[k] = g
			order = append(order, k)
		}
		if r.Failure != "" {
			g.failures = append(g.failures, r.Failure)
			continue
		}
		for n, v := range r.Values {
			g.values[n] = append(g.values[n], v)
		}
	}
	out := make([]*group, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

func find(gs []*group, metric, engine, tool, cas string, size float64) *group {
	for _, g := range gs {
		k := g.key
		if k.Metric == metric && k.Engine == engine && k.Tool == tool && k.Case == cas && (size == 0 || k.SizeGB == size) {
			return g
		}
	}
	return nil
}

func fmtBytes(b float64) string {
	switch {
	case b >= 1e9:
		return fmt.Sprintf("%.1f GB", b/1e9)
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MiB", b/(1<<20))
	default:
		return fmt.Sprintf("%.0f KiB", b/1024)
	}
}

func fmtSeconds(s float64) string {
	switch {
	case s >= 3600:
		return fmt.Sprintf("%dh %02dm", int(s/3600), int(math.Mod(s, 3600)/60))
	case s >= 60:
		return fmt.Sprintf("%dm %02ds", int(s/60), int(math.Mod(s, 60)))
	case s >= 10:
		return fmt.Sprintf("%.0f s", s)
	default:
		return fmt.Sprintf("%.1f s", s)
	}
}

// withRange shows a median with its minimum and maximum over runs.
func withRange(s Stat, f func(float64) string) string {
	if s.Runs == 0 {
		return "—"
	}
	if s.Runs == 1 || s.Min == s.Max {
		return f(s.Median)
	}
	return fmt.Sprintf("%s (%s–%s)", f(s.Median), f(s.Min), f(s.Max))
}

var toolLabel = map[string]string{
	"pentym": "pentym", "baseline": "dump + gzip + upload", "pgbackrest": "pgBackRest", "walg": "WAL-G", "pbm": "Percona Backup for MongoDB", "none": "—",
}

var engineLabel = map[string]string{"postgres": "Postgres", "mongodb": "MongoDB"}

// summary renders every measurement of a run as Markdown tables; notes
// says the run has a notes.md beside it, which it links.
func summary(env Environment, recs []Record, notes bool) string {
	gs := groups(recs)
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# Benchmark results, %s", env.Start.Format("2006-01-02"))
	w("")
	if env.Runs == 1 {
		w("Measured with `make bench` (bench/README.md): one run of each measurement.")
	} else {
		w("Measured with `make bench` (bench/README.md): median of %d runs, with the minimum and maximum in brackets.", env.Runs)
	}
	if notes {
		w("")
		w("How this run was put together, and what to know reading it: [notes.md](notes.md).")
	}
	w("")
	w("| Machine | |")
	w("| --- | --- |")
	w("| Instance | %s, %s |", orUnknown(env.InstanceType), orUnknown(env.Region))
	w("| CPU | %s, %d vCPU |", orUnknown(env.CPU), env.CPUs)
	w("| Memory | %s |", fmtBytes(float64(env.MemoryBytes)))
	w("| Data disk | %s |", orUnknown(env.Disk))
	w("| Storage | S3, %s |", env.S3)
	w("| Kernel | %s |", orUnknown(env.Kernel))
	names := make([]string, 0, len(env.Versions))
	for n := range env.Versions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		w("| %s | %s |", n, env.Versions[n])
	}
	section := func(metric, title, head string, row func(g *group) string) {
		var rows []string
		for _, g := range gs {
			if g.key.Metric != metric {
				continue
			}
			r := row(g)
			if len(g.failures) > 0 {
				r += fmt.Sprintf(" %d failed: %s |", len(g.failures), strings.ReplaceAll(tail(g.failures[0], 200), "|", "/"))
			} else {
				r += " |"
			}
			rows = append(rows, r)
		}
		if len(rows) == 0 {
			return
		}
		w("")
		w("## %s", title)
		w("")
		w("%s Failures |", head)
		w("%s --- |", strings.Repeat("| --- ", strings.Count(head, "|")-1)+"|")
		for _, r := range rows {
			w("%s", r)
		}
	}
	section(mPeakMemory, "1. Peak memory of one backup", "| Engine | Tool | Dataset | Database | Peak memory | Time | CPU |", func(g *group) string {
		return fmt.Sprintf("| %s | %s | %g GB | %s | %s | %s | %s |", engineLabel[g.key.Engine], toolLabel[g.key.Tool], g.key.SizeGB,
			fmtBytes(g.stat("db_bytes").Median), withRange(g.stat("peak_rss_bytes"), fmtBytes), withRange(g.stat("seconds"), fmtSeconds),
			withRange(g.stat("cpu_seconds"), fmtSeconds))
	})
	section(mStorage, "2. Storage after daily backups", "| Engine | Tool | Database | Days | Stored | Backups alone |", func(g *group) string {
		backups := "—"
		if s := g.stat("backup_bytes"); s.Runs > 0 {
			backups = withRange(s, fmtBytes)
		}
		return fmt.Sprintf("| %s | %s | %s | %.0f | %s | %s |", engineLabel[g.key.Engine], toolLabel[g.key.Tool], fmtBytes(g.stat("db_bytes").Median),
			g.stat("days").Median, withRange(g.stat("stored_bytes"), fmtBytes), backups)
	})
	section(mUndo, "3. Time to undo a drop", "| Engine | Tool | Dataset | Time |", func(g *group) string {
		return fmt.Sprintf("| %s | %s | %g GB | %s |", engineLabel[g.key.Engine], toolLabel[g.key.Tool], g.key.SizeGB, withRange(g.stat("seconds"), fmtSeconds))
	})
	section(mOverhead, "4. Database overhead", "| Engine | Tool | Condition | Throughput | p50 latency | p99 latency |", func(g *group) string {
		return fmt.Sprintf("| %s | %s | %s | %s/s | %s | %s |", engineLabel[g.key.Engine], toolLabel[g.key.Tool], g.key.Case,
			withRange(g.stat("tps"), fmtNum), withRange(g.stat("p50_ms"), fmtMS), withRange(g.stat("p99_ms"), fmtMS))
	})
	section(mLag, "5. Capture lag", "| Engine | Rate | Achieved | p50 lag | p99 lag |", func(g *group) string {
		return fmt.Sprintf("| %s | %s | %s/s | %s | %s |", engineLabel[g.key.Engine], g.key.Case, withRange(g.stat("achieved"), fmtNum),
			withRange(g.stat("lag_p50_seconds"), fmtSeconds), withRange(g.stat("lag_p99_seconds"), fmtSeconds))
	})
	return b.String()
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "not recorded"
	}
	return s
}

func fmtNum(v float64) string {
	if v >= 100 {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

func fmtMS(v float64) string { return fmt.Sprintf("%.1f ms", v) }

// headline renders README's "By the numbers" from a run: the five headline
// metrics (PRD 10.3), pentym against the baseline, every figure measured.
func headline(env Environment, recs []Record, dir string) string {
	gs := groups(recs)
	var rows []string
	add := func(metric string, cells ...string) {
		rows = append(rows, "| "+metric+" | "+strings.Join(cells, " | ")+" |")
	}
	med := func(g *group, name string, f func(float64) string) string {
		if g == nil || g.stat(name).Runs == 0 {
			return "—"
		}
		return f(g.stat(name).Median)
	}
	cell := func(engine string, f func(engine string) string) string { return f(engine) }
	sizes := map[string][]float64{}
	for _, g := range gs {
		if g.key.Metric == mPeakMemory && g.key.Tool == "pentym" && g.stat("peak_rss_bytes").Runs > 0 {
			sizes[g.key.Engine] = append(sizes[g.key.Engine], g.key.SizeGB)
		}
	}
	memory := func(engine string) string {
		var parts []string
		for _, s := range sizes[engine] {
			parts = append(parts, fmt.Sprintf("%s at %g GB", med(find(gs, mPeakMemory, engine, "pentym", "", s), "peak_rss_bytes", fmtBytes), s))
		}
		if len(parts) == 0 {
			return "—"
		}
		return strings.Join(parts, ", ")
	}
	add("Peak memory of a pentym backup", cell("postgres", memory), cell("mongodb", memory))
	stored := func(engine string) string {
		p, b := find(gs, mStorage, engine, "pentym", "", 0), find(gs, mStorage, engine, "baseline", "", 0)
		if p == nil || b == nil || p.stat("stored_bytes").Runs == 0 || b.stat("stored_bytes").Runs == 0 {
			return "—"
		}
		return fmt.Sprintf("%s for %.0f daily snapshots of %s, against %s of gzipped dumps",
			med(p, "stored_bytes", fmtBytes), p.stat("days").Median, med(p, "db_bytes", fmtBytes), med(b, "stored_bytes", fmtBytes))
	}
	add("Storage after daily backups", cell("postgres", stored), cell("mongodb", stored))
	undo := func(engine string) string {
		big := 0.0
		for _, g := range gs {
			if g.key.Metric == mUndo && g.key.Engine == engine && g.key.Tool == "pentym" && g.stat("seconds").Runs > 0 {
				big = math.Max(big, g.key.SizeGB)
			}
		}
		p, b := find(gs, mUndo, engine, "pentym", "", big), find(gs, mUndo, engine, "baseline", "", big)
		if big == 0 || p == nil {
			return "—"
		}
		s := fmt.Sprintf("%s at %g GB, later writes kept", med(p, "seconds", fmtSeconds), big)
		if b != nil && b.stat("seconds").Runs > 0 {
			s += fmt.Sprintf("; restoring the last dump: %s, later writes lost", med(b, "seconds", fmtSeconds))
		}
		return s
	}
	add("Time to undo a drop", cell("postgres", undo), cell("mongodb", undo))
	over := func(engine string) string {
		off := find(gs, mOverhead, engine, "none", "off", 0)
		if off == nil || off.stat("tps").Runs == 0 {
			return "—"
		}
		base := off.stat("tps").Median
		var parts []string
		for _, c := range []string{"capturing", "capturing + backup at 50MB/s", "capturing + backup"} {
			g := find(gs, mOverhead, engine, "pentym", c, 0)
			if g == nil || g.stat("tps").Runs == 0 {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s: %+.1f%% throughput, p99 %s", c, (g.stat("tps").Median/base-1)*100, med(g, "p99_ms", fmtMS)))
		}
		if len(parts) == 0 {
			return "—"
		}
		return fmt.Sprintf("agent off: p99 %s; ", med(off, "p99_ms", fmtMS)) + strings.Join(parts, "; ")
	}
	add("Database overhead", cell("postgres", over), cell("mongodb", over))
	lagCell := func(engine string) string {
		var parts []string
		for _, g := range gs {
			if g.key.Metric == mLag && g.key.Engine == engine && g.stat("lag_p50_seconds").Runs > 0 {
				parts = append(parts, fmt.Sprintf("%s: p50 %s, p99 %s", g.key.Case, med(g, "lag_p50_seconds", fmtSeconds), med(g, "lag_p99_seconds", fmtSeconds)))
			}
		}
		if len(parts) == 0 {
			return "—"
		}
		return strings.Join(parts, "; ")
	}
	add("Capture lag", cell("postgres", lagCell), cell("mongodb", lagCell))
	var b strings.Builder
	b.WriteString("| Metric | Postgres | MongoDB |\n| --- | --- | --- |\n")
	for _, r := range rows {
		b.WriteString(r + "\n")
	}
	runs := fmt.Sprintf("Medians of %d runs", env.Runs)
	if env.Runs == 1 {
		runs = "One run"
	}
	fmt.Fprintf(&b, "\n%s on %s in %s (%s, %d vCPU, %s), %s. Every tool, the reference tools included, with ranges and raw data: [%s](%s).\n",
		runs, orUnknown(env.InstanceType), orUnknown(env.Region), orUnknown(env.CPU), env.CPUs, fmtBytes(float64(env.MemoryBytes)),
		env.Start.Format("2006-01-02"), filepath.ToSlash(filepath.Join(dir, "summary.md")), filepath.ToSlash(filepath.Join(dir, "summary.md")))
	return b.String()
}

// replaceSection puts body between the README's markers.
func replaceSection(readme, body string) (string, error) {
	i := strings.Index(readme, readmeBegin)
	j := strings.Index(readme, readmeEnd)
	if i < 0 || j < i {
		return "", errors.New("README.md has no bench markers")
	}
	return readme[:i+len(readmeBegin)] + "\n\n" + body + "\n" + readme[j:], nil
}

// section is what is between the README's markers.
func section(readme string) (string, bool) {
	i := strings.Index(readme, readmeBegin)
	j := strings.Index(readme, readmeEnd)
	if i < 0 || j < i {
		return "", false
	}
	return strings.TrimSpace(readme[i+len(readmeBegin) : j]), true
}

// published finds the newest results directory under root, by name:
// directories are named by date.
func published(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	newest := ""
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(root, e.Name(), "raw.jsonl")); err == nil && e.Name() > newest {
				newest = e.Name()
			}
		}
	}
	if newest == "" {
		return "", nil
	}
	return filepath.Join(root, newest), nil
}

// expected is what README's section must hold: the newest results, or the
// note that nothing is measured yet.
func expected(root, dirForLink string) (string, error) {
	dir, err := published(root)
	if err != nil || dir == "" {
		return noResults, err
	}
	recs, err := readRecords(filepath.Join(dir, "raw.jsonl"))
	if err != nil {
		return "", err
	}
	var env Environment
	b, err := os.ReadFile(filepath.Join(dir, "environment.json")) // #nosec G304 -- results in the repository
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return "", err
	}
	return headline(env, recs, filepath.Join(dirForLink, filepath.Base(dir))), nil
}

// cmdReport writes a run's summary.md and README's "By the numbers" from
// the newest results.
func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	in := fs.String("in", "", "a results directory; default every directory under bench/results")
	readme := fs.String("readme", "README.md", "the README to update; empty to leave it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dirs := []string{*in}
	if *in == "" {
		entries, _ := os.ReadDir(filepath.Join("bench", "results"))
		dirs = nil
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join("bench", "results", e.Name()))
			}
		}
	}
	for _, d := range dirs {
		recs, err := readRecords(filepath.Join(d, "raw.jsonl"))
		if err != nil {
			return err
		}
		var env Environment
		b, err := os.ReadFile(filepath.Join(d, "environment.json")) // #nosec G304 -- a results directory named by the user
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &env); err != nil {
			return err
		}
		_, err = os.Stat(filepath.Join(d, "notes.md"))
		if err := os.WriteFile(filepath.Join(d, "summary.md"), []byte(summary(env, recs, err == nil)), 0o644); err != nil { // #nosec G306 -- published results
			return err
		}
		logf("wrote %s", filepath.Join(d, "summary.md"))
	}
	if *readme == "" {
		return nil
	}
	body, err := expected(filepath.Join("bench", "results"), "bench/results")
	if err != nil {
		return err
	}
	text, err := os.ReadFile(*readme) // #nosec G304 -- the repository's README
	if err != nil {
		return err
	}
	out, err := replaceSection(string(text), body)
	if err != nil {
		return err
	}
	return os.WriteFile(*readme, []byte(out), 0o644) // #nosec G306 G703 -- the README the user named
}
