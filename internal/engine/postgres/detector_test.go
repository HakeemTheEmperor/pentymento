// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pglogrepl"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres/walrec"
)

const detSeg = 16 << 20

var pgEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// onePage is WAL from a segment's start: one page with a long header,
// then the records given, 8-byte aligned. It holds whole records only.
func onePage(t *testing.T, magic uint16, recs ...[]byte) []byte {
	t.Helper()
	return pageAt(t, 0, magic, recs...)
}

// pageAt is onePage for the segment starting at addr.
func pageAt(t *testing.T, addr uint64, magic uint16, recs ...[]byte) []byte {
	t.Helper()
	b := make([]byte, 40)
	binary.LittleEndian.PutUint16(b[0:], magic)
	binary.LittleEndian.PutUint16(b[2:], 0x0002) // long header
	binary.LittleEndian.PutUint32(b[4:], 1)
	binary.LittleEndian.PutUint64(b[8:], addr)
	binary.LittleEndian.PutUint32(b[32:], detSeg)
	binary.LittleEndian.PutUint32(b[36:], walrec.BlockSize)
	for _, r := range recs {
		for len(b)%8 != 0 {
			b = append(b, 0)
		}
		b = append(b, r...)
	}
	if len(b) > walrec.BlockSize {
		t.Fatal("the records do not fit on one page")
	}
	return b
}

// rec encodes a record holding only main data.
func rec(rmgr, info uint8, xid uint32, main []byte) []byte {
	body := []byte{255, byte(len(main))} // #nosec G115 -- small test data
	body = append(body, main...)
	r := make([]byte, 24, 24+len(body))
	binary.LittleEndian.PutUint32(r[0:], uint32(24+len(body))) // #nosec G115 -- small test data
	binary.LittleEndian.PutUint32(r[4:], xid)
	r[16], r[17] = info, rmgr
	r = append(r, body...)
	tab := crc32.MakeTable(crc32.Castagnoli)
	crc := crc32.Update(crc32.Update(0, tab, r[24:]), tab, r[:20])
	binary.LittleEndian.PutUint32(r[20:], crc)
	return r
}

// commitRec encodes a commit in database appDB (Postgres 16 layout).
func commitRec(xid uint32, at time.Time, dropped []walrec.Locator, oids ...uint32) []byte {
	m := binary.LittleEndian.AppendUint64(nil, uint64(at.Sub(pgEpoch).Microseconds())) // #nosec G115 -- after 2000
	xinfo := uint32(1)                                                                 // dbinfo
	if len(dropped) > 0 {
		xinfo |= 1 << 2
	}
	if len(oids) > 0 {
		xinfo |= 1 << 8
	}
	m = binary.LittleEndian.AppendUint32(m, xinfo)
	m = binary.LittleEndian.AppendUint32(m, appDB)
	m = binary.LittleEndian.AppendUint32(m, pgDefault)
	if len(dropped) > 0 {
		m = binary.LittleEndian.AppendUint32(m, uint32(len(dropped))) // #nosec G115 -- small test data
		for _, l := range dropped {
			m = binary.LittleEndian.AppendUint32(m, l.Tablespace)
			m = binary.LittleEndian.AppendUint32(m, l.Database)
			m = binary.LittleEndian.AppendUint32(m, l.RelNumber)
		}
	}
	if len(oids) > 0 {
		m = binary.LittleEndian.AppendUint32(m, uint32(len(oids))) // #nosec G115 -- small test data
		for _, o := range oids {
			m = binary.LittleEndian.AppendUint32(m, walrec.StatsKindRelation)
			m = binary.LittleEndian.AppendUint32(m, appDB)
			m = binary.LittleEndian.AppendUint32(m, o)
		}
	}
	return rec(walrec.RmgrXact, 0x80, xid, m)
}

func dbDropRec(xid, db uint32) []byte {
	m := binary.LittleEndian.AppendUint32(nil, db)
	m = binary.LittleEndian.AppendUint32(m, 0)
	return rec(walrec.RmgrDbase, 0x20, xid, m)
}

