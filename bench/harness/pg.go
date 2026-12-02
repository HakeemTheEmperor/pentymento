// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// psql runs SQL as the postgres superuser over the local socket and
// returns its unaligned output.
func psql(ctx context.Context, db, sql string) (string, error) {
	return must(ctx, Cmd{Name: "psql", Args: []string{"-X", "-At", "-v", "ON_ERROR_STOP=1", "-d", db, "-c", sql}, User: "postgres"})
}

// pgDataDir is the bench cluster's data directory.
func pgDataDir(ctx context.Context) (string, error) {
	return psql(ctx, "postgres", "SHOW data_directory")
}

// createPGDataset recreates the bench database with pgbench's tables at
// about gb, and returns its size in bytes.
func createPGDataset(ctx context.Context, gb float64) (int64, error) {
	logf("creating a %g GB pgbench dataset (scale %d)", gb, pgbenchScale(gb))
	if _, err := psql(ctx, "postgres", "DROP DATABASE IF EXISTS bench WITH (FORCE)"); err != nil {
		return 0, err
	}
	if _, err := psql(ctx, "postgres", "CREATE DATABASE bench"); err != nil {
		return 0, err
	}
	// pentym_restore loads restored tables into public of bench.
	if _, err := psql(ctx, "bench", "GRANT USAGE, CREATE ON SCHEMA public TO pentym_restore"); err != nil {
		return 0, err
	}
	if _, _, err := run(ctx, Cmd{Name: "pgbench", Args: []string{"-i", "-q", "-I", "dtGvp", "-s", strconv.Itoa(pgbenchScale(gb)), "bench"}, User: "postgres"}); err != nil {
		return 0, err
	}
	if _, err := psql(ctx, "bench", "VACUUM (FREEZE, ANALYZE)"); err != nil {
		return 0, err
	}
	if _, err := psql(ctx, "bench", "CHECKPOINT"); err != nil {
		return 0, err
	}
	return pgDatabaseSize(ctx)
}

func pgDatabaseSize(ctx context.Context) (int64, error) {
	out, err := psql(ctx, "bench", "SELECT pg_database_size('bench')")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}

// churnShare is the share of rows a day changes, in basis points: 2% to
// 5%, from a seeded sequence so every run changes the same rows
// (PRD 10.3).
func churnShare(day int) int {
	s := uint64(day)*6364136223846793005 + 1442695040888963407 // #nosec G115 -- a day number, small and non-negative
	return 200 + int((s>>33)%301)
}

// pgChurnSQL changes a day's share of pgbench_accounts: the rows whose
// seeded hash falls under the share.
func pgChurnSQL(day int) string {
	return fmt.Sprintf(`UPDATE pgbench_accounts SET abalance = abalance + %d, filler = md5(aid::text || '%d')
		WHERE abs(hashint8(aid::bigint * 2654435761 + %d)) %% 10000 < %d`, day, day, day, churnShare(day))
}

func churnPG(ctx context.Context, day int) error {
	if _, err := psql(ctx, "bench", pgChurnSQL(day)); err != nil {
		return err
	}
	_, err := psql(ctx, "bench", "VACUUM pgbench_accounts")
	return err
}

// Load is a pgbench or workload run's result.
type Load struct {
	TPS   float64
	P50MS float64
	P99MS float64
}

// pgbench runs the TPC-B-like pgbench workload for d with clients, at
// rate transactions per second when rate > 0, logging every
// transaction's latency, and reports throughput and latency.
func pgbench(ctx context.Context, d time.Duration, clients, rate int) (Load, error) {
	dir, err := os.MkdirTemp("", "pgbench-")
	if err != nil {
		return Load{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if _, err := must(ctx, Cmd{Name: "chown", Args: []string{"postgres", dir}}); err != nil {
		return Load{}, err
	}
	args := []string{"-n", "-c", strconv.Itoa(clients), "-j", strconv.Itoa(max(clients/2, 1)),
		"-T", strconv.Itoa(int(d.Seconds())), "-l", "--log-prefix", filepath.Join(dir, "tx"), "bench"}
	if rate > 0 {
		args = append([]string{"-R", strconv.Itoa(rate)}, args...)
	}
	out, err := must(ctx, Cmd{Name: "pgbench", Args: args, User: "postgres"})
	if err != nil {
		return Load{}, err
	}
	l := Load{TPS: parseTPS(out)}
	lat, err := readPgbenchLogs(dir)
	if err != nil {
		return l, err
	}
	l.P50MS, l.P99MS = percentile(lat, 50)/1000, percentile(lat, 99)/1000
	return l, nil
}

var tpsRE = regexp.MustCompile(`tps = ([0-9.]+) \(without initial connection time\)`)

// parseTPS reads pgbench's throughput line.
func parseTPS(out string) float64 {
	m := tpsRE.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	return v
}

// readPgbenchLogs reads every transaction's latency, in microseconds,
// from pgbench's per-transaction logs: the third field of each line.
func readPgbenchLogs(dir string) ([]float64, error) {
	files, err := filepath.Glob(filepath.Join(dir, "tx*"))
	if err != nil {
		return nil, err
	}
	var out []float64
	for _, f := range files {
		h, err := os.Open(f) // #nosec G304 -- pgbench's logs in our temporary directory
		if err != nil {
			return nil, err
		}
		out = append(out, parsePgbenchLog(bufio.NewScanner(h))...)
		_ = h.Close()
	}
	return out, nil
}

func parsePgbenchLog(sc *bufio.Scanner) []float64 {
	var out []float64
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || f[2] == "skipped" {
			continue
		}
		if v, err := strconv.ParseFloat(f[2], 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// percentile is the p-th percentile of values, by the nearest rank; 0 for
// none.
func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	v := append([]float64(nil), values...)
	sort.Float64s(v)
	i := int(p/100*float64(len(v))+0.5) - 1
	return v[min(max(i, 0), len(v)-1)]
}

// sampleFlushLag samples pentym's capture lag once a second until ctx
// ends. pentym confirms WAL to Postgres only once it is stored in the
// repository, so the walsender's flush_lag, which Postgres measures from
// each WAL position's local flush to that confirmation, is exactly the
// time a change waits to be safe.
func sampleFlushLag(ctx context.Context) []float64 {
	var out []float64
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return out
		case <-t.C:
			v, err := psql(context.WithoutCancel(ctx), "postgres",
				"SELECT coalesce(extract(epoch FROM flush_lag), 0) FROM pg_stat_replication WHERE application_name = 'pentym' AND state = 'streaming' LIMIT 1")
			if err != nil || v == "" {
				continue
			}
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				out = append(out, f)
			}
		}
	}
}

