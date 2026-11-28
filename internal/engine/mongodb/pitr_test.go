// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// The snapshot in these tests ends at 1732600005:1, written at base.
var base = time.Unix(1732600005, 0).UTC()

// walled is an oplog entry written ms milliseconds after base, at
// timestamp ts; a negative ms leaves out the wall time.
func walled(t *testing.T, ts bson.Timestamp, ms int) []byte {
	t.Helper()
	d := bson.D{{Key: "ts", Value: ts}, {Key: "op", Value: "i"}, {Key: "ns", Value: "app.orders"}, {Key: "o", Value: bson.D{{Key: "_id", Value: int64(ts.I)}}}}
	if ms >= 0 {
		d = append(d, bson.E{Key: "wall", Value: bson.NewDateTimeFromTime(base.Add(time.Duration(ms) * time.Millisecond))})
	}
	raw, err := bson.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// memLogs serves oplog batches by name, in order.
type memLogs struct {
	names []string
	data  map[string][]byte
	read  []string
}

func (l *memLogs) Names(context.Context, engine.Position, engine.Position) ([]string, error) {
	return l.names, nil
}

func (l *memLogs) Segment(_ context.Context, name string) ([]byte, error) {
	l.read = append(l.read, name)
	d, ok := l.data[name]
	if !ok {
		return nil, errors.New("no batch " + name)
	}
	return d, nil
}

// pitrLogs: batch a repeats the snapshot's last entry and holds two more,
// in the same second; batch b overlaps a by one entry, then holds an entry
// with no wall time and two in a later second; batch c is later still.
func pitrLogs(t *testing.T) (*memLogs, [][]byte) {
	e := [][]byte{
		walled(t, bson.Timestamp{T: 1732600005, I: 1}, 0),   // 0: in the snapshot
		walled(t, bson.Timestamp{T: 1732600005, I: 2}, 200), // 1
		walled(t, bson.Timestamp{T: 1732600005, I: 3}, 800), // 2
		walled(t, bson.Timestamp{T: 1732600006, I: 1}, -1),  // 3: no wall time, so 1732600006 s
		walled(t, bson.Timestamp{T: 1732600009, I: 1}, 4000),
		walled(t, bson.Timestamp{T: 1732600009, I: 2}, 4001), // 5
		walled(t, bson.Timestamp{T: 1732600020, I: 1}, 15000),
	}
	cat := func(es ...[]byte) []byte { return bytes.Join(es, nil) }
	return &memLogs{names: []string{"a", "b", "c"}, data: map[string][]byte{
		"a": cat(e[0], e[1], e[2]),
		"b": cat(e[2], e[3], e[4], e[5]),
		"c": cat(e[6]),
	}}, e
}

func TestRestoreToPoint(t *testing.T) {
	canary := secrets.New([]byte("side-pw"))
	cat := func(es ...[]byte) []byte { return bytes.Join(es, nil) }
	for _, tt := range []struct {
		name  string
		point engine.Point
		// want are the indexes of the entries replayed; limit is
		// --oplogLimit; read is how many batches were read.
		want  []int
		limit string
		read  int
	}{
		{"a time between entries of one second", engine.Point{Time: base.Add(500 * time.Millisecond)}, []int{1}, "1732600005:3", 1},
		{"a time exactly at an entry stops before it", engine.Point{Time: base.Add(800 * time.Millisecond)}, []int{1}, "1732600005:3", 1},
		{"an entry with no wall time counts from its second", engine.Point{Time: base.Add(time.Second)}, []int{1, 2}, "1732600006:1", 2},
		{"a time after it", engine.Point{Time: base.Add(1001 * time.Millisecond)}, []int{1, 2, 3}, "1732600009:1", 2},
		{"a position", engine.Point{Before: "1732600009:2"}, []int{1, 2, 3, 4}, "1732600009:2", 2},
		{"a point after every stored entry", engine.Point{Time: base.Add(time.Hour)}, []int{1, 2, 3, 4, 5, 6}, "1732600020:2", 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, log := fakeEngine(t, "restore", nil)
			logs, es := pitrLogs(t)
			side := &sideInst{conn: instance.Conn{Host: "127.0.0.1", Port: 27999, User: "pentym", Password: canary}}
			start := func(context.Context, string, string) (instance.Instance, error) { return side, nil }
			work := t.TempDir()
			_, reached, err := e.Restore(context.Background(), engine.RestoreRequest{
				Archives: oneArchive{sampleArchive()},
				Backup:   engine.BaseBackup{EngineVersion: "8.0.4", Start: "1732600000:1", End: "1732600005:1"},
				Logs:     logs, Point: tt.point, DataDir: "/work/restore-1", WorkDir: work,
			}, start)
			if err != nil {
				t.Fatal(err)
			}
			rec := readRecord(t, log+".replay")
			var want [][]byte
			for _, i := range tt.want {
				want = append(want, es[i])
			}
			if !bytes.Equal(rec.Oplog, cat(want...)) {
				t.Errorf("replayed %d bytes, want entries %v", len(rec.Oplog), tt.want)
			}
			if !slices.Contains(rec.Args, "--oplogReplay") || !slices.Contains(rec.Args, "--oplogLimit="+tt.limit) || !slices.Contains(rec.Args, "--stopOnError") {
				t.Errorf("args = %q", rec.Args)
			}
			if len(logs.read) != tt.read {
				t.Errorf("read batches %v, want %d", logs.read, tt.read)
			}
			sec, inc, _ := bson.Raw(want[len(want)-1]).Lookup("ts").TimestampOK()
			wantPos := Position(bson.Timestamp{T: sec, I: inc})
			if reached.Position != wantPos || reached.Time.IsZero() {
				t.Errorf("reached %+v, want %s", reached, wantPos)
			}
			if entries, _ := os.ReadDir(work); len(entries) != 0 {
				t.Errorf("the staged oplog was left: %v", entries)
			}
			if rec := readRecord(t, log); !bytes.Equal(rec.Stdin, sampleArchive()) || !slices.Contains(rec.Args, "--archive") {
				t.Errorf("the snapshot was not restored first: %q", rec.Args)
			}
		})
	}
}