func abortRec(xid uint32, at time.Time) []byte {
	return rec(walrec.RmgrXact, 0x20, xid, binary.LittleEndian.AppendUint64(nil, uint64(at.Sub(pgEpoch).Microseconds()))) // #nosec G115 -- after 2000
}

// memStore is a catalog timeline in memory.
type memStore struct {
	mu   sync.Mutex
	data map[time.Time]json.RawMessage
	puts int
}

func (m *memStore) PutCatalog(_ context.Context, at time.Time, data json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[time.Time]json.RawMessage{}
	}
	m.data[at.UTC()] = data
	m.puts++
	return nil
}

func (m *memStore) CatalogTimes(context.Context) ([]time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []time.Time
	for t := range m.data {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out, nil
}

func (m *memStore) Catalog(_ context.Context, at time.Time) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.data[at.UTC()]
	if !ok {
		return nil, errors.New("no snapshot")
	}
	return d, nil
}

// eventSink records events.
type eventSink struct {
	mu     sync.Mutex
	events []engine.Event
}

func (s *eventSink) Segment(context.Context, engine.Segment) error { return nil }
func (s *eventSink) Event(_ context.Context, e engine.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
	return nil
}

func (s *eventSink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return objects(s.events)
}

// fixture: a stored snapshot before the commits, and a reader that
// returns the catalog as it is after them.
func detFixture(t *testing.T, post *Catalog) (*detector, *eventSink, *memStore, *int) {
	t.Helper()
	store := &memStore{}
	pre := catalog(commitTime.Add(-time.Minute), ordersRels()...)
	data, _, _ := pre.encode()
	_ = store.PutCatalog(context.Background(), pre.Time, data)
	store.puts = 0
	sink := &eventSink{}
	reads := 0
	read := func(context.Context) (*Catalog, error) {
		reads++
		c := *post
		c.index = nil
		return &c, nil
	}
	d := newDetector("prod-pg", sink, store, read, slog.New(slog.NewTextHandler(io.Discard, nil)), detSeg)
	if err := d.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d, sink, store, &reads
}

// TestDetector: WAL in, events out, through the catalog timeline: a drop
// is named from the snapshot before it, a TRUNCATE confirmed by reading
// the catalog after it, and a rewrite, an aborted database drop and
// ordinary commits report nothing.
func TestDetector(t *testing.T) {
	post := catalog(commitTime.Add(time.Minute), with(with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16800 }),
		16410, func(r *CatalogRel) { r.Filenode = 16900 })...)
	d, sink, store, reads := detFixture(t, post)
	recs := [][]byte{
		commitRec(100, commitTime, nil),                                                    // an ordinary commit
		commitRec(101, commitTime, []walrec.Locator{loc(16431)}, 16431),                    // DROP TABLE
		commitRec(102, commitTime.Add(time.Second), []walrec.Locator{loc(16400)}),          // TRUNCATE
		commitRec(103, commitTime.Add(2*time.Second), []walrec.Locator{loc(16520)}, 16900), // VACUUM FULL billing.events
		dbDropRec(104, appDB),
		commitRec(104, commitTime.Add(3*time.Second), nil),
		dbDropRec(105, 5),
		abortRec(105, commitTime.Add(4*time.Second)),
	}
	wal := onePage(t, 0xD113, recs...)
	dropAt := bytes.Index(wal, recs[4])
	// Fed in pieces, as the server sends it.
	for len(wal) > 0 {
		n := min(37, len(wal))
		d.feed(context.Background(), d.next(), wal[:n])
		wal = wal[n:]
	}
	want := []string{"DROP TABLE public.measurements_2026", "TRUNCATE public.orders", "DROP DATABASE app"}
	if got := sink.got(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	// The catalog after the TRUNCATE was read once, stored, and reused
	// for the rewrite after it.
	if *reads != 1 || store.puts != 1 {
		t.Errorf("catalog reads %d, stored %d", *reads, store.puts)
	}
	// The database drop is placed at its drop record, before its commit.
	sink.mu.Lock()
	e := sink.events[2]
	sink.mu.Unlock()
	if e.XID != "104" || e.Position != engine.Position(lsnText(uint64(dropAt))) { // #nosec G115 -- an offset
		t.Errorf("database drop = %+v, want its record at %s", e, lsnText(uint64(dropAt))) // #nosec G115 -- an offset
	}
}

