// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStat(t *testing.T) {
	s := stat([]float64{3, 1, 2})
	if s.Median != 2 || s.Min != 1 || s.Max != 3 || s.Runs != 3 {
		t.Errorf("stat = %+v", s)
	}
	if s := stat([]float64{4, 1, 3, 2}); s.Median != 2.5 {
		t.Errorf("even median = %v", s.Median)
	}
	if s := stat(nil); s.Runs != 0 {
		t.Errorf("empty = %+v", s)
	}
}

func TestPercentile(t *testing.T) {
	var v []float64
	for i := 1; i <= 100; i++ {
		v = append(v, float64(i))
	}
	if p := percentile(v, 50); p != 50 {
		t.Errorf("p50 = %v", p)
	}
	if p := percentile(v, 99); p != 99 {
		t.Errorf("p99 = %v", p)
	}
	if p := percentile([]float64{7}, 99); p != 7 {
		t.Errorf("single = %v", p)
	}
	if p := percentile(nil, 50); p != 0 {
		t.Errorf("none = %v", p)
	}
}

func TestPgbenchParsing(t *testing.T) {
	out := "transaction type: <builtin: TPC-B (sort of)>\nlatency average = 4.211 ms\ninitial connection time = 9.0 ms\ntps = 3792.514873 (without initial connection time)\n"
	if v, err := parseTPS(out); err != nil || v != 3792.514873 {
		t.Errorf("tps = %v, %v", v, err)
	}
	if v, err := parseTPS("pgbench: error: connection failed\n"); err == nil {
		t.Errorf("no throughput line gave %v and no error", v)
	}
	log := "0 1 4211 0 1700000000 12345\n0 2 3999 0 1700000000 22345\n1 1 skipped 0 1700000000 1 5\nbad line\n"
	lat := parsePgbenchLog(bufio.NewScanner(strings.NewReader(log)))
	if len(lat) != 2 || lat[0] != 4211 || lat[1] != 3999 {
		t.Errorf("latencies = %v", lat)
	}
}

func TestChurn(t *testing.T) {
	seen := map[int]bool{}
	for d := 1; d <= 60; d++ {
		s := churnShare(d)
		if s < 200 || s > 500 {
			t.Fatalf("day %d share %d is outside 2%%-5%%", d, s)
		}
		seen[s] = true
		if churnShare(d) != s {
			t.Fatal("churn is not deterministic")
		}
	}
	if len(seen) < 10 {
		t.Errorf("only %d distinct daily shares", len(seen))
	}
	if q := pgChurnSQL(3); !strings.Contains(q, "% 10000 < ") || strings.Contains(q, "%%") {
		t.Errorf("churn SQL: %s", q)
	}
}

func TestSizes(t *testing.T) {
	if s := pgbenchScale(10); s < 600 || s > 700 {
		t.Errorf("10 GB = scale %d", s)
	}
	if s := pgbenchScale(0.0001); s != 1 {
		t.Errorf("tiny = scale %d", s)
	}
	if n := mongoDocs(10); n < 8_000_000 || n > 10_000_000 {
		t.Errorf("10 GB = %d documents", n)
	}
	if d := document(42, 0); len(d) != mongoFields+1 || d[0].Value != "user0000000042" || len(d[1].Value.(string)) != fieldLen {
		t.Errorf("document = %v", d)
	}
	a, b := document(7, 3), document(7, 3)
	if a[5].Value != b[5].Value || document(7, 4)[5].Value == a[5].Value {
		t.Error("documents are not seeded by number and day")
	}
}

func TestProcAndKeys(t *testing.T) {
	if v := parseVMRSS("Name:\tpbm-agent\nVmHWM:\t 9000 kB\nVmRSS:\t   51200 kB\n"); v != 51200*1024 {
		t.Errorf("VmRSS = %d", v)
	}
	if s, ok := oplogKeySeconds("run/m5/oplog/0123456789abcdef/1700000000.0000000001-1700000012.0000000004.zst.enc"); !ok || s != 1700000012 {
		t.Errorf("oplog key = %d, %v", s, ok)
	}
	if _, ok := oplogKeySeconds("run/oplog/x/garbage"); ok {
		t.Error("garbage key parsed")
	}
}

