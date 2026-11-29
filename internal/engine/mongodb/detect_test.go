// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

// eventSink records events.
type eventSink struct {
	mu  sync.Mutex
	evs []engine.Event
}

func (*eventSink) Segment(context.Context, engine.Segment) error { return nil }

func (s *eventSink) Event(_ context.Context, e engine.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evs = append(s.evs, e)
	return nil
}

func (s *eventSink) take() []engine.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.evs
	s.evs = nil
	return out
}

// oplogFeed builds oplog entries one second apart unless told otherwise.
type oplogFeed struct {
	t    *testing.T
	d    *detector
	sec  uint32
	inc  uint32
	wall time.Time
}

func newFeed(t *testing.T, expires func(context.Context, string, string) (bool, error)) (*oplogFeed, *eventSink, *bytes.Buffer) {
	sink := &eventSink{}
	var log bytes.Buffer
	d := newDetector("prod-mg", sink, slog.New(slog.NewTextHandler(&log, nil)), expires)
	return &oplogFeed{t: t, d: d, sec: 1700000000, wall: time.Unix(1700000000, 0).UTC()}, sink, &log
}

// next advances the clock by gap and returns the entry's timestamp.
func (f *oplogFeed) next(gap time.Duration) bson.Timestamp {
	f.wall = f.wall.Add(gap)
	sec := uint32(f.wall.Unix()) // #nosec G115 -- test times fit
	if sec == f.sec {
		f.inc++
	} else {
		f.sec, f.inc = sec, 1
	}
	return bson.Timestamp{T: f.sec, I: f.inc}
}

// feed sends one entry, its fields after ts and wall, and returns its
// position.
func (f *oplogFeed) feed(gap time.Duration, fields bson.D) engine.Position {
	f.t.Helper()
	ts := f.next(gap)
	raw, err := bson.Marshal(append(bson.D{{Key: "ts", Value: ts}, {Key: "wall", Value: bson.NewDateTimeFromTime(f.wall)}}, fields...))
	if err != nil {
		f.t.Fatal(err)
	}
	f.d.entry(context.Background(), raw)
	return Position(ts)
}

func cmd(db string, o bson.D) bson.D {
	return bson.D{{Key: "op", Value: "c"}, {Key: "ns", Value: db + ".$cmd"}, {Key: "o", Value: o}}
}

func del(ns string, id int) bson.D {
	return bson.D{{Key: "op", Value: "d"}, {Key: "ns", Value: ns}, {Key: "o", Value: bson.D{{Key: "_id", Value: id}}}}
}

func ins(ns string, id int) bson.D {
	return bson.D{{Key: "op", Value: "i"}, {Key: "ns", Value: ns}, {Key: "o", Value: bson.D{{Key: "_id", Value: id}}}}
}

func applyOps(ops ...bson.D) bson.D {
	a := bson.A{}
	for _, o := range ops {
		a = append(a, o)
	}
	return cmd("admin", bson.D{{Key: "applyOps", Value: a}})
}

func noop() bson.D {
	return bson.D{{Key: "op", Value: "n"}, {Key: "ns", Value: ""}, {Key: "o", Value: bson.D{{Key: "msg", Value: "periodic noop"}}}}
}

func want(t *testing.T, got []engine.Event, want ...engine.Event) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("events = %+v, want %+v", got, want)
	}
	for i := range want {
		g := got[i]
		if g.Type != want[i].Type || g.Object != want[i].Object || g.Position != want[i].Position {
			t.Errorf("event %d = %s %s at %s, want %s %s at %s", i, g.Type, g.Object, g.Position, want[i].Type, want[i].Object, want[i].Position)
		}
		if g.Time.IsZero() {
			t.Errorf("event %d has no time", i)
		}
	}
}

func ev(typ, object string, at engine.Position) engine.Event {
	return engine.Event{Type: typ, Object: object, Position: at}
}

