// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"archive/tar"
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres/walrec"
)

func tarOf(t *testing.T, files ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		data := strings.Repeat(f, 300)
		if err := tw.WriteHeader(&tar.Header{Name: f, Mode: 0o600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestCheckStream: verify L1 accepts a complete base backup's streams and
// refuses cut, incomplete or malformed ones.
func TestCheckStream(t *testing.T) {
	e := &Engine{}
	base := tarOf(t, "backup_label", "PG_VERSION", "base/5/1259", "global/pg_control")
	manifest := `{"PostgreSQL-Backup-Manifest-Version": 2, "Files": [{"Path": "PG_VERSION", "Size": 3}], "Manifest-Checksum": "x"}`
	for _, ok := range []struct{ name, data string }{
		{BaseArchive, string(base)},
		{"16384.tar", string(tarOf(t, "PG_17_202406281/5/16385"))},
		{ManifestArchive, manifest},
	} {
		if err := e.CheckStream(ok.name, strings.NewReader(ok.data)); err != nil {
			t.Errorf("%s: %v", ok.name, err)
		}
	}
	for _, bad := range []struct{ name, data, want string }{
		{BaseArchive, string(base[:len(base)/2]), "does not read"},
		{BaseArchive, string(tarOf(t, "backup_label", "PG_VERSION", "base/5/1259")), "lacks global/pg_control"},
		{BaseArchive, "not a tar archive at all, but long enough to be read as a header block" + strings.Repeat("!", 600), "does not read"},
		{ManifestArchive, manifest[:40], "not JSON"},
		{ManifestArchive, `{"Files": []}`, "no version"},
		{ManifestArchive, manifest + `{}`, "more after its end"},
		{"pg_wal.tar", string(base), "not a stream"},
	} {
		err := e.CheckStream(bad.name, strings.NewReader(bad.data))
		if err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s (%.20q): %v, want %q", bad.name, bad.data, err, bad.want)
		}
	}
}

// walLogs is a LogSource over files in memory, in order.
type walLogs struct {
	names []string
	data  map[string][]byte
}

func (l *walLogs) Names(context.Context, engine.Position, engine.Position) ([]string, error) {
	return l.names, nil
}

func (l *walLogs) Segment(_ context.Context, name string) ([]byte, error) { return l.data[name], nil }

// TestLogEnd: the end of the stored WAL is its last complete record's
// end, 8-byte aligned, and the time of its last transaction replayed
// from the snapshot's start on.
func TestLogEnd(t *testing.T) {
	t1 := time.Date(2026, 11, 29, 14, 0, 0, 123456000, time.UTC)
	t2 := t1.Add(time.Minute)
	heap := rec(10, 0x00, 77, []byte{1, 2, 3}) // a record that is no transaction's end
	recs := [][]byte{commitRec(10, t1, nil), commitRec(11, t2, nil), heap}
	page := pageAt(t, detSeg, 0xD116, recs...)
	name := "000000010000000000000001" // the segment at detSeg
	logs := &walLogs{names: []string{"00000002.history", name + ".partial"}, data: map[string][]byte{name + ".partial": page}}
	b := engine.BaseBackup{Start: engine.Position(lsnText(detSeg)), WALSegmentSize: detSeg}
	got, err := (&Engine{}).LogEnd(context.Background(), logs, b)
	end := uint64(detSeg + len(page))
	want := lsnText((end + 7) &^ 7)
	if err != nil || string(got.Position) != want || !got.Time.Equal(t2) {
		t.Fatalf("LogEnd = %+v, %v; want %s at %s", got, err, want, t2)
	}
	if end%8 == 0 {
		t.Fatal("the test needs a last record that does not end 8-byte aligned")
	}
	// A transaction that ended before the snapshot's start is not
	// replayed, so its time is not the one to expect.
	second := uint64(detSeg) + uint64(bytes.Index(page, recs[1])) // #nosec G115 -- an offset in the page
	b.Start = engine.Position(lsnText(second + 1))
	if got, err := (&Engine{}).LogEnd(context.Background(), logs, b); err != nil || !got.Time.IsZero() || string(got.Position) != want {
		t.Errorf("from after the commits: %+v, %v", got, err)
	}
	// After a WAL switch, replay goes on at the next segment.
	b.Start = engine.Position(lsnText(detSeg))
	logs.data[name+".partial"] = pageAt(t, detSeg, 0xD116, append(recs[:2:2], rec(walrec.RmgrXLOG, 0x40, 0, nil))...)
	if got, err := (&Engine{}).LogEnd(context.Background(), logs, b); err != nil || string(got.Position) != lsnText(2*detSeg) || !got.Time.Equal(t2) {
		t.Errorf("after a switch: %+v, %v; want %s", got, err, lsnText(2*detSeg))
	}
	// No complete record: nothing to expect.
	logs.data[name+".partial"] = page[:60]
	if _, err := (&Engine{}).LogEnd(context.Background(), logs, b); err == nil || !strings.Contains(err.Error(), "no complete WAL record") {
		t.Errorf("a cut segment: %v", err)
	}
	logs.names = []string{"00000002.history"}
	if _, err := (&Engine{}).LogEnd(context.Background(), logs, b); err == nil {
		t.Error("no WAL at all was accepted")
	}
}
