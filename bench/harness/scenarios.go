// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// cmdRun runs the benchmarks and appends every measurement to
// <out>/raw.jsonl as it is taken.
func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	out := fs.String("out", "", "the results directory, such as bench/results/2026-12-01-i4i.2xlarge")
	scale := fs.String("scale", "full", "full (the published configuration) or small (a quick check of the harness)")
	runs := fs.Int("runs", 0, "runs of each measurement; default 3 at full scale, 1 at small")
	metrics := fs.String("metrics", "1,2,3,4,5", "the headline metrics to measure (PRD 10.3)")
	engines := fs.String("engines", "postgres,mongodb", "the engines to measure")
	tools := fs.String("tools", strings.Join(allTools, ","), "the tools to measure")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sc, ok := scales[*scale]
	if !ok {
		return fmt.Errorf("--scale must be full or small, not %q", *scale)
	}
	if *out == "" {
		return fmt.Errorf("--out is required")
	}
	c := &Config{Scale: sc, Runs: *runs, Out: *out, PGBin: "/usr/lib/postgresql/17/bin"}
	if c.Runs == 0 {
		c.Runs = map[string]int{"full": 3, "small": 1}[sc.Name]
	}
	var err error
	if c.Metrics, err = parseMetrics(*metrics); err != nil {
		return err
	}
	if c.Engines, err = splitList(*engines, allEngines); err != nil {
		return err
	}
	if c.Tools, err = splitList(*tools, allTools); err != nil {
		return err
	}
	if c.S3, c.Data, c.Pentym, err = envConfig(); err != nil {
		return err
	}
	if c.Self, err = os.Executable(); err != nil {
		return err
	}
	c.RunID = time.Now().UTC().Format("20060102-150405")
	if err := os.MkdirAll(filepath.Join(c.Out, "logs"), 0o755); err != nil { // #nosec G301 -- published results
		return err
	}
	env := describe(ctx, c)
	b, _ := json.MarshalIndent(env, "", "  ")
	if err := os.WriteFile(filepath.Join(c.Out, "environment.json"), append(b, '\n'), 0o644); err != nil { // #nosec G306 -- published results
		return err
	}
	rec, err := newRecorder(c.Out)
	if err != nil {
		return err
	}
	defer func() { _ = rec.close() }()
	e := &Env{C: c, Rec: rec, Sec: secretsFor(c.Data), archive: map[string]string{}, logs: filepath.Join(c.Out, "logs")}
	if e.S3, err = s3Client(ctx, c.S3); err != nil {
		return err
	}
	if contains(c.Engines, "mongodb") {
		if e.Mongo, err = mongoClient(e.Sec); err != nil {
			return err
		}
		defer func() { _ = e.Mongo.Disconnect(context.WithoutCancel(ctx)) }()
	}
	logf("run %s: scale %s, %d runs, metrics %v, engines %v, tools %v", c.RunID, sc.Name, c.Runs, c.Metrics, c.Engines, c.Tools)
	for _, engine := range c.Engines {
		if c.usesMetric(1) || c.usesMetric(3) {
			if err := memoryAndUndo(ctx, e, engine); err != nil {
				return err
			}
		}
		if c.usesMetric(2) {
			if err := storage(ctx, e, engine); err != nil {
				return err
			}
		}
		if c.usesMetric(4) || c.usesMetric(5) {
			if err := overheadAndLag(ctx, e, engine); err != nil {
				return err
			}
		}
	}
	logf("done: %s", filepath.Join(c.Out, "raw.jsonl"))
	return nil
}

// tools lists the run's tools for an engine.
func (e *Env) tools(engine string) []Tool {
	var out []Tool
	for _, n := range allTools {
		if e.C.usesTool(n, engine) {
			out = append(out, toolByName(n))
		}
	}
	return out
}

func (e *Env) prefix(parts ...any) string {
	s := []string{e.C.RunID}
	for _, p := range parts {
		s = append(s, strings.ReplaceAll(fmt.Sprint(p), ".", "_"))
	}
	return strings.Join(s, "/")
}