// next is where the test feeds the detector next: the decoder's position,
// or the stream's start.
func (d *detector) next() uint64 {
	if d.dec == nil {
		return 0
	}
	return d.dec.Pos()
}

// TestDetectorRefresh: the timeline stores a snapshot only when the
// catalog changed, also across a restart.
func TestDetectorRefresh(t *testing.T) {
	post := catalog(commitTime.Add(time.Minute), ordersRels()...)
	d, _, store, _ := detFixture(t, post)
	for range 3 {
		if _, err := d.refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if store.puts != 0 {
		t.Errorf("an unchanged catalog was stored %d times", store.puts)
	}
	changed := catalog(commitTime.Add(2*time.Minute), append(ordersRels(), CatalogRel{OID: 17000, Schema: "public", Name: "new", Kind: "r", Filenode: 17000})...)
	d.read = func(context.Context) (*Catalog, error) { return changed, nil }
	if _, err := d.refresh(context.Background()); err != nil || store.puts != 1 {
		t.Errorf("a changed catalog: stored %d, %v", store.puts, err)
	}
	// A new detector over the same store does not store it again.
	d2 := newDetector("prod-pg", &eventSink{}, store, d.read, d.log, detSeg)
	if err := d2.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := d2.refresh(context.Background()); err != nil || store.puts != 1 {
		t.Errorf("after a restart: stored %d, %v", store.puts, err)
	}
	if c := d2.before(context.Background(), commitTime.Add(3*time.Minute), appDB); c == nil || c.relation(appDB, 17000) == nil {
		t.Errorf("before = %+v", c)
	}
	if c := d2.before(context.Background(), commitTime.Add(-time.Hour), appDB); c != nil {
		t.Errorf("a snapshot before the timeline began = %+v", c)
	}
}

// TestDetectorFrom: capture streams from the start of a segment, so the
// detector sees commits from before the position capture starts at; they
// are not events.
func TestDetectorFrom(t *testing.T) {
	d, sink, _, _ := detFixture(t, catalog(commitTime))
	recs := [][]byte{
		commitRec(101, commitTime, []walrec.Locator{loc(16431)}, 16431),
		commitRec(102, commitTime.Add(time.Second), []walrec.Locator{loc(16431)}, 16431),
	}
	wal := onePage(t, 0xD113, recs...)
	d.from = uint64(bytes.Index(wal, recs[1])) // #nosec G115 -- an offset
	d.feed(context.Background(), 0, wal)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.events) != 1 || sink.events[0].XID != "102" {
		t.Errorf("events = %+v, want only transaction 102's", sink.events)
	}
}

// TestDetectorStreams: a stream starting inside a page decodes from the
// next page; WAL of an unknown version turns detection off without
// stopping anything.
func TestDetectorStreams(t *testing.T) {
	d, sink, _, _ := detFixture(t, catalog(commitTime))
	page := pageAt(t, detSeg, 0xD113, commitRec(101, commitTime, []walrec.Locator{loc(16431)}, 16431))
	d.feed(context.Background(), detSeg-10, append(bytes.Repeat([]byte{7}, 10), page...))
	if got := sink.got(); len(got) != 1 {
		t.Errorf("events = %q", got)
	}
	d, sink, _, _ = detFixture(t, catalog(commitTime))
	d.feed(context.Background(), 0, onePage(t, 0xD110, commitRec(101, commitTime, []walrec.Locator{loc(16431)}, 16431)))
	if !d.off || len(sink.got()) != 0 {
		t.Errorf("Postgres 15 WAL: off %v, events %q", d.off, sink.got())
	}
	d.feed(context.Background(), detSeg, page) // off stays off
	if len(sink.got()) != 0 {
		t.Error("detection came back on")
	}
}