// TestDetectDrops covers collection and database drops (PRD 7.4): a
// drop is held until something else happens in its database or a batch
// is stored, so a dropDatabase is one event, at its first collection
// drop.
func TestDetectDrops(t *testing.T) {
	ctx := context.Background()
	t.Run("drop", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		at := f.feed(time.Second, cmd("shop", bson.D{{Key: "drop", Value: "orders"}}))
		want(t, sink.take()) // held
		f.feed(time.Second, noop())
		want(t, sink.take()) // another database's entry does not end the run
		f.d.flush(ctx)
		want(t, sink.take(), ev(EventDrop, "shop.orders", at))
		f.d.flush(ctx)
		want(t, sink.take())
	})
	t.Run("anything else in the database ends the run", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		a := f.feed(time.Second, cmd("shop", bson.D{{Key: "drop", Value: "orders"}}))
		b := f.feed(0, cmd("shop", bson.D{{Key: "drop", Value: "carts"}}))
		f.feed(0, ins("shop.users", 1))
		want(t, sink.take(), ev(EventDrop, "shop.orders", a), ev(EventDrop, "shop.carts", b))
		// The run ended: a dropDatabase now starts at its own entry.
		c := f.feed(time.Second, cmd("shop", bson.D{{Key: "dropDatabase", Value: 1}}))
		want(t, sink.take(), ev(EventDropDatabase, "shop", c))
	})
	t.Run("dropDatabase", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		f.feed(time.Second, ins("shop.orders", 1))
		first := f.feed(time.Second, cmd("shop", bson.D{{Key: "drop", Value: "orders"}}))
		f.feed(0, cmd("other", bson.D{{Key: "drop", Value: "x"}})) // another database, held on its own
		f.feed(0, cmd("shop", bson.D{{Key: "drop", Value: "carts"}}))
		f.feed(0, cmd("shop", bson.D{{Key: "drop", Value: "system.views"}}))
		f.feed(0, cmd("shop", bson.D{{Key: "dropDatabase", Value: 1}}))
		want(t, sink.take(), ev(EventDropDatabase, "shop", first))
		f.d.flush(ctx)
		if got := sink.take(); len(got) != 1 || got[0].Object != "other.x" {
			t.Errorf("after the flush: %+v", got)
		}
	})
	t.Run("dropDatabase after a stored batch", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		first := f.feed(time.Second, cmd("shop", bson.D{{Key: "drop", Value: "orders"}}))
		f.d.flush(ctx) // a batch is stored between the drops
		want(t, sink.take(), ev(EventDrop, "shop.orders", first))
		f.feed(0, cmd("shop", bson.D{{Key: "drop", Value: "carts"}}))
		f.feed(0, cmd("shop", bson.D{{Key: "dropDatabase", Value: 1}}))
		want(t, sink.take(), ev(EventDropDatabase, "shop", first))
	})
	t.Run("an empty database", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		at := f.feed(time.Second, cmd("shop", bson.D{{Key: "dropDatabase", Value: 1}}))
		want(t, sink.take(), ev(EventDropDatabase, "shop", at))
	})
	t.Run("not reported", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		for _, d := range []struct{ db, coll string }{
			{"shop", "system.views"}, {"shop", "system.profile"}, {"shop", "tmp.agg_out.1f2e"}, {"shop", "tmp.mr.orders_1"},
			{"local", "oplog.rs"}, {"config", "system.sessions"}, {"config", "cache.chunks"},
		} {
			f.feed(time.Second, cmd(d.db, bson.D{{Key: "drop", Value: d.coll}}))
		}
		f.feed(time.Second, cmd("local", bson.D{{Key: "dropDatabase", Value: 1}}))
		f.feed(time.Second, cmd("config", bson.D{{Key: "dropDatabase", Value: 1}}))
		f.d.flush(ctx)
		want(t, sink.take())
	})
	t.Run("time-series", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		at := f.feed(time.Second, cmd("iot", bson.D{{Key: "drop", Value: "system.buckets.weather"}}))
		f.feed(0, del("iot.system.views", 1)) // the view, in the views catalog
		f.feed(0, cmd("iot", bson.D{{Key: "drop", Value: "weather"}}))
		f.d.flush(ctx)
		want(t, sink.take(), ev(EventDrop, "iot.weather", at))
	})
	t.Run("inside applyOps", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		at := f.feed(time.Second, applyOps(cmd("shop", bson.D{{Key: "drop", Value: "orders"}})))
		f.d.flush(ctx)
		want(t, sink.take(), ev(EventDrop, "shop.orders", at))
	})
}

