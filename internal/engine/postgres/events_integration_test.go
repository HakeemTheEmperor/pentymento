// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pglogrepl"

	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// eventsSink records capture's events and keeps its catalog timeline in
// memory.
type eventsSink struct {
	*eventSink
	*memStore
}

// walRecorder keeps the WAL capture streams, from a position on.
type walRecorder struct {
	mu    sync.Mutex
	from  uint64
	start uint64
	data  []byte
}

func (w *walRecorder) WAL(_ uint32, start pglogrepl.LSN, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := uint64(start)
	if w.from == 0 || s+uint64(len(data)) <= w.from {
		return
	}
	if w.data == nil {
		w.start = max(s, w.from)
		data = data[w.start-s:]
	} else if s != w.start+uint64(len(w.data)) {
		return // not contiguous: never, in one timeline
	}
	w.data = append(w.data, data...)
}

// record starts keeping WAL from the page holding lsn.
func (w *walRecorder) record(lsn uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.from = lsn / 8192 * 8192
}

// TestPostgresEvents (Build Order C23): capture detects TRUNCATE, DROP
// TABLE (in the target's database and another) and DROP DATABASE, and
// reports none of VACUUM FULL, CLUSTER, a rewriting ALTER TABLE, REINDEX
// and SET TABLESPACE, on each supported version. With
// PENTYM_WRITE_WAL_CORPUS set to a directory, the WAL and catalog timeline
// are written there as pg<version>.wal and pg<version>.json for
// testdata/walcorpus.
func TestPostgresEvents(t *testing.T) {
	for _, version := range dbtest.PostgresVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			s := startServer(t, version)
			e := s.engine(t)
			e.CatalogEvery = 300 * time.Millisecond
			hba := s.exec(t, e, "SELECT current_setting('hba_file')")[0][0]
			s.pg.Exec(t, "sh", "-c", "echo 'host replication all all scram-sha-256' >> "+hba)
			s.exec(t, e, "SELECT pg_reload_conf()")
			s.env["REPL_PW"] = "repl-pw-" + randomHex(8)
			s.exec(t, e, "CREATE ROLE pentym_repl LOGIN REPLICATION PASSWORD '"+s.env["REPL_PW"]+"'")
			s.pg.Exec(t, "sh", "-c", "mkdir -p /tmp/fast && chown postgres /tmp/fast")
			for _, sql := range []string{
				"CREATE TABLESPACE fast LOCATION '/tmp/fast'",
				"CREATE TABLE orders (id serial PRIMARY KEY, note text)",
				"INSERT INTO orders (note) SELECT repeat(md5(i::text), 300) FROM generate_series(1, 20) AS i", // TOAST
				"CREATE INDEX orders_note ON orders (left(note, 10))",
				"CREATE TABLE sessions (id int PRIMARY KEY, data text)",
				"INSERT INTO sessions SELECT i, md5(i::text) FROM generate_series(1, 50) AS i",
				"CREATE TABLE vacuumed (id int PRIMARY KEY, n int)",
				"CREATE TABLE clustered (id int PRIMARY KEY, n int)",
				"CREATE TABLE altered (id int PRIMARY KEY, n int)",
				"CREATE TABLE reindexed (id int PRIMARY KEY, n int)",
				"CREATE TABLE moved (id int PRIMARY KEY, n int)",
				"INSERT INTO vacuumed SELECT i, i FROM generate_series(1, 50) AS i",
				"INSERT INTO clustered SELECT i, i FROM generate_series(1, 50) AS i",
				"INSERT INTO altered SELECT i, i FROM generate_series(1, 50) AS i",
				"INSERT INTO reindexed SELECT i, i FROM generate_series(1, 50) AS i",
				"INSERT INTO moved SELECT i, i FROM generate_series(1, 50) AS i",
				"CREATE DATABASE scratch",
				"CREATE DATABASE other",
			} {
				s.exec(t, e, sql)
			}
			su := s.superuser()
			other, err := e.connectDB(ctx, su, su.Config.Credentials.Backup, "other", false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Close(context.Background()) }()
			inOther := func(sql string) {
				t.Helper()
				if _, err := other.Exec(ctx, sql).ReadAll(); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			inOther("CREATE TABLE audit (id int PRIMARY KEY, what text)")

			// Capture as pentym_repl, the catalog read as the backup role
			// (the superuser here, to reach every database).
			tg := su
			ref, _ := secrets.ParseRef("env:REPL_PW")
			tg.Config.Credentials.Replication.User, tg.Config.Credentials.Replication.Password = "pentym_repl", ref
			rec := &walRecorder{}
			e.Observer = rec
			sink := &eventsSink{eventSink: &eventSink{}, memStore: &memStore{}}
			cctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- e.Capture(cctx, tg, "", sink) }()
			defer cancel()
			waitActive(t, s, e, tg.Config.SlotName(tg.Name))
			// The timeline holds every table before anything happens.
			waitFor(t, "the catalog timeline", 30*time.Second, func() bool { return latestHas(t, sink.memStore, "other", "audit") })
			startLSN := lsnOf(t, s.exec(t, e, "SELECT pg_current_wal_insert_lsn()::text")[0][0])
			rec.record(startLSN)

			for _, sql := range []string{
				"VACUUM FULL vacuumed",
				"CLUSTER clustered USING clustered_pkey",
				"ALTER TABLE altered ALTER COLUMN n TYPE bigint",
				"REINDEX TABLE reindexed",
				"ALTER TABLE moved SET TABLESPACE fast",
				"TRUNCATE sessions",
				"DROP TABLE orders",
				"DROP DATABASE scratch",
			} {
				s.exec(t, e, sql)
			}
			inOther("DROP TABLE audit")
			want := []string{
				"TRUNCATE public.sessions in pentym_test",
				"DROP TABLE public.orders in pentym_test",
				"DROP DATABASE scratch",
				"DROP TABLE public.audit in other",
			}
			waitFor(t, "the events", time.Minute, func() bool { return len(sink.got()) >= len(want) })
			endLSN := lsnOf(t, s.exec(t, e, "SELECT pg_current_wal_flush_lsn()::text")[0][0])
			waitFor(t, "capture to pass the last change", time.Minute, func() bool {
				rec.mu.Lock()
				defer rec.mu.Unlock()
				return rec.start+uint64(len(rec.data)) >= endLSN
			})
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("capture: %v", err)
			}
			got := described(sink.eventSink)
			if !slices.Equal(got, want) {
				t.Errorf("events = %q\nwant     %q", got, want)
			}
			for _, ev := range sink.events {
				if ev.XID == "" || ev.Position == "" || ev.Time.IsZero() {
					t.Errorf("event without a position: %+v", ev)
				}
			}
			if dir := os.Getenv("PENTYM_WRITE_WAL_CORPUS"); dir != "" {
				writeCorpus(t, dir, version, rec, sink.memStore, want)
			}
		})
	}
}