// timedCatalog is a snapshot begun at at whose app database was read at
// appRead.
func timedCatalog(at, appRead time.Time, rels []CatalogRel) *Catalog {
	c := catalog(at, rels...)
	c.Databases[1].Time = appRead
	return c
}

// TestDetectorReadTimes: a snapshot is chosen by when it read the
// commit's database, not when it began. A read begun before a DROP that
// reached the database after it no longer holds the table, so the drop is
// named from the snapshot before; and the catalog after a TRUNCATE must
// have read its database at least postMargin after the commit, so a read
// too close to it is not trusted to show the commit.
func TestDetectorReadTimes(t *testing.T) {
	store := &memStore{}
	put := func(c *Catalog) {
		data, _, _ := c.encode()
		_ = store.PutCatalog(context.Background(), c.Time, data)
	}
	gone := slices.DeleteFunc(ordersRels(), func(r CatalogRel) bool { return r.OID == 16431 })
	put(catalog(commitTime.Add(-time.Minute), ordersRels()...))
	// Begun 100 ms before the drop; app read 50 ms after it.
	put(timedCatalog(commitTime.Add(-100*time.Millisecond), commitTime.Add(50*time.Millisecond), gone))
	// Begun after the TRUNCATE below, but its app read only 200 ms after.
	truncAt := commitTime.Add(10 * time.Second)
	put(timedCatalog(truncAt.Add(10*time.Millisecond), truncAt.Add(200*time.Millisecond), gone))
	sink := &eventSink{}
	var reads []time.Time
	read := func(context.Context) (*Catalog, error) {
		at := truncAt.Add(time.Duration(len(reads)+2) * time.Second)
		reads = append(reads, at)
		return timedCatalog(at, at, with(gone, 16400, func(r *CatalogRel) { r.Filenode = 16800 })), nil
	}
	d := newDetector("prod-pg", sink, store, read, slog.New(slog.NewTextHandler(io.Discard, nil)), detSeg)
	if err := d.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.feed(context.Background(), 0, onePage(t, 0xD113,
		commitRec(101, commitTime, []walrec.Locator{loc(16431)}, 16431),
		commitRec(102, truncAt, []walrec.Locator{loc(16400)}),
	))
	want := []string{"DROP TABLE public.measurements_2026", "TRUNCATE public.orders"}
	if got := sink.got(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	if len(reads) != 1 {
		t.Errorf("the catalog was read %d times after the TRUNCATE, want once: the stored read came too soon", len(reads))
	}
	// Times stay out of the change digest: the same relations read later
	// are not a change.
	a, b := timedCatalog(commitTime, commitTime, gone), timedCatalog(truncAt, truncAt.Add(time.Second), gone)
	if _, da, _ := a.encode(); func() bool { _, db, _ := b.encode(); return da != db }() {
		t.Error("the same catalog read at another time counts as a change")
	}
}

// TestDetectFrom: detection starts at the checkpoint, or on a first start
// at the server's WAL position, not at a new slot's start, which is the
// last checkpoint's redo point and can come before commits made before
// capture started.
func TestDetectFrom(t *testing.T) {
	for _, tt := range []struct {
		from           engine.Position
		start, current pglogrepl.LSN
		want           uint64
	}{
		{"", 0x0A000028, 0x0A7C0000, 0x0A7C0000},             // a new slot, from the last checkpoint's redo point
		{"", 0x0A000028, 0x0A000028, 0x0A000028},             // nothing written since
		{"1/0/0A000028", 0x0A000028, 0x0D000000, 0x0A000028}, // a checkpoint
	} {
		if got := detectFrom(tt.from, tt.start, tt.current); got != tt.want {
			t.Errorf("detectFrom(%q, %s, %s) = %X, want %X", tt.from, tt.start, tt.current, got, tt.want)
		}
	}
}