// setArchiveCommand points Postgres's archiving at the reference tools
// that need it, or a no-op, and reloads.
func setArchiveCommand(ctx context.Context, cmds []string) error {
	cmd := "/bin/true"
	if len(cmds) > 0 {
		cmd = strings.Join(cmds, " && ")
	}
	if _, err := psql(ctx, "postgres", "ALTER SYSTEM SET archive_command = "+quoteSQL(cmd)); err != nil {
		return err
	}
	_, err := psql(ctx, "postgres", "SELECT pg_reload_conf()")
	return err
}

func quoteSQL(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// startRestoredPG starts a Postgres restored into dir by a reference tool,
// on its own port with a minimal configuration (the bench cluster keeps
// its configuration in /etc, so a restored data directory has none), and
// waits, for at most limit, until it has finished recovery and the table
// is back. Hot standby is off: recovery then needs no limits as large as
// the bench cluster's, and the server opens only once it is promoted.
func startRestoredPG(ctx context.Context, pgBin, dir string, recovery []string, table string, limit time.Duration) error {
	buffers, err := psql(ctx, "postgres", "SHOW shared_buffers")
	if err != nil {
		return err
	}
	conf := []string{"port = 5444", "listen_addresses = ''", "unix_socket_directories = '/tmp'", "shared_buffers = " + buffers,
		"archive_mode = off", "hot_standby = off", "wal_level = replica"}
	conf = append(conf, recovery...)
	if err := writeAs(ctx, "postgres", filepath.Join(dir, "postgresql.conf"), strings.Join(conf, "\n")+"\n"); err != nil {
		return err
	}
	if err := writeAs(ctx, "postgres", filepath.Join(dir, "pg_hba.conf"), "local all all trust\n"); err != nil {
		return err
	}
	log := filepath.Join(dir, "restore.log")
	if _, err := must(ctx, Cmd{Name: filepath.Join(pgBin, "pg_ctl"), Args: []string{"-D", dir, "-l", log, "-W", "start"}, User: "postgres"}); err != nil {
		return fmt.Errorf("%w; the server's log ends: %s", err, logTail(log))
	}
	q := func(sql string) string {
		out, _ := must(ctx, Cmd{Name: "psql", Args: []string{"-X", "-At", "-h", "/tmp", "-p", "5444", "-d", "bench", "-c", sql}, User: "postgres"})
		return out
	}
	started := time.Now()
	return waitFor(ctx, "the restored server to finish recovery", limit, time.Second, func() error {
		// pg_ctl status exits 3 once the server is gone; a few seconds
		// of grace cover the moment before it writes its pid file.
		if _, err := must(ctx, Cmd{Name: filepath.Join(pgBin, "pg_ctl"), Args: []string{"-D", dir, "status"}, User: "postgres"}); err != nil && time.Since(started) > 10*time.Second {
			return stopWaiting(fmt.Errorf("the restored server stopped; its log ends: %s", logTail(log)))
		}
		if q("SELECT pg_is_in_recovery()") != "f" {
			return errors.New("still recovering; its log ends: " + logTail(log))
		}
		if q("SELECT to_regclass('"+table+"') IS NOT NULL") != "t" {
			return errors.New(table + " is not there yet")
		}
		return nil
	})
}

// logTail is the end of a server log, for an error.
func logTail(path string) string {
	b, err := os.ReadFile(path) // #nosec G304 -- the restored server's own log
	if err != nil {
		return "(no log: " + err.Error() + ")"
	}
	return tail(string(b), 600)
}

// stopRestoredPG stops a restored server and removes its directory.
func stopRestoredPG(ctx context.Context, pgBin, dir string) {
	_, _ = must(ctx, Cmd{Name: filepath.Join(pgBin, "pg_ctl"), Args: []string{"-D", dir, "-m", "immediate", "stop"}, User: "postgres"})
	_ = os.RemoveAll(dir)
}

// writeAs writes a file owned by user.
func writeAs(ctx context.Context, user, path, content string) error {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return err
	}
	_, err := must(ctx, Cmd{Name: "chown", Args: []string{user + ":" + user, path}})
	return err
}
