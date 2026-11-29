// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package walrec

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

const (
	magic16 = 0xD113
	magic18 = 0xD118
	testSeg = 4 * BlockSize
)

var t0 = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

// decodeAll feeds data in chunks of the sizes given, cycling, and returns
// the records and the errors.
func decodeAll(t *testing.T, start uint64, data []byte, chunks ...int) ([]Record, []error) {
	t.Helper()
	d, err := NewDecoder(start, testSeg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) == 0 {
		chunks = []int{len(data)}
	}
	var recs []Record
	var errs []error
	for i := 0; len(data) > 0; i++ {
		n := min(max(chunks[i%len(chunks)], 1), len(data))
		r, err := d.Write(data[:n])
		recs = append(recs, r...)
		if err != nil {
			errs = append(errs, err)
		}
		data = data[n:]
	}
	return recs, errs
}

func lsns(recs []Record) []uint64 {
	var out []uint64
	for _, r := range recs {
		out = append(out, r.LSN)
	}
	return out
}

// sample is WAL with commits placed to cross every boundary: a record
// whose header is split across pages, one spanning three pages, records
// ending exactly at a page's end, skipped records between them, and a
// segment boundary.
func sample(magic uint16) (*walWriter, []uint64) {
	w := newWALWriter(magic, testSeg, 0)
	var want []uint64
	commit := func(xid uint32, extra int) {
		info, main := encodeCommit(commitParts{time: t0.Add(time.Duration(xid) * time.Second), db: 5,
			dropped: []Locator{{1663, 5, 16384 + xid}}, invals: extra})
		want = append(want, w.record(RmgrXact, info, xid, mainOnly(main)))
	}
	commit(1, 0)
	w.fill(100)
	// Leave 8 bytes on the page: the next record's header is split.
	w.leave(8)
	commit(2, 0)
	// A commit spanning three pages.
	commit(3, 1100)
	// End a record exactly at a page's end.
	w.leave(0)
	commit(4, 0)
	// Into the next segment.
	for w.pos() < testSeg+BlockSize/2 {
		w.fill(3000)
	}
	commit(5, 2)
	return w, want
}

func TestDecoder(t *testing.T) {
	w, want := sample(magic16)
	if w.pos() < testSeg {
		t.Fatal("the sample does not reach a second segment")
	}
	for _, chunks := range [][]int{nil, {1}, {7, 13, 8192}, {BlockSize}, {3, 5000, 1}} {
		recs, errs := decodeAll(t, 0, w.buf, chunks...)
		if len(errs) != 0 {
			t.Fatalf("chunks %v: errors %v", chunks, errs)
		}
		if !slices.Equal(lsns(recs), want) {
			t.Fatalf("chunks %v: records at %v, want %v", chunks, lsns(recs), want)
		}
		// The sample covers what it claims: a header split by a page
		// break, a record over three pages, and a record ending exactly at
		// a segment's end, so the next starts after a long page header.
		if recs[1].LSN%BlockSize != BlockSize-8 || (recs[2].End-1)/BlockSize-recs[2].LSN/BlockSize != 2 || recs[3].LSN != testSeg+longHeader {
			t.Fatalf("the sample's records are at %v to %v", lsns(recs), []uint64{recs[1].End, recs[2].End, recs[3].End})
		}
		// End is the next byte's LSN, past page headers inside the record.
		for i := range recs[:len(recs)-1] {
			if next := (recs[i].End + 7) / 8 * 8; recs[i+1].LSN < next {
				t.Errorf("record %d ends at %d, after the next starts at %d", i, recs[i].End, recs[i+1].LSN)
			}
		}
		for i, r := range recs {
			c, err := ParseCommit(r)
			if err != nil || c.XID != uint32(i+1) || !c.Time.Equal(t0.Add(time.Duration(i+1)*time.Second)) ||
				c.Database != 5 || len(c.Dropped) != 1 || c.Dropped[0].RelNumber != 16385+uint32(i) || r.Version != 16 {
				t.Errorf("chunks %v: commit %d = %+v, %v", chunks, i, c, err)
			}
		}
	}
}

// TestDecoderStartsInsideARecord: a stream starting on a page that
// continues a record passes over its tail.
func TestDecoderStartsInsideARecord(t *testing.T) {
	w := newWALWriter(magic16, testSeg, 0)
	w.fill(BlockSize * 2) // spans into the second and third pages
	info, main := encodeCommit(commitParts{time: t0})
	lsn := w.record(RmgrXact, info, 77, mainOnly(main))
	recs, errs := decodeAll(t, BlockSize, w.buf[BlockSize:], 100)
	if len(errs) != 0 || len(recs) != 1 || recs[0].LSN != lsn || recs[0].XID != 77 {
		t.Errorf("records %+v, errors %v", recs, errs)
	}
}