// TestDetectRenames covers renameCollection: the source is reported, and
// a collection renamed over is reported dropped; $out and mapReduce
// replacing their output are not.
func TestDetectRenames(t *testing.T) {
	rename := func(from, to string, dropTarget any) bson.D {
		o := bson.D{{Key: "renameCollection", Value: from}, {Key: "to", Value: to}, {Key: "stayTemp", Value: false}}
		if dropTarget != nil {
			o = append(o, bson.E{Key: "dropTarget", Value: dropTarget})
		}
		return cmd(strings.Split(from, ".")[0], o)
	}
	uuid := bson.Binary{Subtype: 4, Data: make([]byte, 16)}
	f, sink, _ := newFeed(t, nil)
	a := f.feed(time.Second, rename("shop.orders", "shop.orders_old", nil))
	want(t, sink.take(), ev(EventRename, "shop.orders", a))
	b := f.feed(time.Second, rename("shop.carts", "shop.orders", uuid))
	want(t, sink.take(), ev(EventRename, "shop.carts", b), ev(EventDrop, "shop.orders", b))
	c := f.feed(time.Second, rename("shop.a", "shop.b", false))
	want(t, sink.take(), ev(EventRename, "shop.a", c))
	d := f.feed(time.Second, rename("shop.a", "shop.b", true))
	want(t, sink.take(), ev(EventRename, "shop.a", d), ev(EventDrop, "shop.b", d))
	// $out and mapReduce.
	f.feed(time.Second, rename("shop.tmp.agg_out.4b1c", "shop.report", uuid))
	f.feed(time.Second, rename("shop.tmp.mr.orders_7", "shop.totals", uuid))
	want(t, sink.take())
	// Between databases: the copy is renamed over the target, which is
	// reported dropped, and the source is dropped.
	e := f.feed(time.Second, rename("arch.tmpX1y2Z.renameCollection", "arch.orders", uuid))
	g := f.feed(0, cmd("shop", bson.D{{Key: "drop", Value: "orders"}}))
	f.d.flush(context.Background())
	want(t, sink.take(), ev(EventDrop, "arch.orders", e), ev(EventDrop, "shop.orders", g))
}

// TestDetectBulkDeletes covers bursts of deletes (PRD 7.4): BurstDeletes
// deletes on one collection within BurstGap of each other are one event
// at the first; ordinary deletes are not.
func TestDetectBulkDeletes(t *testing.T) {
	t.Run("one below the threshold", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		for i := range BurstDeletes - 1 {
			f.feed(time.Millisecond, del("shop.orders", i))
		}
		want(t, sink.take())
	})
	t.Run("a burst", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		f.feed(time.Second, ins("shop.orders", 0))
		first := f.feed(time.Second, del("shop.orders", 0))
		for i := 1; i < 5*BurstDeletes; i++ {
			f.feed(time.Millisecond, del("shop.orders", i))
			if i == BurstDeletes-2 {
				want(t, sink.take())
			}
		}
		want(t, sink.take(), ev(EventBulkDelete, "shop.orders", first))
		// A pause longer than BurstGap starts a new burst.
		second := f.feed(BurstGap+time.Second, del("shop.orders", 0))
		for i := 1; i < BurstDeletes; i++ {
			f.feed(time.Millisecond, del("shop.orders", i))
		}
		want(t, sink.take(), ev(EventBulkDelete, "shop.orders", second))
	})
	t.Run("a pause of exactly BurstGap continues it", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		first := f.feed(time.Second, del("shop.orders", 0))
		for i := 1; i < BurstDeletes; i++ {
			f.feed(BurstGap, del("shop.orders", i))
		}
		want(t, sink.take(), ev(EventBulkDelete, "shop.orders", first))
	})
	t.Run("ordinary deletes", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		// Steady deletes, more than BurstGap apart.
		for i := range 2 * BurstDeletes {
			f.feed(BurstGap+time.Millisecond, del("shop.sessions", i))
		}
		// Many deletes, spread over many collections.
		for i := range 3 * BurstDeletes {
			f.feed(time.Millisecond, del(fmt.Sprintf("shop.c%d", i%4), i))
		}
		// The server's own collections.
		for i := range 2 * BurstDeletes {
			f.feed(time.Millisecond, del("config.system.sessions", i))
			f.feed(0, del("shop.system.views", i))
			f.feed(0, del("local.replset.oplogTruncateAfterPoint", i))
		}
		want(t, sink.take())
		if n := len(f.d.bursts); n > 8 {
			t.Errorf("%d bursts remembered after the deletes ended", n)
		}
	})
	t.Run("batched deleteMany and transactions", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		var first engine.Position
		for b := range BurstDeletes / 100 {
			ops := make([]bson.D, 100)
			for i := range ops {
				ops[i] = del("shop.orders", b*100+i)
			}
			at := f.feed(5*time.Millisecond, applyOps(ops...))
			if b == 0 {
				first = at
			}
		}
		want(t, sink.take(), ev(EventBulkDelete, "shop.orders", first))
	})
	t.Run("time-series", func(t *testing.T) {
		f, sink, _ := newFeed(t, nil)
		first := f.feed(time.Second, del("iot.system.buckets.weather", 0))
		for i := 1; i < BurstDeletes; i++ {
			f.feed(time.Millisecond, del("iot.system.buckets.weather", i))
		}
		want(t, sink.take(), ev(EventBulkDelete, "iot.weather", first))
	})
}

