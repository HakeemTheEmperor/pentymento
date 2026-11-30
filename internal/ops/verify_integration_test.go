// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package ops

import (
	"context"
	"math/rand/v2"
	"strconv"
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

// verifyAll runs each preset on the target's latest snapshot and checks
// it passes, logging what each level found.
func verifyAll(t *testing.T, f *fixture, e engine.Engine, target engine.Target, set Starter, work string) {
	t.Helper()
	for i, preset := range []string{PresetStandard, PresetDeep} {
		o := f.verify(t, e, preset)
		o.Target, o.Instances, o.WorkDir = target, set, work
		o.Rand = rand.New(rand.NewPCG(uint64(i), 7)) // #nosec G404 -- a test's choices
		ctx, cancel := context.WithTimeout(context.Background(), 2*restoreDeadline)
		res, err := o.Run(ctx)
		cancel()
		if res != nil {
			for _, l := range res.Levels {
				t.Logf("%s %s: passed %v; %s %v", preset, l.Level, l.Passed, l.Summary, l.Problems)
			}
		}
		if err != nil {
			t.Fatalf("verify %s: %v", preset, err)
		}
		want := map[string]int{PresetStandard: 5, PresetDeep: 6}[preset]
		if !res.Passed || len(res.Levels) != want || res.ReachedPosition == "" ||
			!strings.Contains(res.Levels[3].Summary, "reached the end of the stored log") || !strings.Contains(res.Levels[3].Summary, "; canary ") {
			t.Fatalf("verify %s = %+v", preset, res)
		}
		if preset == PresetDeep && !strings.Contains(res.Levels[5].Summary, "a random time in the window") {
			t.Errorf("L5 = %+v", res.Levels[5])
		}
	}
	if v, err := f.admin(t).Verified(context.Background(), target.ID); err != nil || len(v) != 1 {
		t.Errorf("verified = %+v, %v", v, err)
	}
}

// canaryWriter updates a target's canary as the agent does, checking it
// counts up.
func canaryWriter(t *testing.T, e engine.Canarist, target engine.Target) func() {
	t.Helper()
	var last int64
	return func() {
		t.Helper()
		v, err := e.WriteCanary(context.Background(), target)
		if err != nil {
			t.Fatalf("write the canary: %v", err)
		}
		if v.Seq != last+1 || v.Time.IsZero() || time.Since(v.Time) > time.Minute {
			t.Fatalf("canary = %+v after %d", v, last)
		}
		last = v.Seq
	}
}

// TestPostgresVerify (Build Order C26): with WAL captured around a base
// backup and writes after it, standard and deep verification pass on each
// supported version: the side instance replays to exactly where the
// stored WAL ends, matches the inventory, passes pg_amcheck, and a random
// point in the window restores.
func TestPostgresVerify(t *testing.T) {
	for _, version := range dbtest.PostgresVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			target, eng, dsn, _ := pgServer(t, version)
			eng.ToolDirs = newestClientTools()
			cfg, err := pgconn.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			target.Config.Database = cfg.Database
			// The canary's user: at first it cannot create pentym.canary;
			// with CREATE on the database, it can (docs/reference/config.md).
			pgSQL(t, dsn, "CREATE ROLE pentym_canary LOGIN PASSWORD 'canary-pw'")
			cnRef, _ := secrets.ParseRef("env:CN_PW")
			target.Config.Canary = config.Canary{Enabled: true}
			target.Config.Credentials.Canary = config.Credential{User: "pentym_canary", Password: cnRef}
			eng.Resolver = secrets.Resolver{Getenv: func(k string) string {
				if k == "CN_PW" {
					return "canary-pw"
				}
				return pgPasswords[k]
			}}
			if _, err := eng.WriteCanary(ctx, target); err == nil || !strings.Contains(err.Error(), "create pentym.canary") {
				t.Fatalf("the canary without CREATE on the database: %v", err)
			}
			pgSQL(t, dsn, "GRANT CREATE ON DATABASE "+cfg.Database+" TO pentym_canary")
			canary := canaryWriter(t, eng, target)
			canary()
			f := newFixture(t)
			tid, err := f.repo.PutTargetInfo(ctx, repo.TargetInfo{Name: target.Name, Engine: "postgres"})
			if err != nil {
				t.Fatal(err)
			}
			target.ID = tid
			sink := &walSink{r: f.repo, tid: tid}
			cctx, stopCapture := context.WithCancel(ctx)
			captured := make(chan error, 1)
			go func() { captured <- eng.Capture(cctx, target, "", sink) }()
			pgSQL(t, dsn, "SELECT pg_switch_wal()")
			waitUntil(t, "capture to start", time.Minute, func() bool { return sink.stored() > 0 })
			b := f.backup(eng)
			b.Target = target
			if res, err := b.Run(ctx); err != nil || res.Snapshot.CanaryInterval != 60 {
				t.Fatalf("backup: %+v, %v", res, err)
			}
			canary()
			pgSQL(t, dsn, "CREATE TABLE after_backup (id int PRIMARY KEY, note text)")
			for i := range 5 {
				pgSQL(t, dsn, "INSERT INTO after_backup SELECT i, md5(i::text) FROM generate_series("+
					strconv.Itoa(i*1000+1)+", "+strconv.Itoa(i*1000+1000)+") AS i")
				time.Sleep(300 * time.Millisecond)
			}
			canary()
			if version == "17" {
				// The stored WAL ends with a switch on one version, so L3's
				// expectation after a switch is tried for real too.
				pgSQL(t, dsn, "SELECT pg_switch_wal()")
			}
			end := lsnOfText(t, pgSQLAll(t, dsn, "SELECT pg_current_wal_flush_lsn()::text"))
			waitUntil(t, "capture to store the writes", 2*time.Minute, func() bool { return sink.stored() >= end })
			stopCapture()
			if err := <-captured; err != nil {
				t.Fatalf("capture: %v", err)
			}
			set, work := sideInstances(t, testProviders()[0])
			verifyAll(t, f, eng, target, set, work)
		})
	}
}