// dataset recreates the engine's dataset at about gb and returns its size.
func (e *Env) dataset(ctx context.Context, engine string, gb float64) (int64, error) {
	if engine == "postgres" {
		return createPGDataset(ctx, gb)
	}
	n, size, err := createMongoDataset(ctx, e.Mongo, gb)
	e.MongoDocs = n
	return size, err
}

// fail records a measurement that failed, so the results show it.
func (e *Env) fail(r Record, err error) {
	r.Failure = err.Error()
	e.Rec.add(r)
}

// memoryAndUndo measures, for each dataset size, the peak memory of one
// backup by each tool (metric 1) and the time each takes to undo a drop
// (metric 3), on the same dataset.
func memoryAndUndo(ctx context.Context, e *Env, engine string) error {
	for _, gb := range e.C.Scale.SizesGB {
		size, err := e.dataset(ctx, engine, gb)
		if err != nil {
			return err
		}
		for run := 1; run <= e.C.Runs; run++ {
			if e.C.usesMetric(1) {
				for _, t := range e.tools(engine) {
					peakMemory(ctx, e, engine, t, gb, size, run)
				}
			}
			if e.C.usesMetric(3) {
				if err := undoDrop(ctx, e, engine, gb, size, run); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func peakMemory(ctx context.Context, e *Env, engine string, t Tool, gb float64, size int64, run int) {
	r := Record{Metric: mPeakMemory, Engine: engine, Tool: t.Name(), SizeGB: gb, Run: run}
	prefix := e.prefix("m1", engine, gb, t.Name(), run)
	defer func() {
		_ = t.Cleanup(context.WithoutCancel(ctx), e, engine, prefix)
		_ = deletePrefix(context.WithoutCancel(ctx), e.S3, e.C.S3.Bucket, prefix+"/")
	}()
	if err := t.Prepare(ctx, e, engine, prefix, Options{}); err != nil {
		e.fail(r, err)
		return
	}
	m, err := t.Backup(ctx, e, engine, prefix)
	if err != nil {
		e.fail(r, err)
		return
	}
	stored, _, _ := prefixBytes(ctx, e.S3, e.C.S3.Bucket, prefix+"/")
	r.Values = map[string]float64{"peak_rss_bytes": float64(m.PeakRSS), "seconds": m.Seconds, "cpu_seconds": m.CPUSeconds,
		"db_bytes": float64(size), "stored_bytes": float64(stored)}
	e.Rec.add(r)
}

// undoDrop protects the dataset with every tool, runs a load, drops the
// largest table (pgbench_accounts) or the collection, keeps writing
// elsewhere, and then times each tool bringing it back (metric 3).
func undoDrop(ctx context.Context, e *Env, engine string, gb float64, size int64, run int) error {
	tools := e.tools(engine)
	prefixes := map[string]string{}
	var stops []func() error
	cleanup := func() {
		for _, s := range stops {
			_ = s()
		}
		stops = nil
	}
	defer func() {
		cleanup()
		for _, t := range tools {
			_ = t.Cleanup(context.WithoutCancel(ctx), e, engine, prefixes[t.Name()])
			_ = deletePrefix(context.WithoutCancel(ctx), e.S3, e.C.S3.Bucket, prefixes[t.Name()]+"/")
		}
	}()
	var ready []Tool
	for _, t := range tools {
		prefixes[t.Name()] = e.prefix("m3", engine, gb, t.Name(), run)
		logf("%s: protecting %s", t.Name(), engine)
		if err := t.Prepare(ctx, e, engine, prefixes[t.Name()], Options{}); err != nil {
			e.fail(Record{Metric: mUndo, Engine: engine, Tool: t.Name(), SizeGB: gb, Run: run}, err)
			continue
		}
		stop, err := t.Protect(ctx, e, engine, prefixes[t.Name()])
		if err != nil {
			e.fail(Record{Metric: mUndo, Engine: engine, Tool: t.Name(), SizeGB: gb, Run: run}, err)
			continue
		}
		stops = append(stops, stop)
		ready = append(ready, t)
	}
	if err := writeLoad(ctx, e, engine, e.C.Scale.Settle); err != nil {
		return err
	}
	d, err := dropObject(ctx, e, engine)
	if err != nil {
		return err
	}
	logf("writing elsewhere for %s", e.C.Scale.Settle)
	if err := afterDropLoad(ctx, e, engine, e.C.Scale.Settle); err != nil {
		return err
	}
	var undoable []Tool
	for _, t := range ready {
		logf("%s: checking it can restore to before the drop", t.Name())
		if err := t.Ready(ctx, e, engine, prefixes[t.Name()], d); err != nil {
			e.fail(Record{Metric: mUndo, Engine: engine, Tool: t.Name(), SizeGB: gb, Run: run}, err)
			continue
		}
		undoable = append(undoable, t)
	}
	cleanup()
	if engine == "postgres" {
		if err := stopArchiving(ctx, e); err != nil {
			return err
		}
	}
	for _, t := range undoable {
		r := Record{Metric: mUndo, Engine: engine, Tool: t.Name(), SizeGB: gb, Run: run}
		logf("%s: undoing the drop", t.Name())
		uctx, cancel := context.WithTimeout(ctx, e.C.Scale.UndoLimit)
		m, err := t.Undo(uctx, e, engine, prefixes[t.Name()], d)
		cancel()
		if err != nil {
			e.fail(r, err)
			continue
		}
		r.Values = map[string]float64{"seconds": m.Seconds, "db_bytes": float64(size)}
		e.Rec.add(r)
	}
	return restoreDropped(ctx, e, engine, gb)
}

// stopArchiving turns the reference tools' WAL archiving off and waits
// until no archive command still runs. Once every tool can restore to
// before the drop, archiving only competes with the undos being timed:
// pentym's and the baseline's write the table back into the live server,
// and pgBackRest and WAL-G would compress and upload all that WAL.
func stopArchiving(ctx context.Context, e *Env) error {
	clear(e.archive)
	if err := setArchiveCommand(ctx, nil); err != nil {
		return err
	}
	return waitFor(ctx, "WAL archiving to stop", e.C.Scale.ReadyLimit, 2*time.Second, func() error {
		out, err := must(ctx, Cmd{Name: "pgrep", Args: []string{"-f", "archive-push|wal-push"}})
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil // pgrep found none
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("archive commands still run: pids %s", strings.Join(strings.Fields(out), " "))
	})
}

// writeLoad runs the engine's normal write load for d.
func writeLoad(ctx context.Context, e *Env, engine string, d time.Duration) error {
	if engine == "postgres" {
		_, err := pgbench(ctx, d, e.C.Scale.Clients, 0)
		return err
	}
	_, err := mongoWorkload(ctx, e.Mongo, e.MongoDocs, d, e.C.Scale.Clients, 0, false)
	return err
}

// dropObject drops pgbench_accounts or ycsb.usertable, noting the
// server's time just before.
func dropObject(ctx context.Context, e *Env, engine string) (Drop, error) {
	if engine == "postgres" {
		ts, err := psql(ctx, "bench", "SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")
		if err != nil {
			return Drop{}, err
		}
		before, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return Drop{}, err
		}
		time.Sleep(time.Second)
		logf("DROP TABLE pgbench_accounts")
		if _, err := psql(ctx, "bench", "DROP TABLE pgbench_accounts"); err != nil {
			return Drop{}, err
		}
		// The WAL file holding the drop's commit, which the archive must
		// hold for a point-in-time recovery to reach past it.
		wal, err := psql(ctx, "postgres", "SELECT pg_walfile_name(pg_current_wal_insert_lsn())")
		return Drop{Before: before, Object: "pgbench_accounts", WAL: wal}, err
	}
	before := time.Now().UTC()
	time.Sleep(time.Second)
	logf("drop ycsb.usertable")
	return Drop{Before: before, Object: mongoDB + "." + mongoColl}, e.Mongo.Database(mongoDB).Collection(mongoColl).Drop(ctx)
}

// afterDropLoad keeps writing elsewhere after the drop: the writes a
// whole-database restore to before it would lose.
func afterDropLoad(ctx context.Context, e *Env, engine string, d time.Duration) error {
	end := time.Now().Add(d)
	for i := 0; time.Now().Before(end); i++ {
		if engine == "postgres" {
			if _, err := psql(ctx, "bench", "INSERT INTO pgbench_history (tid, bid, aid, delta, mtime) SELECT 1, 1, g, 1, now() FROM generate_series(1, 1000) g"); err != nil {
				return err
			}
		} else if _, err := e.Mongo.Database(mongoDB).Collection("history").InsertOne(ctx, map[string]any{"i": i, "t": time.Now()}); err != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

// restoreDropped puts the dropped table or collection back for the next
// run: pentym's restored copy under its own name, or a new dataset.
func restoreDropped(ctx context.Context, e *Env, engine string, gb float64) error {
	if engine == "postgres" {
		name, _ := psql(ctx, "bench", "SELECT relname FROM pg_class WHERE relname LIKE 'pgbench_accounts_recovered_%' AND relkind = 'r' ORDER BY relname LIMIT 1")
		exists, _ := psql(ctx, "bench", "SELECT to_regclass('pgbench_accounts') IS NOT NULL")
		switch {
		case exists == "t":
		case name != "":
			if _, err := psql(ctx, "bench", "ALTER TABLE "+name+" RENAME TO pgbench_accounts"); err != nil {
				return err
			}
		default:
			_, err := e.dataset(ctx, engine, gb)
			return err
		}
		_, err := psql(ctx, "bench", `DO $$ DECLARE r record; BEGIN
			FOR r IN SELECT relname FROM pg_class WHERE relname LIKE 'pgbench_accounts_recovered_%' AND relkind = 'r' LOOP
			EXECUTE format('DROP TABLE %I', r.relname); END LOOP; END $$`)
		return err
	}
	db := e.Mongo.Database(mongoDB)
	names, err := db.ListCollectionNames(ctx, map[string]any{})
	if err != nil {
		return err
	}
	have, recovered := false, ""
	for _, n := range names {
		have = have || n == mongoColl
		if strings.HasPrefix(n, mongoColl+"_recovered_") {
			recovered = n
		}
	}
	switch {
	case have:
		if recovered != "" {
			return db.Collection(recovered).Drop(ctx)
		}
		return nil
	case recovered != "":
		return e.Mongo.Database("admin").RunCommand(ctx, map[string]any{"renameCollection": mongoDB + "." + recovered, "to": mongoDB + "." + mongoColl}).Err()
	}
	_, err = e.dataset(ctx, engine, gb)
	return err
}

// storage takes a daily backup with every tool for Days days of seeded
// churn, then measures what each stored (metric 2).
func storage(ctx context.Context, e *Env, engine string) error {
	gb := e.C.Scale.ChurnGB
	for run := 1; run <= e.C.Runs; run++ {
		size, err := e.dataset(ctx, engine, gb)
		if err != nil {
			return err
		}
		tools := e.tools(engine)
		prefixes := map[string]string{}
		failed := map[string]error{}
		for _, t := range tools {
			prefixes[t.Name()] = e.prefix("m2", engine, t.Name(), run)
			if err := t.Prepare(ctx, e, engine, prefixes[t.Name()], Options{}); err != nil {
				failed[t.Name()] = err
			}
		}
		for day := 1; day <= e.C.Scale.Days; day++ {
			if day > 1 {
				if err := churn(ctx, e, engine, day); err != nil {
					return err
				}
			}
			logf("day %d of %d", day, e.C.Scale.Days)
			for _, t := range tools {
				if failed[t.Name()] != nil {
					continue
				}
				if _, err := t.Backup(ctx, e, engine, prefixes[t.Name()]); err != nil {
					failed[t.Name()] = fmt.Errorf("day %d: %w", day, err)
				}
			}
		}
		for _, t := range tools {
			r := Record{Metric: mStorage, Engine: engine, Tool: t.Name(), SizeGB: gb, Run: run}
			p := prefixes[t.Name()] + "/"
			if err := failed[t.Name()]; err != nil {
				e.fail(r, err)
			} else {
				total, objects, err := prefixBytes(ctx, e.S3, e.C.S3.Bucket, p)
				if err != nil {
					e.fail(r, err)
				} else {
					r.Values = map[string]float64{"stored_bytes": float64(total), "objects": float64(objects),
						"db_bytes": float64(size), "days": float64(e.C.Scale.Days)}
					// The reference tools archive WAL too; count their backups alone as well.
					for _, sub := range map[string]string{"pgbackrest": "backup/", "walg": "basebackups_005/"} {
						if b, _, err := prefixBytes(ctx, e.S3, e.C.S3.Bucket, p+sub); err == nil && b > 0 {
							r.Values["backup_bytes"] = float64(b)
						}
					}
					e.Rec.add(r)
				}
			}
			_ = t.Cleanup(context.WithoutCancel(ctx), e, engine, prefixes[t.Name()])
			_ = deletePrefix(context.WithoutCancel(ctx), e.S3, e.C.S3.Bucket, p)
		}
	}
	return nil
}

func churn(ctx context.Context, e *Env, engine string, day int) error {
	if engine == "postgres" {
		return churnPG(ctx, day)
	}
	return churnMongo(ctx, e.Mongo, e.MongoDocs, day)
}

// condition is a state of the system while the overhead load runs.
type condition struct {
	name string
	tool string
	// capture runs pentym's agent; backups repeats the tool's backups for
	// the load's length; rate is pentym's max_rate.
	capture, backups bool
	rate             string
}

var conditions = []condition{
	{name: "off"},
	{name: "capturing", tool: "pentym", capture: true},
	{name: "capturing + backup", tool: "pentym", capture: true, backups: true},
	{name: "capturing + backup at 50MB/s", tool: "pentym", capture: true, backups: true, rate: "50MB/s"},
	{name: "backup", tool: "baseline", backups: true},
	{name: "backup", tool: "pgbackrest", backups: true},
	{name: "backup", tool: "walg", backups: true},
	{name: "backup", tool: "pbm", backups: true},
}

// overheadAndLag measures the database's throughput and latency under each
// condition (metric 4), and pentym's capture lag at fixed rates
// (metric 5).
func overheadAndLag(ctx context.Context, e *Env, engine string) error {
	gb := e.C.Scale.LoadGB
	if _, err := e.dataset(ctx, engine, gb); err != nil {
		return err
	}
	for run := 1; run <= e.C.Runs; run++ {
		if e.C.usesMetric(4) {
			for _, cond := range conditions {
				if cond.tool != "" && !e.C.usesTool(cond.tool, engine) {
					continue
				}
				if err := overhead(ctx, e, engine, gb, cond, run); err != nil {
					e.fail(Record{Metric: mOverhead, Engine: engine, Tool: cond.tool, Case: cond.name, SizeGB: gb, Run: run}, err)
				}
			}
		}
		if e.C.usesMetric(5) && e.C.usesTool("pentym", engine) {
			if err := lag(ctx, e, engine, gb, run); err != nil {
				e.fail(Record{Metric: mLag, Engine: engine, Tool: "pentym", SizeGB: gb, Run: run}, err)
			}
		}
	}
	return nil
}

func overhead(ctx context.Context, e *Env, engine string, gb float64, cond condition, run int) error {
	tool := cond.tool
	if tool == "" {
		tool = "none"
	}
	r := Record{Metric: mOverhead, Engine: engine, Tool: tool, Case: cond.name, SizeGB: gb, Run: run}
	var t Tool
	prefix := e.prefix("m4", engine, tool, strings.NewReplacer(" ", "-", "+", "", "/", "").Replace(cond.name), run)
	if cond.tool != "" {
		t = toolByName(cond.tool)
		if err := t.Prepare(ctx, e, engine, prefix, Options{MaxRate: cond.rate}); err != nil {
			return err
		}
		defer func() {
			_ = t.Cleanup(context.WithoutCancel(ctx), e, engine, prefix)
			_ = deletePrefix(context.WithoutCancel(ctx), e.S3, e.C.S3.Bucket, prefix+"/")
		}()
	}
	if cond.capture {
		stop, err := t.Protect(ctx, e, engine, prefix)
		if err != nil {
			return err
		}
		defer func() { _ = stop() }()
	}
	lctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	backups := 0
	var berr error
	if cond.backups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for lctx.Err() == nil {
				if _, err := t.Backup(lctx, e, engine, prefix); err != nil {
					if lctx.Err() == nil {
						berr = err
					}
					return
				}
				backups++
			}
		}()
	}
	var l Load
	var err error
	if engine == "postgres" {
		l, err = pgbench(ctx, e.C.Scale.Duration, e.C.Scale.Clients, 0)
	} else {
		l, err = mongoWorkload(ctx, e.Mongo, e.MongoDocs, e.C.Scale.Duration, e.C.Scale.Clients, 0, false)
	}
	cancel()
	wg.Wait()
	if err != nil {
		return err
	}
	if berr != nil {
		return berr
	}
	r.Values = map[string]float64{"tps": l.TPS, "p50_ms": l.P50MS, "p99_ms": l.P99MS, "backups_completed": float64(backups)}
	e.Rec.add(r)
	return nil
}

// lag runs pentym's agent and a fixed-rate write load at each rate,
// sampling the capture lag every second: the age of the newest change
// stored in the repository.
func lag(ctx context.Context, e *Env, engine string, gb float64, run int) error {
	t := &pentymTool{}
	prefix := e.prefix("m5", engine, run)
	if err := t.Prepare(ctx, e, engine, prefix, Options{}); err != nil {
		return err
	}
	defer func() {
		_ = t.Cleanup(context.WithoutCancel(ctx), e, engine, prefix)
		_ = deletePrefix(context.WithoutCancel(ctx), e.S3, e.C.S3.Bucket, prefix+"/")
	}()
	stop, err := t.Protect(ctx, e, engine, prefix)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	// Postgres's lag needs when the server reached each WAL position: the
	// notes span every rate, from before the first load.
	var segSize uint64
	notes := &walNotes{}
	if engine == "postgres" {
		if segSize, err = pgWALSegmentSize(ctx); err != nil {
			return err
		}
		if _, err := notes.note(ctx); err != nil {
			return err
		}
	}
	for _, rate := range e.C.Scale.Rates {
		r := Record{Metric: mLag, Engine: engine, Tool: "pentym", Case: fmt.Sprintf("%d/s", rate), SizeGB: gb, Run: run}
		sctx, cancel := context.WithCancel(ctx)
		samples := make(chan []float64, 1)
		go func() {
			if engine == "postgres" {
				samples <- sampleWALLag(sctx, e, prefix, segSize, notes)
			} else {
				samples <- sampleOplogLag(sctx, e, prefix)
			}
		}()
		var l Load
		if engine == "postgres" {
			l, err = pgbench(ctx, e.C.Scale.Duration, e.C.Scale.Clients, rate)
		} else {
			l, err = mongoWorkload(ctx, e.Mongo, e.MongoDocs, e.C.Scale.Duration, e.C.Scale.Clients, rate, true)
		}
		cancel()
		lags := <-samples
		if err != nil {
			e.fail(r, err)
			continue
		}
		r.Values = map[string]float64{"rate": float64(rate), "achieved": l.TPS, "lag_p50_seconds": percentile(lags, 50),
			"lag_p99_seconds": percentile(lags, 99), "samples": float64(len(lags))}
		e.Rec.add(r)
	}
	return nil
}

// sampleOplogLag samples pentym's MongoDB capture lag once a second: the
// newest oplog entry's time against the newest stored batch's last entry,
// read from the batch's key in the repository.
func sampleOplogLag(ctx context.Context, e *Env, prefix string) []float64 {
	var out []float64
	last := ""
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return out
		case <-t.C:
			bg := context.WithoutCancel(ctx)
			head, err := oplogNewest(bg, e.Mongo)
			if err != nil {
				continue
			}
			k, err := newestKey(bg, e.S3, e.C.S3.Bucket, prefix+"/oplog/", last)
			if err != nil || k == "" {
				continue
			}
			last = k
			if stored, ok := oplogKeySeconds(k); ok && head >= stored {
				out = append(out, float64(head-stored))
			}
		}
	}
}
