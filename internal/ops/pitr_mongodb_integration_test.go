// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package ops

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// oplogSink stores captured oplog batches into the repository, as the
// agent does.
type oplogSink struct {
	r    *repo.Repository
	tid  string
	mu   sync.Mutex
	last repo.OplogTS
}

func (s *oplogSink) Segment(ctx context.Context, seg engine.Segment) error {
	first, ok1 := oplogTS(string(seg.First))
	last, ok2 := oplogTS(string(seg.Last))
	if !ok1 || !ok2 {
		return errors.New("a batch without positions: " + string(seg.First) + " " + string(seg.Last))
	}
	if err := s.r.PutOplogBatch(ctx, s.tid, first, last, seg.Data); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last.Less(last) {
		s.last = last
	}
	return nil
}

func (*oplogSink) Event(context.Context, engine.Event) error { return nil }

func (s *oplogSink) stored() repo.OplogTS {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// oplogEntryTS finds the oplog timestamp of the insert of a note into
// app.events.
func oplogEntryTS(t *testing.T, admin *mongo.Client, note string) repo.OplogTS {
	t.Helper()
	return insertTS(t, admin, "app.events", note)
}

// insertTS finds the oplog timestamp of the insert of a note into a
// collection.
func insertTS(t *testing.T, admin *mongo.Client, ns, note string) repo.OplogTS {
	t.Helper()
	var e struct {
		TS bson.Timestamp `bson:"ts"`
	}
	err := admin.Database("local").Collection("oplog.rs").FindOne(context.Background(),
		bson.D{{Key: "ns", Value: ns}, {Key: "op", Value: "i"}, {Key: "o.note", Value: note}}).Decode(&e)
	if err != nil {
		t.Fatalf("find %s in the oplog: %v", note, err)
	}
	return repo.OplogTS{T: e.TS.T, I: e.TS.I}
}

// serverTime is the server's clock, which oplog wall times come from.
func serverTime(t *testing.T, admin *mongo.Client) time.Time {
	t.Helper()
	var h struct {
		LocalTime time.Time `bson:"localTime"`
	}
	if err := admin.Database("admin").RunCommand(context.Background(), bson.D{{Key: "hello", Value: 1}}).Decode(&h); err != nil {
		t.Fatal(err)
	}
	return h.LocalTime
}

// eventNotes lists app.events' notes, in _id order.
func eventNotes(t *testing.T, cl *mongo.Client) string {
	t.Helper()
	return notesOf(t, cl, "events")
}

// notesOf lists a collection of app's notes, in _id order.
func notesOf(t *testing.T, cl *mongo.Client, coll string) string {
	t.Helper()
	cur, err := cl.Database("app").Collection(coll).Find(context.Background(), bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatal(err)
	}
	var docs []struct {
		Note string `bson:"note"`
	}
	if err := cur.All(context.Background(), &docs); err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, d := range docs {
		notes = append(notes, d.Note)
	}
	return strings.Join(notes, ",")
}

// connectTo connects directly to a server as a user.
func connectTo(t *testing.T, c instance.Conn, user, password string) *mongo.Client {
	t.Helper()
	cl, err := mongo.Connect(options.Client().
		SetHosts([]string{net.JoinHostPort(c.Host, strconv.Itoa(c.Port))}).SetDirect(true).
		SetAuth(options.Credential{Username: user, Password: password, AuthSource: "admin"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Disconnect(context.Background()) })
	return cl
}

// TestMongoDBPointInTime (Build Order C22): the oplog is captured around a
// snapshot while events a, b, c and d are written, then a later write goes
// to app.audit and app.events is dropped. Restores to a time between b and
// c and to just before c's oplog entry hold a and b only, with the rest of
// the database as it was then. A time after the newest stored entry is
// refused. Extraction loads events back into production under a safe name
// (then _2), or in place now it is gone, with its index, and leaves audit
// as it is. A rewind to the same time leaves a data directory that starts
// as a server with the deployment's own users and a and b.
func TestMongoDBPointInTime(t *testing.T) {
	for _, version := range dbtest.MongoDBVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			mg := dbtest.StartMongoDB(t, version)
			target, eng, admin := mgServerWith(t, mg, 2000)
			events := admin.Database("app").Collection("events")
			if _, err := events.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "note", Value: 1}}}); err != nil {
				t.Fatal(err)
			}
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
			sink := &oplogSink{r: f.repo, tid: tid}
			cctx, stopCapture := context.WithCancel(ctx)
			captured := make(chan error, 1)
			go func() { captured <- eng.Capture(cctx, target, "", sink) }()
			// Capture has begun once it has stored a's insert, so the
			// snapshot ends inside what it stores.
			time.Sleep(time.Second)
			insert(1, "a")
			a := oplogEntryTS(t, admin, "a")
			waitUntil(t, "capture to store a", time.Minute, func() bool { return !sink.stored().Less(a) })

			b := f.backup(eng)
			b.Target = target
			if _, err := b.Run(ctx); err != nil {
				t.Fatalf("backup: %v", err)
			}
			insert(2, "b")
			want := mongoChecksums(t, admin)
			delete(want, "events")
			time.Sleep(1200 * time.Millisecond)
			between := serverTime(t, admin)
			time.Sleep(1200 * time.Millisecond)
			insert(3, "c")
			c := oplogEntryTS(t, admin, "c")
			insert(4, "d")
			audit := admin.Database("app").Collection("audit")
			if _, err := audit.InsertOne(ctx, bson.D{{Key: "_id", Value: 1}, {Key: "note", Value: "after the point"}}); err != nil {
				t.Fatal(err)
			}
			if err := events.Drop(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := audit.InsertOne(ctx, bson.D{{Key: "_id", Value: 2}, {Key: "note", Value: "after the drop"}}); err != nil {
				t.Fatal(err)
			}
			end := insertTS(t, admin, "app.audit", "after the drop")
			waitUntil(t, "capture to store the writes", 2*time.Minute, func() bool { return !sink.stored().Less(end) })
			stopCapture()
			if err := <-captured; err != nil {
				t.Fatalf("capture: %v", err)
			}
			t.Logf("time between b and c %s, c at %s", between, oplogText(c))

			set, work := sideInstances(t, testProviders()[0])
			var restoreExtract func(t *testing.T, p engine.Point, rewindDir string, ex *engine.ExtractRequest) (*RestoreResult, error)
			restore := func(t *testing.T, p engine.Point, rewindDir string) (*RestoreResult, error) {
				t.Helper()
				return restoreExtract(t, p, rewindDir, nil)
			}
			restoreExtract = func(t *testing.T, p engine.Point, rewindDir string, ex *engine.ExtractRequest) (*RestoreResult, error) {
				t.Helper()
				o := f.restore(t, eng, set, work)
				o.Target, o.Point, o.RewindDir, o.Extract = target, p, rewindDir, ex
				o.Suffix = func(at time.Time) string { return "_recovered_" + at.UTC().Format("20060102") }
				rctx, cancel := context.WithTimeout(ctx, restoreDeadline)
				defer cancel()
				return o.Run(rctx)
			}
			for _, tt := range []struct {
				name  string
				point engine.Point
			}{
				{"time", engine.Point{Time: between}},
				{"position", engine.Point{Before: engine.Position(oplogText(c))}},
			} {
				t.Run(tt.name, func(t *testing.T) {
					res, err := restore(t, tt.point, "")
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := res.Close(context.Background()); err != nil {
							t.Errorf("close: %v", err)
						}
					}()
					ic := res.Instance.Conn()
					side := connectTo(t, ic, ic.User, string(ic.Password.Expose()))
					if got := eventNotes(t, side); got != "a,b" {
						t.Errorf("restored events = %q, want a,b", got)
					}
					got := mongoChecksums(t, side)
					for name, sum := range want {
						if got[name] != sum {
							t.Errorf("%s: restored %q, source %q", name, got[name], sum)
						}
					}
					// Replay stopped before c; the server's periodic no-op
					// entries may come after b.
					r := res.Reached
					pos, ok := oplogTS(string(r.Position))
					if !ok || !pos.Less(c) || pos.Less(a) || tt.point.Before == "" && r.Time.After(between) {
						t.Errorf("reached = %+v", r)
					}
					t.Logf("reached %+v from snapshot %s", res.Reached, res.Snapshot.ID)
				})
			}

			t.Run("unreachable", func(t *testing.T) {
				_, err := restore(t, engine.Point{Time: time.Now().Add(time.Hour)}, "")
				var me *msg.Error
				if !errors.As(err, &me) || me.Code != msg.ExitUnrecoverable || me.Message.ID != IDUnreachable ||
					!strings.Contains(me.Message.Fact, "after the newest stored change") {
					t.Errorf("restore after the newest entry = %v", err)
				}
			})

			t.Run("extract", func(t *testing.T) {
				at := engine.Point{Time: between}
				res, err := restoreExtract(t, at, "", &engine.ExtractRequest{Objects: []string{"app.events"}})
				if err != nil {
					t.Fatal(err)
				}
				name := "events_recovered_" + between.UTC().Format("20060102")
				if ex := res.Extracted; len(ex.Objects) != 1 || ex.Objects[0].Source != "app.events" || ex.Objects[0].Name != "app."+name || ex.Objects[0].Rows != 2 {
					t.Fatalf("extracted %+v", ex.Objects)
				}
				if res.Instance != nil {
					t.Error("the side instance was kept after the extraction")
				}
				if got := notesOf(t, admin, name); got != "a,b" {
					t.Errorf("%s holds %q", name, got)
				}
				specs, err := admin.Database("app").Collection(name).Indexes().ListSpecifications(ctx)
				if err != nil || len(specs) != 2 {
					t.Errorf("indexes of %s: %+v, %v", name, specs, err)
				}
				// Later writes elsewhere are untouched.
				if got := notesOf(t, admin, "audit"); got != "after the point,after the drop" {
					t.Errorf("audit = %q", got)
				}

				res, err = restoreExtract(t, at, "", &engine.ExtractRequest{Objects: []string{"app.events"}})
				if err != nil {
					t.Fatal(err)
				}
				if got := res.Extracted.Objects[0].Name; got != "app."+name+"_2" {
					t.Errorf("a second restore named %s", got)
				}

				res, err = restoreExtract(t, at, "", &engine.ExtractRequest{Objects: []string{"app.events"}, InPlace: true})
				if err != nil {
					t.Fatal(err)
				}
				if got := res.Extracted.Objects[0].Name; got != "app.events" || eventNotes(t, admin) != "a,b" {
					t.Errorf("in place: %s holds %q", got, eventNotes(t, admin))
				}
				var me *msg.Error
				_, err = restoreExtract(t, at, "", &engine.ExtractRequest{Objects: []string{"app.events"}, InPlace: true})
				if !errors.As(err, &me) || me.Message.ID != engine.IDObjectExists {
					t.Errorf("in place over an existing collection = %v", err)
				}
				_, err = restoreExtract(t, at, "", &engine.ExtractRequest{Objects: []string{"app.no_such"}})
				if !errors.As(err, &me) || me.Message.ID != engine.IDObjectMissing {
					t.Errorf("a missing collection = %v", err)
				}
			})

			t.Run("rewind", func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "rewound")
				res, err := restore(t, engine.Point{Time: between}, dir)
				if err != nil {
					t.Fatal(err)
				}
				// It starts as it is, with the deployment's own users.
				inst, err := set.Start(ctx, instance.Spec{Engine: "mongodb", Version: version, DataDir: dir, RunID: res.RunID + "-check"})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = inst.Stop(context.Background()) }()
				root := options.Client().ApplyURI(mg.URI).Auth
				cl := connectTo(t, inst.Conn(), root.Username, root.Password)
				waitUntil(t, "the rewound server", time.Minute, func() bool {
					return cl.Ping(ctx, nil) == nil
				})
				if got := eventNotes(t, cl); got != "a,b" {
					t.Errorf("rewound events = %q, want a,b", got)
				}
				n, err := cl.Database("admin").Collection("system.users").CountDocuments(ctx, bson.D{{Key: "user", Value: inst.Conn().User}})
				if err != nil || n != 0 {
					t.Errorf("pentym's side user is left in the rewound data: %d, %v", n, err)
				}
				n, err = cl.Database("admin").Collection("system.users").CountDocuments(ctx, bson.D{{Key: "user", Value: "pentym_backup"}})
				if err != nil || n != 1 {
					t.Errorf("the deployment's backup user: %d, %v", n, err)
				}
			})
		})
	}
}