// TestMongoDBVerify (Build Order C26): the same for MongoDB, with the
// oplog captured around a snapshot and writes after it.
func TestMongoDBVerify(t *testing.T) {
	for _, version := range dbtest.MongoDBVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			mg := dbtest.StartMongoDB(t, version)
			target, eng, admin := mgServerWith(t, mg, 2000)
			events := admin.Database("app").Collection("events")
			// The canary's user can write the pentym database only.
			if err := admin.Database("admin").RunCommand(ctx, bson.D{{Key: "createUser", Value: "pentym_canary"}, {Key: "pwd", Value: "canary-pw"},
				{Key: "roles", Value: bson.A{bson.D{{Key: "role", Value: "readWrite"}, {Key: "db", Value: "pentym"}}}}}).Err(); err != nil {
				t.Fatal(err)
			}
			cnRef, _ := secrets.ParseRef("env:CN_PW")
			target.Config.Canary = config.Canary{Enabled: true}
			target.Config.Credentials.Canary = config.Credential{User: "pentym_canary", Password: cnRef}
			getenv := eng.Resolver.Getenv
			eng.Resolver = secrets.Resolver{Getenv: func(k string) string {
				if k == "CN_PW" {
					return "canary-pw"
				}
				return getenv(k)
			}}
			canary := canaryWriter(t, eng, target)
			canary()
			f := newFixture(t)
			tid, err := f.repo.PutTargetInfo(ctx, repo.TargetInfo{Name: target.Name, Engine: "mongodb"})
			if err != nil {
				t.Fatal(err)
			}
			target.ID = tid
			sink := &oplogSink{r: f.repo, tid: tid}
			cctx, stopCapture := context.WithCancel(ctx)
			captured := make(chan error, 1)
			go func() { captured <- eng.Capture(cctx, target, "", sink) }()
			time.Sleep(time.Second)
			if _, err := events.InsertOne(ctx, bson.D{{Key: "_id", Value: 0}, {Key: "note", Value: "a"}}); err != nil {
				t.Fatal(err)
			}
			a := oplogEntryTS(t, admin, "a")
			waitUntil(t, "capture to store a", time.Minute, func() bool { return !sink.stored().Less(a) })
			b := f.backup(eng)
			b.Target = target
			if res, err := b.Run(ctx); err != nil || res.Snapshot.CanaryInterval != 60 {
				t.Fatalf("backup: %+v, %v", res, err)
			}
			canary()
			for i := 1; i <= 5; i++ {
				docs := make([]any, 0, 200)
				for j := range 200 {
					docs = append(docs, bson.D{{Key: "_id", Value: i*1000 + j}, {Key: "note", Value: "later"}})
				}
				if _, err := events.InsertMany(ctx, docs); err != nil {
					t.Fatal(err)
				}
				time.Sleep(300 * time.Millisecond)
			}
			canary()
			if _, err := events.InsertOne(ctx, bson.D{{Key: "_id", Value: -1}, {Key: "note", Value: "z"}}); err != nil {
				t.Fatal(err)
			}
			end := oplogEntryTS(t, admin, "z")
			waitUntil(t, "capture to store the writes", 2*time.Minute, func() bool { return !sink.stored().Less(end) })
			stopCapture()
			if err := <-captured; err != nil {
				t.Fatalf("capture: %v", err)
			}
			set, work := sideInstances(t, testProviders()[0])
			verifyAll(t, f, eng, target, set, work)
		})
	}
}