// TestDecoderSwitch: after an XLOG switch the rest of the segment is not
// read, whatever it holds, and decoding resumes at the next segment.
func TestDecoderSwitch(t *testing.T) {
	w := newWALWriter(magic16, testSeg, 0)
	info, main := encodeCommit(commitParts{time: t0})
	first := w.record(RmgrXact, info, 1, mainOnly(main))
	w.switchSegment()
	second := w.record(RmgrXact, info, 2, mainOnly(main))
	recs, errs := decodeAll(t, 0, w.buf, 1000)
	if len(errs) != 0 || !slices.Equal(lsns(recs), []uint64{first, second}) || second != testSeg+longHeader {
		t.Errorf("records at %v, errors %v", lsns(recs), errs)
	}
}

// TestDecoderDamage: a record failing its CRC is reported and skipped;
// decoding resumes at the next page that starts a record.
func TestDecoderDamage(t *testing.T) {
	w := newWALWriter(magic16, testSeg, 0)
	info, main := encodeCommit(commitParts{time: t0})
	bad := w.record(RmgrXact, info, 1, mainOnly(main))
	w.record(RmgrXact, info, 2, mainOnly(main)) // on the damaged page: lost
	for w.pos()%BlockSize != 0 {
		w.buf = append(w.buf, 0)
	}
	good := w.record(RmgrXact, info, 3, mainOnly(main))
	data := bytes.Clone(w.buf)
	data[bad+recHeader+3] ^= 0xFF
	recs, errs := decodeAll(t, 0, data)
	var dmg *Damage
	if len(errs) != 1 || !errors.As(errs[0], &dmg) || dmg.LSN != bad || !slices.Equal(lsns(recs), []uint64{good}) {
		t.Errorf("records at %v, errors %v", lsns(recs), errs)
	}
	// A wrong page address is damage too.
	data = bytes.Clone(w.buf)
	data[BlockSize+8] ^= 1
	if _, errs := decodeAll(t, 0, data); len(errs) == 0 {
		t.Error("a page with the wrong address was accepted")
	}
}

func TestDecoderVersion(t *testing.T) {
	w := newWALWriter(0xD110, testSeg, 0) // Postgres 15
	w.fill(10)
	if _, errs := decodeAll(t, 0, w.buf); len(errs) != 1 || !errors.Is(errs[0], ErrVersion) {
		t.Errorf("errors %v", errs)
	}
	w = newWALWriter(magic18, testSeg, 0)
	w.fill(10)
	d, _ := NewDecoder(0, 2*testSeg, nil) // the wrong segment size
	if _, err := d.Write(w.buf); !errors.Is(err, ErrVersion) {
		t.Errorf("a segment size mismatch = %v", err)
	}
	if _, err := NewDecoder(100, testSeg, nil); err == nil {
		t.Error("a start inside a page was accepted")
	}
	if _, err := NewDecoder(0, BlockSize+1, nil); err == nil {
		t.Error("a segment size that is not whole pages was accepted")
	}
}

