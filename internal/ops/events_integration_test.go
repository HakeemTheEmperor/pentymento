// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package ops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// eventSink records detected events and keeps the catalog timeline in
// the repository, as the agent does, around a sink that stores the log.
type eventSink struct {
	engine.LogSink
	r      *repo.Repository
	tid    string
	engine string
}

func (s *eventSink) Event(ctx context.Context, e engine.Event) error {
	re := repo.Event{Target: s.tid, Type: e.Type, Object: e.Object, Database: e.Database, XID: e.XID,
		Position: string(e.Position), Time: e.Time}
	if s.engine == "postgres" {
		re.LSN = string(e.Position)
	} else {
		re.OplogTS = string(e.Position)
	}
	_, err := s.r.PutEvent(ctx, re)
	return err
}

func (s *eventSink) PutCatalog(ctx context.Context, at time.Time, data json.RawMessage) error {
	return s.r.PutCatalog(ctx, s.tid, at, data)
}

func (s *eventSink) CatalogTimes(ctx context.Context) ([]time.Time, error) {
	return s.r.CatalogTimes(ctx, s.tid)
}

func (s *eventSink) Catalog(ctx context.Context, at time.Time) (json.RawMessage, error) {
	return s.r.Catalog(ctx, s.tid, at)
}

// onlyEvent waits for the target's one event and finds it by number, as
// pentym events and --before-event do.
func onlyEvent(t *testing.T, f *fixture, tid, typ, object string) *repo.Event {
	t.Helper()
	ctx := context.Background()
	admin := f.admin(t)
	waitUntil(t, "the event to be recorded", time.Minute, func() bool {
		evs, err := admin.Events(ctx, tid, time.Time{})
		return err == nil && len(evs) > 0
	})
	evs, err := admin.Events(ctx, tid, time.Now().Add(-time.Hour))
	if err != nil || len(evs) != 1 || evs[0].Type != typ || evs[0].Object != object || evs[0].Number != 1 {
		t.Fatalf("events = %+v, %v; want only %s %s", evs, err, typ, object)
	}
	ev, err := admin.FindEvent(ctx, tid, "1")
	if err != nil || ev.ID != evs[0].ID {
		t.Fatalf("event 1 = %+v, %v", ev, err)
	}
	return ev
}

// TestPostgresBeforeEvent (Build Order C25): a DROP TABLE is detected
// while WAL is captured, listed as event 1, and restoring to just before
// it brings the table back with every row, while writes after the drop
// are untouched.
func TestPostgresBeforeEvent(t *testing.T) {
	for _, version := range dbtest.PostgresVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			target, eng, dsn, _ := pgServer(t, version)
			cfg, err := pgconn.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			target.Config.Database = cfg.Database
			rsRef, _ := secrets.ParseRef("env:RS_PW")
			target.Config.Credentials.Restore = config.Credential{User: "pentym_restore", Password: rsRef}
			eng.Resolver = secrets.Resolver{Getenv: func(k string) string {
				return map[string]string{"BK_PW": "backup-pw", "RS_PW": "restore-pw"}[k]
			}}
			eng.ToolDirs = newestClientTools()
			pgSQL(t, dsn, "CREATE ROLE pentym_restore LOGIN PASSWORD 'restore-pw'")
			pgSQL(t, dsn, "GRANT USAGE, CREATE ON SCHEMA public TO pentym_restore")
			pgSQL(t, dsn, "DROP TABLE orders") // the shared server's 100 MB; a small one is quicker to extract
			pgSQL(t, dsn, "CREATE TABLE orders (id int PRIMARY KEY, note text NOT NULL)")
			pgSQL(t, dsn, "INSERT INTO orders SELECT i, md5(i::text) FROM generate_series(1, 1000) AS i")
			pgSQL(t, dsn, "CREATE TABLE audit (id serial PRIMARY KEY, what text)")

			f := newFixture(t)
			tid, err := f.repo.PutTargetInfo(ctx, repo.TargetInfo{Name: target.Name, Engine: "postgres"})
			if err != nil {
				t.Fatal(err)
			}
			target.ID = tid
			wal := &walSink{r: f.repo, tid: tid}
			sink := &eventSink{LogSink: wal, r: f.repo, tid: tid, engine: "postgres"}
			cctx, stopCapture := context.WithCancel(ctx)
			captured := make(chan error, 1)
			go func() { captured <- eng.Capture(cctx, target, "", sink) }()
			pgSQL(t, dsn, "SELECT pg_switch_wal()")
			waitUntil(t, "capture to start", time.Minute, func() bool { return wal.stored() > 0 })
			b := f.backup(eng)
			b.Target = target
			if _, err := b.Run(ctx); err != nil {
				t.Fatalf("backup: %v", err)
			}
			// Rows written after the backup, then the mistake, then writes
			// the restore must not touch.
			pgSQL(t, dsn, "INSERT INTO orders (id, note) SELECT i, 'late' FROM generate_series(1001, 1005) AS i")
			pgSQL(t, dsn, "DROP TABLE orders")
			pgSQL(t, dsn, "INSERT INTO audit (what) VALUES ('after the drop')")
			end := lsnOfText(t, pgSQLAll(t, dsn, "SELECT pg_current_wal_flush_lsn()::text"))
			pgSQL(t, dsn, "SELECT pg_switch_wal()")
			waitUntil(t, "capture to store the writes", 2*time.Minute, func() bool { return wal.stored() >= end })
			ev := onlyEvent(t, f, tid, "DROP TABLE", "public.orders")
			stopCapture()
			if err := <-captured; err != nil {
				t.Fatalf("capture: %v", err)
			}
			if ev.Database != cfg.Database || ev.XID == "" || ev.LSN != ev.Position {
				t.Errorf("event = %+v", ev)
			}

			set, work := sideInstances(t, testProviders()[0])
			o := f.restore(t, eng, set, work)
			o.Target, o.Point = target, engine.Point{Before: engine.Position(ev.Position)}
			o.Extract = &engine.ExtractRequest{Objects: []string{ev.Object}}
			o.Suffix = func(at time.Time) string { return "_recovered_" + at.UTC().Format("20060102") }
			rctx, cancel := context.WithTimeout(ctx, restoreDeadline)
			defer cancel()
			res, err := o.Run(rctx)
			if err != nil {
				t.Fatal(err)
			}
			ex := res.Extracted
			if len(ex.Objects) != 1 || !strings.HasPrefix(ex.Objects[0].Name, "public.orders_recovered_") || ex.Objects[0].Rows != 1005 {
				t.Fatalf("extracted %+v", ex.Objects)
			}
			if got := pgSQLAll(t, dsn, "SELECT count(*)::text FROM "+ex.Objects[0].Name+" WHERE note = 'late'"); got != "5" {
				t.Errorf("the rows written just before the drop: %s of 5", got)
			}
			if got := pgSQLAll(t, dsn, "SELECT string_agg(what, ',') FROM audit"); got != "after the drop" {
				t.Errorf("audit = %q", got)
			}
		})
	}
}