// TestWALKeyEnd: how far stored WAL reaches, from the keys pentym writes
// (docs/repository-format.md); the last key in the bucket's order is the
// furthest.
func TestWALKeyEnd(t *testing.T) {
	const seg = 16 << 20
	dir := "run/m5/wal/0123456789abcdef/00000001/"
	keys := []string{ // in the bucket's order
		dir + "000000010000000000000003.partial-0000000003001234.zst.enc",
		dir + "000000010000000000000003.partial-0000000003F00000.zst.enc",
		dir + "000000010000000000000003.zst.enc",
		dir + "0000000100000002000000FF.zst.enc",
		dir + "000000010000000300000000.partial-0000000300000100.zst.enc",
	}
	want := []uint64{0x3001234, 0x3F00000, 0x4000000, 0x300000000, 0x300000100}
	for i, k := range keys {
		if got, ok := walKeyEnd(k, seg); !ok || got != want[i] {
			t.Errorf("walKeyEnd(%s) = %#x, %v; want %#x", k, got, ok, want[i])
		}
	}
	if !slices.IsSorted(keys) || !slices.IsSorted(want) {
		t.Error("the keys' order in the bucket is not the order of how far they reach")
	}
	for _, k := range []string{"run/m5/wal/0123456789abcdef/00000001.history.zst.enc", "run/m5/wal/garbage"} {
		if _, ok := walKeyEnd(k, seg); ok {
			t.Errorf("walKeyEnd(%s) parsed", k)
		}
	}
	if v, ok := parseLSN("1A/3000060\n"); !ok || v != 0x1A03000060 {
		t.Errorf("parseLSN = %#x, %v", v, ok)
	}
	if _, ok := parseLSN("garbage"); ok {
		t.Error("parseLSN parsed garbage")
	}
}

// TestWALNotesReached: when the server reached a stored position,
// between notes in proportion to the WAL between them.
func TestWALNotesReached(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	n := walNotes{{t0, 100}, {t0.Add(time.Second), 300}, {t0.Add(2 * time.Second), 500}}
	for _, tt := range []struct {
		lsn  uint64
		want time.Time
		ok   bool
	}{
		{50, time.Time{}, false},                     // before every note
		{200, t0.Add(500 * time.Millisecond), true},  // halfway between the first two
		{300, t0.Add(time.Second), true},             // on a note
		{450, t0.Add(1750 * time.Millisecond), true}, // between the last two
		{600, t0.Add(2 * time.Second), true},         // past the newest note
	} {
		if got, ok := n.reached(tt.lsn); ok != tt.ok || !got.Equal(tt.want) {
			t.Errorf("reached(%d) = %v, %v; want %v, %v", tt.lsn, got, ok, tt.want, tt.ok)
		}
	}
	if len(n) != 1 || n[0].lsn != 500 {
		t.Errorf("notes kept = %v; want only the newest", n)
	}
}

func TestPBMCovers(t *testing.T) {
	// The shape of pbm status --out=json: storageStat, pitrRanges and
	// pitrRange in PBM's cmd/pbm, oplog.Timeline in pbm/oplog.
	st := `{"backups":{"type":"S3","snapshot":[],"pitrChunks":{"pitrChunks":[{"range":{"start":1700000000,"end":1700000600}}],"size":1024}}}`
	if !pbmCovers(st, time.Unix(1700000300, 0)) || pbmCovers(st, time.Unix(1700000700, 0)) || pbmCovers("{", time.Now()) {
		t.Error("pbmCovers")
	}
}