// latestHas reports whether the newest stored snapshot lists a table in a
// database.
func latestHas(t *testing.T, m *memStore, db, table string) bool {
	t.Helper()
	times, _ := m.CatalogTimes(context.Background())
	if len(times) == 0 {
		return false
	}
	data, err := m.Catalog(context.Background(), times[len(times)-1])
	if err != nil {
		t.Fatal(err)
	}
	c, err := decodeCatalog(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range c.Databases {
		for _, r := range d.Relations {
			if d.Name == db && r.Name == table {
				return true
			}
		}
	}
	return false
}

func lsnOf(t *testing.T, s string) uint64 {
	t.Helper()
	l, err := pglogrepl.ParseLSN(s)
	if err != nil {
		t.Fatal(err)
	}
	return uint64(l)
}

func waitFor(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func writeCorpus(t *testing.T, dir, version string, rec *walRecorder, store *memStore, want []string) {
	t.Helper()
	times, _ := store.CatalogTimes(context.Background())
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	c := corpus{Version: version, SegSize: 16 << 20, Start: rec.start, Want: want}
	for _, at := range times {
		data, _ := store.Catalog(context.Background(), at)
		c.Catalogs = append(c.Catalogs, data)
	}
	meta, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil { // #nosec G703 -- the corpus directory the developer named
		t.Fatal(err)
	}
	base := filepath.Join(dir, "pg"+version)
	if err := os.WriteFile(base+".wal", rec.data, 0o600); err != nil { // #nosec G703 -- the corpus directory the developer named
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".json", meta, 0o600); err != nil { // #nosec G703 -- the corpus directory the developer named
		t.Fatal(err)
	}
	t.Logf("WAL corpus written: %s.wal (%d bytes from %X/%X), %d catalog snapshots",
		base, len(rec.data), rec.start>>32, uint32(rec.start), len(c.Catalogs)) // #nosec G115 -- the low half
}

var _ engine.CatalogStore = (*eventsSink)(nil)