// TestMongoDBBeforeEvent (Build Order C25): a collection drop is detected
// while the oplog is captured, listed as event 1, and restoring to just
// before it brings the collection back with every document, while writes
// after the drop are untouched.
func TestMongoDBBeforeEvent(t *testing.T) {
	for _, version := range dbtest.MongoDBVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			mg := dbtest.StartMongoDB(t, version)
			target, eng, admin := mgServerWith(t, mg, 2000)
			events := admin.Database("app").Collection("events")
			insert := func(id int, note string) {
				t.Helper()
				if _, err := events.InsertOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "note", Value: note}}); err != nil {
					t.Fatal(err)
				}
			}

			f := newFixture(t)
			tid, err := f.repo.PutTargetInfo(ctx, repo.TargetInfo{Name: target.Name, Engine: "mongodb"})
			if err != nil {
				t.Fatal(err)
			}
			target.ID = tid
			oplog := &oplogSink{r: f.repo, tid: tid}
			sink := &eventSink{LogSink: oplog, r: f.repo, tid: tid, engine: "mongodb"}
			cctx, stopCapture := context.WithCancel(ctx)
			captured := make(chan error, 1)
			go func() { captured <- eng.Capture(cctx, target, "", sink) }()
			time.Sleep(time.Second)
			insert(1, "a")
			a := oplogEntryTS(t, admin, "a")
			waitUntil(t, "capture to store a", time.Minute, func() bool { return !oplog.stored().Less(a) })
			b := f.backup(eng)
			b.Target = target
			if _, err := b.Run(ctx); err != nil {
				t.Fatalf("backup: %v", err)
			}
			insert(2, "b")
			insert(3, "c")
			if err := events.Drop(ctx); err != nil {
				t.Fatal(err)
			}
			audit := admin.Database("app").Collection("audit")
			if _, err := audit.InsertOne(ctx, bson.D{{Key: "_id", Value: 1}, {Key: "note", Value: "after the drop"}}); err != nil {
				t.Fatal(err)
			}
			end := insertTS(t, admin, "app.audit", "after the drop")
			waitUntil(t, "capture to store the writes", 2*time.Minute, func() bool { return !oplog.stored().Less(end) })
			ev := onlyEvent(t, f, tid, "drop", "app.events")
			stopCapture()
			if err := <-captured; err != nil {
				t.Fatalf("capture: %v", err)
			}
			if ev.OplogTS != ev.Position || ev.XID != "" {
				t.Errorf("event = %+v", ev)
			}

			set, work := sideInstances(t, testProviders()[0])
			o := f.restore(t, eng, set, work)
			o.Target, o.Point = target, engine.Point{Before: engine.Position(ev.Position)}
			o.Extract = &engine.ExtractRequest{Objects: []string{ev.Object}}
			o.Suffix = func(at time.Time) string { return "_recovered_" + at.UTC().Format("20060102") }
			rctx, cancel := context.WithTimeout(ctx, restoreDeadline)
			defer cancel()
			res, err := o.Run(rctx)
			if err != nil {
				t.Fatal(err)
			}
			ex := res.Extracted
			if len(ex.Objects) != 1 || !strings.HasPrefix(ex.Objects[0].Name, "app.events_recovered_") || ex.Objects[0].Rows != 3 {
				t.Fatalf("extracted %+v", ex.Objects)
			}
			if got := notesOf(t, admin, strings.TrimPrefix(ex.Objects[0].Name, "app.")); got != "a,b,c" {
				t.Errorf("%s holds %q", ex.Objects[0].Name, got)
			}
			if got := notesOf(t, admin, "audit"); got != "after the drop" {
				t.Errorf("audit = %q", got)
			}
		})
	}
}