// TestRestoreToPointNothingToReplay: a point just after the snapshot
// replays nothing and reports the snapshot's end.
func TestRestoreToPointNothingToReplay(t *testing.T) {
	e, log := fakeEngine(t, "restore", nil)
	logs, _ := pitrLogs(t)
	side := &sideInst{conn: instance.Conn{Host: "127.0.0.1", Port: 27999, User: "pentym", Password: secrets.New([]byte("pw"))}}
	start := func(context.Context, string, string) (instance.Instance, error) { return side, nil }
	_, reached, err := e.Restore(context.Background(), engine.RestoreRequest{
		Archives: oneArchive{sampleArchive()},
		Backup:   engine.BaseBackup{EngineVersion: "8.0.4", Start: "1732600000:1", End: "1732600005:1"},
		Logs:     logs, Point: engine.Point{Time: base.Add(100 * time.Millisecond)}, WorkDir: t.TempDir(),
	}, start)
	if err != nil {
		t.Fatal(err)
	}
	if reached.Position != "1732600005:1" || !reached.Time.IsZero() {
		t.Errorf("reached %+v", reached)
	}
	if _, err := os.Stat(log + ".replay"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("mongorestore replayed an empty oplog: %v", err)
	}
}

func TestRestoreToPointRefusals(t *testing.T) {
	e, _ := fakeEngine(t, "restore", nil)
	side := &sideInst{conn: instance.Conn{Host: "127.0.0.1", Port: 27999, User: "pentym", Password: secrets.New([]byte("pw"))}}
	started := false
	start := func(context.Context, string, string) (instance.Instance, error) { started = true; return side, nil }
	logs, _ := pitrLogs(t)
	req := engine.RestoreRequest{
		Archives: oneArchive{sampleArchive()},
		Backup:   engine.BaseBackup{EngineVersion: "8.0.4", Start: "1732600000:1", End: "1732600005:1"},
		Logs:     logs, Point: engine.Point{XID: "8812"}, WorkDir: t.TempDir(),
	}
	var me *msg.Error
	if _, _, err := e.Restore(context.Background(), req, start); !errors.As(err, &me) || me.Code != msg.ExitUsage || started {
		t.Errorf("a transaction ID = %v (started %v)", err, started)
	}
	req.Point = engine.Point{Before: "seven"}
	if _, _, err := e.Restore(context.Background(), req, start); err == nil || started {
		t.Errorf("an unreadable position = %v (started %v)", err, started)
	}
	// A damaged batch fails the restore and stops the instance.
	logs.data["a"] = logs.data["a"][:len(logs.data["a"])-3]
	req.Point = engine.Point{Time: base.Add(time.Hour)}
	if _, _, err := e.Restore(context.Background(), req, start); err == nil || !strings.Contains(err.Error(), "oplog batch a") || !side.stopped.Load() {
		t.Errorf("a damaged batch = %v (stopped %v)", err, side.stopped.Load())
	}
}

func TestSplitBatch(t *testing.T) {
	one := walled(t, bson.Timestamp{T: 7, I: 1}, 0)
	two := walled(t, bson.Timestamp{T: 7, I: 2}, -1)
	es, err := splitBatch(append(append([]byte(nil), one...), two...))
	if err != nil || len(es) != 2 || es[0].ts != (bson.Timestamp{T: 7, I: 1}) || !es[0].wall.Equal(base) || !es[1].wall.Equal(time.Unix(7, 0)) {
		t.Fatalf("split = %+v, %v", es, err)
	}
	if es, err := splitBatch(nil); err != nil || len(es) != 0 {
		t.Errorf("an empty batch = %v, %v", es, err)
	}
	noTS, _ := bson.Marshal(bson.D{{Key: "op", Value: "n"}})
	for name, bad := range map[string][]byte{
		"cut short":       one[:len(one)-1],
		"a short tail":    append(append([]byte(nil), one...), 1, 2),
		"a bad length":    {3, 0, 0, 0, 0},
		"no timestamp":    noTS,
		"not BSON inside": {8, 0, 0, 0, 0x99, 'x', 0, 0}, // no such element type
	} {
		if _, err := splitBatch(bad); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestNext(t *testing.T) {
	if n := next(bson.Timestamp{T: 5, I: 9}); n != (bson.Timestamp{T: 5, I: 10}) {
		t.Errorf("next = %v", n)
	}
	if n := next(bson.Timestamp{T: 5, I: 1<<32 - 1}); n != (bson.Timestamp{T: 6}) {
		t.Errorf("next at the increment's end = %v", n)
	}
}