// TestDetectTTL covers collections that expire documents themselves:
// their bursts are not reported, and when that cannot be told, they are.
func TestDetectTTL(t *testing.T) {
	burst := func(f *oplogFeed, ns string) engine.Position {
		first := f.feed(time.Second, del(ns, 0))
		for i := 1; i < BurstDeletes+10; i++ {
			f.feed(time.Millisecond, del(ns, i))
		}
		return first
	}
	var asked []string
	f, sink, log := newFeed(t, func(_ context.Context, db, coll string) (bool, error) {
		asked = append(asked, db+"."+coll)
		switch coll {
		case "sessions", "system.buckets.metrics":
			return true, nil
		case "broken":
			return false, errors.New("not authorized on shop to execute command { listIndexes: \"broken\" }")
		}
		return false, nil
	})
	burst(f, "shop.sessions")
	burst(f, "iot.system.buckets.metrics")
	want(t, sink.take())
	at := burst(f, "shop.orders")
	want(t, sink.take(), ev(EventBulkDelete, "shop.orders", at))
	at = burst(f, "shop.broken")
	want(t, sink.take(), ev(EventBulkDelete, "shop.broken", at))
	if !strings.Contains(log.String(), "cannot tell whether a collection expires documents itself") {
		t.Errorf("no warning for the failed check:\n%s", log)
	}
	// Asked once per burst, when it reaches the threshold.
	if strings.Join(asked, " ") != "shop.sessions iot.system.buckets.metrics shop.orders shop.broken" {
		t.Errorf("asked about %v", asked)
	}
}

// TestDetectUnreadable checks that an entry detection cannot read is
// logged and skipped.
func TestDetectUnreadable(t *testing.T) {
	f, sink, log := newFeed(t, nil)
	f.d.entry(context.Background(), bson.Raw{1, 2, 3})
	nested := del("shop.orders", 1)
	for range maxApplyOpsDepth + 1 {
		nested = applyOps(nested)
	}
	f.feed(time.Second, nested)
	f.feed(time.Second, cmd("admin", bson.D{{Key: "applyOps", Value: "not an array"}}))
	want(t, sink.take())
	if n := strings.Count(log.String(), "cannot read an oplog entry for event detection"); n != 3 {
		t.Errorf("%d warnings, want 3:\n%s", n, log)
	}
	// Detection carries on.
	f.feed(time.Second, cmd("shop", bson.D{{Key: "dropDatabase", Value: 1}}))
	if len(sink.take()) != 1 {
		t.Error("detection stopped after an unreadable entry")
	}
}

// FuzzParseEntry feeds the oplog parser and the detector arbitrary
// entries: they must not panic, and the detector's memory stays bounded.
func FuzzParseEntry(f *testing.F) {
	for _, d := range []bson.D{
		del("shop.orders", 1), ins("shop.orders", 1), noop(),
		cmd("shop", bson.D{{Key: "drop", Value: "orders"}}),
		cmd("shop", bson.D{{Key: "dropDatabase", Value: 1}}),
		cmd("shop", bson.D{{Key: "renameCollection", Value: "shop.a"}, {Key: "to", Value: "shop.b"}, {Key: "dropTarget", Value: true}}),
		applyOps(del("shop.orders", 1), applyOps(cmd("shop", bson.D{{Key: "drop", Value: "x"}}))),
	} {
		raw, err := bson.Marshal(append(bson.D{{Key: "ts", Value: bson.Timestamp{T: 1, I: 1}}, {Key: "wall", Value: bson.DateTime(1000)}}, d...))
		if err != nil {
			f.Fatal(err)
		}
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if e, err := parseEntry(data); err == nil && e == nil {
			t.Fatal("parseEntry returned neither an entry nor an error")
		}
		d := newDetector("fuzz", &eventSink{}, slog.New(slog.DiscardHandler), nil)
		d.entry(context.Background(), data)
		d.flush(context.Background())
	})
}
