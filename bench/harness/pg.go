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
	tps, err := parseTPS(out)
	if err != nil {
		return Load{}, err
	}
	l := Load{TPS: tps}
	lat, err := readPgbenchLogs(dir)
	if err != nil {
		return l, err
	}
	l.P50MS, l.P99MS = percentile(lat, 50)/1000, percentile(lat, 99)/1000
	return l, nil
}

var tpsRE = regexp.MustCompile(`tps = ([0-9.]+) \(without initial connection time\)`)

// parseTPS reads pgbench's throughput line. Without one it fails, rather
// than record a throughput of 0.
func parseTPS(out string) (float64, error) {
	m := tpsRE.FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("pgbench printed no throughput line: %s", tail(out, 300))
	}
	return strconv.ParseFloat(m[1], 64)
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

// sampleWALLag samples pentym's Postgres capture lag once a second until
// ctx ends: the age of the newest change stored in the repository, as
// MongoDB's is measured. Each second it notes the server's flushed WAL
// position, reads how far the stored WAL reaches from the newest
// segment's key in the bucket, and takes the time since the server
// reached that position.
//
// The walsender's flush_lag is not used: it is the delay of the newest
// position pentym confirms, and pentym confirms just after each store,
// so it shows the upload's time, not how long a change waits to be safe.
func sampleWALLag(ctx context.Context, e *Env, prefix string, segSize uint64, notes *walNotes) []float64 {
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
			now, err := notes.note(bg)
			if err != nil {
				continue
			}
			k, err := newestKey(bg, e.S3, e.C.S3.Bucket, prefix+"/wal/", last)
			if err != nil || k == "" {
				continue
			}
			last = k
			stored, ok := walKeyEnd(k, segSize)
			if !ok {
				continue
			}
			if at, ok := notes.reached(stored); ok {
				out = append(out, now.Sub(at).Seconds())
			}
		}
	}
}

// walNote is how far the server's flushed WAL reached at a moment.
type walNote struct {
	at  time.Time
	lsn uint64
}

// walNotes are notes of the server's WAL position, oldest first, to find
// when it reached a stored position.
type walNotes []walNote

// note notes the server's flushed WAL position now, and returns the time.
func (n *walNotes) note(ctx context.Context) (time.Time, error) {
	at := time.Now()
	v, err := psql(ctx, "postgres", "SELECT pg_current_wal_flush_lsn()")
	if err != nil {
		return at, err
	}
	lsn, ok := parseLSN(v)
	if !ok {
		return at, fmt.Errorf("pg_current_wal_flush_lsn() gave %q", v)
	}
	*n = append(*n, walNote{at: at, lsn: lsn})
	return at, nil
}

// reached returns when the server's WAL reached lsn: between the last note
// at or before lsn and the next, in proportion to the WAL between them, as
// a fixed-rate load writes it; or the newest note's time when lsn is past
// it. It is false when lsn precedes every note. Notes before the one found
// are forgotten, as stored positions only grow.
func (n *walNotes) reached(lsn uint64) (time.Time, bool) {
	s := *n
	i := sort.Search(len(s), func(i int) bool { return s[i].lsn > lsn }) - 1
	if i < 0 {
		return time.Time{}, false
	}
	*n = s[i:]
	if i == len(s)-1 {
		return s[i].at, true
	}
	a, b := s[i], s[i+1]
	frac := float64(lsn-a.lsn) / float64(b.lsn-a.lsn)
	return a.at.Add(time.Duration(frac * float64(b.at.Sub(a.at)))), true
}

// parseLSN reads a WAL position as Postgres prints it, such as 0/3000060.
func parseLSN(s string) (uint64, bool) {
	hi, lo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return 0, false
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	return h<<32 | l, err1 == nil && err2 == nil
}

// walKeyRE matches a stored WAL segment's key (docs/repository-format.md):
// the segment's name, and a partial segment's end.
var walKeyRE = regexp.MustCompile(`/[0-9A-F]{8}/[0-9A-F]{8}([0-9A-F]{8})([0-9A-F]{8})(?:\.partial-([0-9A-F]{16}))?\.zst\.enc$`)

// walKeyEnd is the WAL position a stored segment's key reaches: a partial
// segment's end, or the end of a complete segment of segSize bytes.
func walKeyEnd(key string, segSize uint64) (uint64, bool) {
	m := walKeyRE.FindStringSubmatch(key)
	if m == nil || segSize == 0 {
		return 0, false
	}
	if m[3] != "" {
		v, err := strconv.ParseUint(m[3], 16, 64)
		return v, err == nil
	}
	log, err1 := strconv.ParseUint(m[1], 16, 32)
	seg, err2 := strconv.ParseUint(m[2], 16, 32)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return (log*(1<<32/segSize) + seg + 1) * segSize, true
}

// pgWALSegmentSize is the server's WAL segment size in bytes.
func pgWALSegmentSize(ctx context.Context) (uint64, error) {
	v, err := psql(ctx, "postgres", "SELECT setting FROM pg_settings WHERE name = 'wal_segment_size'")
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(v, 10, 64)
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