func TestPBMNodesOK(t *testing.T) {
	// The shape of pbm status --out=json's cluster section: cluster, rs and
	// node in PBM's cmd/pbm/status.go.
	const ready = `{"cluster":[{"rs":"rs0","nodes":[{"host":"rs0/127.0.0.1:27017","agent":"v2.17.0","role":"P","prio_pitr":"","prio_backup":"","ok":true}]}]}`
	const storage = `{"cluster":[{"rs":"rs0","nodes":[{"host":"rs0/127.0.0.1:27017","agent":"v2.17.0","role":"P","ok":false,` +
		`"errors":["storage: unable to get storage: get config: get: mongo: no documents in result"]}]}]}`
	if err := pbmNodesOK(ready); err != nil {
		t.Errorf("ready: %v", err)
	}
	if err := pbmNodesOK(storage); err == nil || !strings.Contains(err.Error(), "unable to get storage") {
		t.Errorf("storage failing: %v", err)
	}
	if err := pbmNodesOK(`{"cluster":[]}`); err == nil {
		t.Error("no members accepted")
	}
	if err := pbmNodesOK("{"); err == nil {
		t.Error("broken JSON accepted")
	}
}

func TestPBMRunning(t *testing.T) {
	for in, want := range map[string]string{
		`{"running":{}}`: "",
		`{"running":{"type":"backup","opID":"6650","name":"2026-12-01T14:49:42Z","startTS":1796136582,"status":"snapshot backup"}}`: "backup",
	} {
		if got, err := pbmRunning(in); err != nil || got != want {
			t.Errorf("pbmRunning(%s) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := pbmRunning("{"); err == nil {
		t.Error("pbmRunning accepted broken JSON")
	}
}

func TestCommandLine(t *testing.T) {
	c := Cmd{Name: "pentym", Args: []string{"backup", "bench-pg"}, User: "bench", Env: []string{"A=1"}}
	if got := c.String(); got != "runuser -u bench -- env A=1 pentym backup bench-pg" {
		t.Errorf("argv = %s", got)
	}
	if got := (Cmd{Name: "a | b", Shell: true}).String(); got != "bash -o pipefail -c a | b" {
		t.Errorf("shell = %s", got)
	}
}

func fakeRun() (Environment, []Record) {
	env := Environment{Runs: 3, Start: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), InstanceType: "i4i.2xlarge", Region: "us-east-1",
		CPU: "Intel Xeon", CPUs: 8, MemoryBytes: 64e9, Versions: map[string]string{"pentym": "1.0.0"}}
	var recs []Record
	for run := 1; run <= 3; run++ {
		f := float64(run)
		for _, gb := range []float64{10, 50} {
			recs = append(recs,
				Record{Metric: mPeakMemory, Engine: "postgres", Tool: "pentym", SizeGB: gb, Run: run, Values: map[string]float64{"peak_rss_bytes": (60 + f) * (1 << 20), "seconds": 100 * gb, "db_bytes": gb * 1e9}},
				Record{Metric: mUndo, Engine: "postgres", Tool: "pentym", SizeGB: gb, Run: run, Values: map[string]float64{"seconds": 30 * gb}},
				Record{Metric: mUndo, Engine: "postgres", Tool: "baseline", SizeGB: gb, Run: run, Values: map[string]float64{"seconds": 90 * gb}})
		}
		recs = append(recs,
			Record{Metric: mStorage, Engine: "postgres", Tool: "pentym", SizeGB: 10, Run: run, Values: map[string]float64{"stored_bytes": 6e9, "days": 30, "db_bytes": 10e9}},
			Record{Metric: mStorage, Engine: "postgres", Tool: "baseline", SizeGB: 10, Run: run, Values: map[string]float64{"stored_bytes": 90e9, "days": 30, "db_bytes": 10e9}},
			Record{Metric: mOverhead, Engine: "postgres", Tool: "none", Case: "off", SizeGB: 50, Run: run, Values: map[string]float64{"tps": 4000, "p99_ms": 10}},
			Record{Metric: mOverhead, Engine: "postgres", Tool: "pentym", Case: "capturing", SizeGB: 50, Run: run, Values: map[string]float64{"tps": 3900, "p99_ms": 11}},
			Record{Metric: mLag, Engine: "postgres", Tool: "pentym", Case: "500/s", SizeGB: 50, Run: run, Values: map[string]float64{"lag_p50_seconds": 2, "lag_p99_seconds": 9, "achieved": 500}},
			Record{Metric: mPeakMemory, Engine: "mongodb", Tool: "pbm", SizeGB: 10, Run: run, Failure: "pbm-agent | not running"})
	}
	return env, recs
}

func TestSummary(t *testing.T) {
	env, recs := fakeRun()
	s := summary(env, recs, false)
	if strings.Contains(s, "notes.md") {
		t.Errorf("summary links notes.md it was told is not there:\n%s", s)
	}
	for _, want := range []string{
		"median of 3 runs, with the minimum and maximum in brackets",
		"| Instance | i4i.2xlarge, us-east-1 |",
		"| Postgres | pentym | 10 GB | 10.0 GB | 62 MiB (61 MiB–63 MiB) | 16m 40s | — |",
		"| Postgres | dump + gzip + upload | 10.0 GB | 30 | 90.0 GB | — |",
		"| MongoDB | Percona Backup for MongoDB | 10 GB |",
		"3 failed: pbm-agent / not running |",
		"| Postgres | pentym | capturing | 3900/s |",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	env.Runs = 1
	s = summary(env, recs, true)
	for _, want := range []string{"one run of each measurement.", "[notes.md](notes.md)"} {
		if !strings.Contains(s, want) {
			t.Errorf("a one-run summary with notes lacks %q:\n%s", want, s)
		}
	}
}

func TestHeadlineOneRun(t *testing.T) {
	env, recs := fakeRun()
	env.Runs = 1
	if h := headline(env, recs, "bench/results/x"); !strings.Contains(h, "One run on i4i.2xlarge in us-east-1") {
		t.Errorf("headline for one run:\n%s", h)
	}
}

func TestHeadline(t *testing.T) {
	env, recs := fakeRun()
	h := headline(env, recs, "bench/results/2026-12-01-i4i.2xlarge")
	for _, want := range []string{
		"| Peak memory of a pentym backup | 62 MiB at 10 GB, 62 MiB at 50 GB | — |",
		"6.0 GB for 30 daily snapshots of 10.0 GB, against 90.0 GB of gzipped dumps",
		"25m 00s at 50 GB, later writes kept; restoring the last dump: 1h 15m, later writes lost",
		"agent off: p99 10.0 ms; capturing: -2.5% throughput, p99 11.0 ms",
		"500/s: p50 2.0 s, p99 9.0 s",
		"Medians of 3 runs on i4i.2xlarge in us-east-1",
		"(bench/results/2026-12-01-i4i.2xlarge/summary.md)",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("headline lacks %q:\n%s", want, h)
		}
	}
}

func TestReplaceSection(t *testing.T) {
	doc := "# x\n" + readmeBegin + "\nold\n" + readmeEnd + "\nafter\n"
	out, err := replaceSection(doc, "new\n")
	if err != nil || !strings.Contains(out, readmeBegin+"\n\nnew\n\n"+readmeEnd) || strings.Contains(out, "old") {
		t.Errorf("replace = %q, %v", out, err)
	}
	if _, err := replaceSection("no markers", "x"); err == nil {
		t.Error("no markers passed")
	}
}

// TestReadmeNumbersAreMeasured (Build Order C34): README's "By the
// numbers" is exactly what make bench-report writes from the newest
// committed results, so no number appears there unmeasured; with no
// results, it holds no figures.
func TestReadmeNumbersAreMeasured(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := section(string(b))
	if !ok {
		t.Fatal("README.md has no bench markers")
	}
	want, err := expected(filepath.Join("..", "results"), "bench/results")
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.TrimSpace(want) {
		t.Errorf("README's By the numbers is not what bench/results gives; run make bench-report.\ngot:\n%s\nwant:\n%s", got, want)
	}
}
