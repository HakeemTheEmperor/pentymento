// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

// TestCheckStream: verify L1 accepts a whole archive and refuses a cut
// one, or a stream a MongoDB snapshot does not have.
func TestCheckStream(t *testing.T) {
	e := &Engine{}
	full := sampleArchive()
	if err := e.CheckStream(ArchiveName, bytes.NewReader(full)); err != nil {
		t.Errorf("a whole archive: %v", err)
	}
	if err := e.CheckStream(ArchiveName, bytes.NewReader(full[:len(full)/2])); err == nil {
		t.Error("half an archive was accepted")
	}
	if err := e.CheckStream("base.tar", bytes.NewReader(full)); err == nil || !strings.Contains(err.Error(), "not a stream") {
		t.Errorf("another stream: %v", err)
	}
}

// oplogLogs is a LogSource over oplog batches in memory, in order.
type oplogLogs struct {
	names []string
	data  map[string][]byte
}

func (l *oplogLogs) Names(context.Context, engine.Position, engine.Position) ([]string, error) {
	return l.names, nil
}

func (l *oplogLogs) Segment(_ context.Context, name string) ([]byte, error) { return l.data[name], nil }

func oplogBatch(t *testing.T, secs ...uint32) []byte {
	t.Helper()
	var b []byte
	for _, s := range secs {
		raw, err := bson.Marshal(bson.D{{Key: "ts", Value: bson.Timestamp{T: s, I: 1}}, {Key: "wall", Value: bson.NewDateTimeFromTime(time.Unix(int64(s), 5e6))}, {Key: "op", Value: "n"}})
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, raw...)
	}
	return b
}

// TestLogEnd: replaying all the stored oplog reaches its last entry, or
// the snapshot's end when nothing follows it.
func TestLogEnd(t *testing.T) {
	e := &Engine{}
	b := engine.BaseBackup{End: "1800000105:1"}
	logs := &oplogLogs{names: []string{"a", "b"}, data: map[string][]byte{
		"a": oplogBatch(t, 1800000100, 1800000110), "b": oplogBatch(t, 1800000111, 1800000150)}}
	got, err := e.LogEnd(context.Background(), logs, b)
	if err != nil || got.Position != "1800000150:1" || !got.Time.Equal(time.Unix(1800000150, 5e6).UTC()) {
		t.Errorf("LogEnd = %+v, %v", got, err)
	}
	// Nothing after the snapshot's end.
	logs.names = []string{"a"}
	b.End = "1800000110:1"
	if got, err := e.LogEnd(context.Background(), logs, b); err != nil || got.Position != "1800000110:1" || !got.Time.IsZero() {
		t.Errorf("nothing after the end: %+v, %v", got, err)
	}
	logs.data["a"] = []byte{1, 2, 3}
	if _, err := e.LogEnd(context.Background(), logs, b); err == nil {
		t.Error("a broken batch was accepted")
	}
}
