// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package mongodb

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

// eventLogSink records what capture stores and the events it detects,
// noting how many segments were stored when each event arrived.
type eventLogSink struct {
	logSink
	emu    sync.Mutex
	events []engine.Event
	stored []int
}

func (s *eventLogSink) Event(_ context.Context, e engine.Event) error {
	n := len(s.segments())
	s.emu.Lock()
	defer s.emu.Unlock()
	s.events = append(s.events, e)
	s.stored = append(s.stored, n)
	return nil
}

func (s *eventLogSink) got() ([]engine.Event, []int) {
	s.emu.Lock()
	defer s.emu.Unlock()
	return append([]engine.Event(nil), s.events...), append([]int(nil), s.stored...)
}

// oplogAt reads the oplog entry at a position.
func oplogAt(t *testing.T, c *mongo.Client, p engine.Position) bson.Raw {
	t.Helper()
	ts, err := ParsePosition(p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.Database("local").Collection("oplog.rs").FindOne(context.Background(), bson.D{{Key: "ts", Value: ts}}).Raw()
	if err != nil {
		t.Fatalf("the oplog entry at %s: %v", p, err)
	}
	return raw
}

// firstOp returns the position of the first oplog entry after from that
// holds an operation matching ok, also inside applyOps.
func firstOp(t *testing.T, c *mongo.Client, from engine.Position, ok func(oplogOp) bool) engine.Position {
	t.Helper()
	ts, _ := ParsePosition(from)
	cur, err := c.Database("local").Collection("oplog.rs").Find(context.Background(),
		bson.D{{Key: "ts", Value: bson.D{{Key: "$gt", Value: ts}}}}, options.Find().SetSort(bson.D{{Key: "$natural", Value: 1}}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cur.Close(context.Background()) }()
	for cur.Next(context.Background()) {
		e, err := parseEntry(cur.Current)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(e.ops, ok) {
			return Position(e.ts)
		}
	}
	t.Fatal("no such oplog entry")
	return ""
}

// TestOplogEvents detects each event type while capturing, on each
// supported version (PRD 7.4), and reports nothing for ordinary deletes,
// TTL expiry, or $out replacing its output.
func TestOplogEvents(t *testing.T) {
	for _, version := range dbtest.MongoDBVersions() {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := setup(t, dbtest.StartMongoDB(t, version))
			e, tg := s.engine(t), s.target("pentym_backup")
			c := s.admin
			run := func(db string, cmd bson.D) {
				t.Helper()
				if err := c.Database(db).RunCommand(ctx, cmd).Err(); err != nil {
					t.Fatalf("%v: %v", cmd, err)
				}
			}
			fill := func(coll *mongo.Collection, n int, doc func(int) bson.D) {
				t.Helper()
				docs := make([]any, 0, n)
				for i := range n {
					docs = append(docs, doc(i))
				}
				if _, err := coll.InsertMany(ctx, docs); err != nil {
					t.Fatal(err)
				}
			}
			byID := func(i int) bson.D { return bson.D{{Key: "_id", Value: i}, {Key: "n", Value: i}} }
			shop := c.Database("shop")
			// Expire TTL documents quickly; the default pass is every 60 s.
			if err := c.Database("admin").RunCommand(ctx, bson.D{{Key: "setParameter", Value: 1}, {Key: "ttlMonitorSleepSecs", Value: 1}}).Err(); err != nil {
				t.Logf("ttlMonitorSleepSecs: %v; waiting for the default pass", err)
			}
			if _, err := shop.Collection("ttl").Indexes().CreateOne(ctx, mongo.IndexModel{
				Keys: bson.D{{Key: "at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(3600)}); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"orders", "a", "b", "big", "small", "report", "moved"} {
				fill(shop.Collection(n), 5000, byID)
			}
			for _, n := range []string{"c1", "c2", "c3"} {
				fill(c.Database("gone").Collection(n), 10, byID)
			}
			run("iot", bson.D{{Key: "create", Value: "weather"}, {Key: "timeseries", Value: bson.D{{Key: "timeField", Value: "at"}}}})
			fill(c.Database("iot").Collection("weather"), 10, func(i int) bson.D {
				return bson.D{{Key: "at", Value: time.Now()}, {Key: "v", Value: i}}
			})

			from := head(t, e, tg)
			sink := &eventLogSink{}
			stop, _ := capture(t, e, tg, from, sink)

			// Each event type.
			if err := shop.Collection("orders").Drop(ctx); err != nil {
				t.Fatal(err)
			}
			run("admin", bson.D{{Key: "renameCollection", Value: "shop.a"}, {Key: "to", Value: "shop.b"}, {Key: "dropTarget", Value: true}})
			// Between databases: MongoDB copies, then drops the source.
			run("admin", bson.D{{Key: "renameCollection", Value: "shop.moved"}, {Key: "to", Value: "arch.moved"}})
			if err := c.Database("gone").Drop(ctx); err != nil {
				t.Fatal(err)
			}
			if err := c.Database("iot").Collection("weather").Drop(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := shop.Collection("big").DeleteMany(ctx, bson.D{}); err != nil {
				t.Fatal(err)
			}
			// Not events: ordinary deletes, $out replacing its output, and
			// TTL expiry.
			for i := range 300 {
				if _, err := shop.Collection("small").DeleteOne(ctx, bson.D{{Key: "_id", Value: i}}); err != nil {
					t.Fatal(err)
				}
			}
			// 900 deletes in all, within BurstGap of each other.
			if _, err := shop.Collection("small").DeleteMany(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$lt", Value: 900}}}}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				cur, err := shop.Collection("report").Aggregate(ctx, mongo.Pipeline{{{Key: "$out", Value: "summary"}}})
				if err != nil {
					t.Fatal(err)
				}
				_ = cur.Close(ctx)
			}
			past := time.Now().Add(-2 * time.Hour)
			fill(shop.Collection("ttl"), 3000, func(i int) bson.D {
				return bson.D{{Key: "_id", Value: i}, {Key: "at", Value: past}}
			})
			waitFor(t, "TTL expiry", 3*time.Minute, func() bool {
				n, err := shop.Collection("ttl").CountDocuments(ctx, bson.D{})
				return err == nil && n == 0
			})
			last := head(t, e, tg)
			waitFor(t, "capture to store everything", 2*time.Minute, func() bool { return sink.reached(t, last) })
			if err := stop(); err != nil {
				t.Fatalf("Capture: %v", err)
			}

			evs, stored := sink.got()
			var names []string
			for _, ev := range evs {
				names = append(names, ev.Type+" "+ev.Object)
			}
			slices.Sort(names)
			wantNames := []string{
				"bulk delete shop.big", "drop iot.weather", "drop shop.b", "drop shop.moved", "drop shop.orders",
				"dropDatabase gone", "renameCollection shop.a",
			}
			if !slices.Equal(names, wantNames) {
				t.Fatalf("events:\n  %s\nwant:\n  %s", strings.Join(names, "\n  "), strings.Join(wantNames, "\n  "))
			}
			// Each is at the entry a restore must stop before, and was
			// recorded before the segment holding it was stored.
			segs := sink.segments()
			for i, ev := range evs {
				var at engine.Position
				switch ev.Type + " " + ev.Object {
				case "drop shop.orders":
					at = firstOp(t, c, from, func(o oplogOp) bool { return o.cmd == "drop" && o.ns == "shop.$cmd" && o.arg.StringValue() == "orders" })
				case "renameCollection shop.a", "drop shop.b":
					at = firstOp(t, c, from, func(o oplogOp) bool { return o.cmd == "renameCollection" && o.arg.StringValue() == "shop.a" })
				case "dropDatabase gone":
					at = firstOp(t, c, from, func(o oplogOp) bool { return o.ns == "gone.$cmd" && (o.cmd == "drop" || o.cmd == "dropDatabase") })
				case "drop shop.moved":
					at = firstOp(t, c, from, func(o oplogOp) bool { return o.cmd == "drop" && o.ns == "shop.$cmd" && o.arg.StringValue() == "moved" })
				case "drop iot.weather":
					at = firstOp(t, c, from, func(o oplogOp) bool { return o.ns == "iot.$cmd" && o.cmd == "drop" })
				case "bulk delete shop.big":
					at = firstOp(t, c, from, func(o oplogOp) bool { return o.kind == "d" && o.ns == "shop.big" })
				}
				if ev.Position != at {
					t.Errorf("%s %s at %s, want %s", ev.Type, ev.Object, ev.Position, at)
				}
				if ev.Time.IsZero() || ev.Time.Before(time.Now().Add(-10*time.Minute)) {
					t.Errorf("%s %s at time %v", ev.Type, ev.Object, ev.Time)
				}
				pos, _ := ParsePosition(ev.Position)
				for n, seg := range segs[:stored[i]] {
					if last, _ := ParsePosition(seg.Last); !last.Before(pos) {
						t.Errorf("%s %s was recorded after segment %d, which holds it, was stored", ev.Type, ev.Object, n)
					}
				}
				_ = oplogAt(t, c, ev.Position)
			}
			t.Logf("events: %s", strings.Join(names, ", "))
		})
	}
}