// TestMainData: the main data is found after block references, images,
// an origin and a top-level XID.
func TestMainData(t *testing.T) {
	w := newWALWriter(magic16, testSeg, 0)
	lsn := w.record(RmgrDbase, dbaseDrop, 9, withBlock([]byte("block-data"), bytes.Repeat([]byte{1}, 300), encodeDatabaseDrop(16400, 1663, 1664)))
	recs, errs := decodeAll(t, 0, w.buf)
	if len(errs) != 0 || len(recs) != 1 || recs[0].LSN != lsn {
		t.Fatalf("records %+v, errors %v", recs, errs)
	}
	dd, err := ParseDatabaseDrop(recs[0])
	if err != nil || dd.Database != 16400 || dd.XID != 9 || dd.LSN != lsn {
		t.Errorf("database drop = %+v, %v", dd, err)
	}
	for name, body := range map[string][]byte{
		"a short header":     {0},
		"an unknown block":   {200, 1, 2, 3},
		"data that overruns": {blockIDDataShort, 50, 1, 2},
		"leftover bytes":     append(mainOnly([]byte{1, 2}), 9),
		"a flag mismatch":    {0, bkpHasData, 0, 0},
	} {
		if _, err := mainData(body); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestParseCommit(t *testing.T) {
	for _, version := range []int{16, 17, 18} {
		p := commitParts{time: t0, db: 5, subxacts: []uint32{8, 9}, invals: 3, twophase: 812, version: version,
			dropped: []Locator{{1663, 5, 16384}, {1663, 5, 16390}},
			stats:   []DroppedStats{{StatsKindRelation, 5, 16384}, {1, 5, 77}}}
		if version == 18 {
			p.stats[1].Object = 1<<40 | 7
		}
		info, main := encodeCommit(p)
		c, err := ParseCommit(Record{Rmgr: RmgrXact, Info: info, XID: 3, Main: main, Version: version, LSN: 64})
		if err != nil {
			t.Fatalf("%d: %v", version, err)
		}
		if c.XID != 812 || !c.Time.Equal(t0) || c.Database != 5 || !slices.Equal(c.Dropped, p.dropped) || !slices.Equal(c.Stats, p.stats) {
			t.Errorf("%d: commit = %+v", version, c)
		}
		// Cut short anywhere, it is refused.
		for n := range len(main) {
			if _, err := ParseCommit(Record{Rmgr: RmgrXact, Info: info, Main: main[:n], Version: version}); err == nil {
				t.Errorf("%d: a commit cut to %d of %d bytes parsed", version, n, len(main))
				break
			}
		}
	}
	// No xinfo at all: only the time; the database comes from nothing.
	info, main := encodeCommit(commitParts{time: t0})
	if c, err := ParseCommit(Record{Rmgr: RmgrXact, Info: info, XID: 4, Main: main}); err != nil || c.XID != 4 || c.Database != 0 {
		t.Errorf("a bare commit = %+v, %v", c, err)
	}
	// Without dbinfo, the database comes from the dropped storage.
	info, main = encodeCommit(commitParts{time: t0, dropped: []Locator{{1663, 7, 1}}})
	if c, err := ParseCommit(Record{Rmgr: RmgrXact, Info: info, Main: main}); err != nil || c.Database != 7 {
		t.Errorf("a commit without dbinfo = %+v, %v", c, err)
	}
	if _, err := ParseCommit(Record{Rmgr: RmgrXact, Info: 0x20}); err == nil {
		t.Error("an abort parsed as a commit")
	}
	if _, err := ParseDatabaseDrop(Record{Rmgr: RmgrDbase, Info: dbaseDrop, Main: []byte{1, 2}}); err == nil {
		t.Error("a short database drop parsed")
	}
}

// TestDecoderRandomChunks: any split of the stream decodes the same.
func TestDecoderRandomChunks(t *testing.T) {
	w, want := sample(magic18)
	seed := uint64(time.Now().UnixNano())
	rng := rand.New(rand.NewPCG(seed, seed^0x9e37)) // #nosec G404 -- test chunking
	for range 20 {
		var chunks []int
		for range 50 {
			chunks = append(chunks, 1+rng.IntN(3*BlockSize))
		}
		recs, errs := decodeAll(t, 0, w.buf, chunks...)
		if len(errs) != 0 || !slices.Equal(lsns(recs), want) {
			t.Fatalf("seed %d, chunks %v: records %v, errors %v", seed, chunks[:5], lsns(recs), errs)
		}
	}
}

func FuzzDecoder(f *testing.F) {
	w, _ := sample(magic16)
	f.Add(w.buf[:2*BlockSize], uint16(100))
	f.Add(w.buf[BlockSize:3*BlockSize], uint16(1))
	f.Fuzz(func(t *testing.T, data []byte, chunk uint16) {
		d, _ := NewDecoder(0, testSeg, func(uint8, uint8) bool { return true })
		n := int(chunk%4096) + 1
		for len(data) > 0 {
			k := min(n, len(data))
			recs, err := d.Write(data[:k])
			if errors.Is(err, ErrVersion) {
				return
			}
			for _, r := range recs {
				if r.End <= r.LSN {
					t.Fatalf("a record ends at %d before it starts at %d", r.End, r.LSN)
				}
				if IsCommit(r) {
					_, _ = ParseCommit(r)
				}
				if IsDatabaseDrop(r) {
					_, _ = ParseDatabaseDrop(r)
				}
			}
			data = data[k:]
		}
	})
}

func FuzzParseCommit(f *testing.F) {
	_, main := encodeCommit(commitParts{time: t0, db: 5, subxacts: []uint32{1}, dropped: []Locator{{1, 2, 3}}, stats: []DroppedStats{{2, 5, 9}}, invals: 1, twophase: 4})
	f.Add(main, uint8(0x80|0x30), 16)
	f.Fuzz(func(_ *testing.T, main []byte, info uint8, version int) {
		_, _ = ParseCommit(Record{Rmgr: RmgrXact, Info: info &^ 0x40, Main: main, Version: version})
		_, _ = ParseDatabaseDrop(Record{Rmgr: RmgrDbase, Info: dbaseDrop, Main: main})
	})
}
