// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package walrec

import (
	"encoding/binary"
	"hash/crc32"
	"time"
)

// walWriter writes WAL the way Postgres lays it out (xlog_internal.h,
// xlogrecord.h): a page header at every page, a long one at each
// segment's start, records 8-byte aligned and continued across pages with
// XLP_FIRST_IS_CONTRECORD and xlp_rem_len.
type walWriter struct {
	magic   uint16
	segSize uint64
	start   uint64
	buf     []byte
	// cont is how much of a record continues onto the next page.
	cont uint32
}

func newWALWriter(magic uint16, segSize, start uint64) *walWriter {
	return &walWriter{magic: magic, segSize: segSize, start: start}
}

func (w *walWriter) pos() uint64 { return w.start + uint64(len(w.buf)) }

// header writes the page header due at the current position.
func (w *walWriter) header() {
	pos := w.pos()
	info := uint16(0)
	if w.cont > 0 {
		info |= xlpFirstIsContRecord
	}
	long := pos%w.segSize == 0
	if long {
		info |= xlpLongHeader
	}
	h := make([]byte, shortHeader)
	binary.LittleEndian.PutUint16(h[0:], w.magic)
	binary.LittleEndian.PutUint16(h[2:], info)
	binary.LittleEndian.PutUint32(h[4:], 1) // timeline
	binary.LittleEndian.PutUint64(h[8:], pos)
	binary.LittleEndian.PutUint32(h[16:], w.cont)
	if long {
		ext := make([]byte, longHeader-shortHeader)
		binary.LittleEndian.PutUint64(ext[0:], 7421)              // system id
		binary.LittleEndian.PutUint32(ext[8:], uint32(w.segSize)) // #nosec G115 -- test WAL: small, known values
		binary.LittleEndian.PutUint32(ext[12:], BlockSize)
		h = append(h, ext...)
	}
	w.buf = append(w.buf, h...)
}

// raw appends bytes of a record, splitting them across pages.
func (w *walWriter) raw(b []byte) {
	w.cont = uint32(len(b)) // #nosec G115 -- test WAL: small, known values
	for len(b) > 0 {
		if w.pos()%BlockSize == 0 {
			w.header()
		}
		room := BlockSize - w.pos()%BlockSize
		n := min(uint64(len(b)), room) // #nosec G115 -- test WAL: small, known values
		w.buf = append(w.buf, b[:n]...)
		b = b[n:]
		w.cont = uint32(len(b)) // #nosec G115 -- test WAL: small, known values
	}
	w.cont = 0
}

// align pads to the next record's 8-byte alignment.
func (w *walWriter) align() {
	if w.pos()%BlockSize == 0 {
		return
	}
	for w.pos()%8 != 0 {
		w.buf = append(w.buf, 0)
	}
}

// startRecord writes page headers due before a record starts.
func (w *walWriter) startRecord() uint64 {
	w.align()
	if w.pos()%BlockSize == 0 {
		w.header()
	}
	return w.pos()
}

// record writes a record and returns its LSN.
func (w *walWriter) record(rmgr, info uint8, xid uint32, body []byte) uint64 {
	lsn := w.startRecord()
	w.raw(encodeRecord(rmgr, info, xid, body))
	return lsn
}

// fill writes a record of n bytes in all that the decoder skips.
func (w *walWriter) fill(n int) uint64 {
	return w.record(10, 0x00, 5, mainOnly(make([]byte, n))) // a heap record
}

// switchSegment writes an XLOG switch record, then garbage to the
// segment's end, which the decoder must never read.
func (w *walWriter) switchSegment() {
	w.record(RmgrXLOG, xlogSwitch, 0, nil)
	for w.pos()%w.segSize != 0 {
		w.buf = append(w.buf, 0xAB)
	}
}

// encodeRecord builds a record: the fixed header, then body (block
// references, main data header and data), with its CRC.
func encodeRecord(rmgr, info uint8, xid uint32, body []byte) []byte {
	rec := make([]byte, recHeader, recHeader+len(body))
	binary.LittleEndian.PutUint32(rec[0:], uint32(recHeader+len(body))) // #nosec G115 -- test WAL: small, known values
	binary.LittleEndian.PutUint32(rec[4:], xid)
	rec[16], rec[17] = info, rmgr
	rec = append(rec, body...)
	crc := crc32.Update(0, crcTable, rec[recHeader:])
	crc = crc32.Update(crc, crcTable, rec[:crcOffset])
	binary.LittleEndian.PutUint32(rec[crcOffset:], crc)
	return rec
}

// mainOnly is a record body holding only main data.
func mainOnly(main []byte) []byte {
	if len(main) == 0 {
		return nil
	}
	var b []byte
	if len(main) <= 255 {
		b = []byte{blockIDDataShort, byte(len(main))} // #nosec G115 -- test WAL: small, known values
	} else {
		b = []byte{blockIDDataLong, 0, 0, 0, 0}
		binary.LittleEndian.PutUint32(b[1:], uint32(len(main))) // #nosec G115 -- test WAL: small, known values
	}
	return append(b, main...)
}

// withBlock is a record body with one block reference carrying data and a
// full-page image with a hole, an origin and a top-level XID, then main
// data.
func withBlock(blockData, image, main []byte) []byte {
	var b []byte
	b = append(b, 0, bkpHasData|bkpHasImage)                        // block 0
	b = binary.LittleEndian.AppendUint16(b, uint16(len(blockData))) // #nosec G115 -- test WAL: small, known values
	b = binary.LittleEndian.AppendUint16(b, uint16(len(image)))     // #nosec G115 -- test WAL: small, known values
	b = binary.LittleEndian.AppendUint16(b, 100)                    // hole offset
	b = append(b, bimgHasHole)
	b = append(b, make([]byte, 12)...) // RelFileLocator
	b = binary.LittleEndian.AppendUint32(b, 42)
	b = append(b, blockIDOrigin, 1, 0)
	b = append(b, blockIDTopXID, 9, 0, 0, 0)
	b = append(b, blockIDDataShort, byte(len(main))) // #nosec G115 -- test WAL: small, known values
	b = append(b, image...)
	b = append(b, blockData...)
	return append(b, main...)
}

// commitParts are the optional parts of a commit record.
type commitParts struct {
	time     time.Time
	db       uint32
	subxacts []uint32
	dropped  []Locator
	stats    []DroppedStats
	invals   int
	twophase uint32
	version  int
}

// encodeCommit builds a commit record's main data and xl_info.
func encodeCommit(p commitParts) (uint8, []byte) {
	var xinfo uint32
	var tail []byte
	if p.db != 0 {
		xinfo |= xinfoHasDBInfo
		tail = binary.LittleEndian.AppendUint32(tail, p.db)
		tail = binary.LittleEndian.AppendUint32(tail, 1663)
	}
	if p.subxacts != nil {
		xinfo |= xinfoHasSubxacts
		tail = binary.LittleEndian.AppendUint32(tail, uint32(len(p.subxacts))) // #nosec G115 -- test WAL: small, known values
		for _, x := range p.subxacts {
			tail = binary.LittleEndian.AppendUint32(tail, x)
		}
	}
	if p.dropped != nil {
		xinfo |= xinfoHasRelLocators
		tail = binary.LittleEndian.AppendUint32(tail, uint32(len(p.dropped))) // #nosec G115 -- test WAL: small, known values
		for _, l := range p.dropped {
			tail = binary.LittleEndian.AppendUint32(tail, l.Tablespace)
			tail = binary.LittleEndian.AppendUint32(tail, l.Database)
			tail = binary.LittleEndian.AppendUint32(tail, l.RelNumber)
		}
	}
	if p.stats != nil {
		xinfo |= xinfoHasDroppedStats
		tail = binary.LittleEndian.AppendUint32(tail, uint32(len(p.stats))) // #nosec G115 -- test WAL: small, known values
		for _, s := range p.stats {
			tail = binary.LittleEndian.AppendUint32(tail, s.Kind)
			tail = binary.LittleEndian.AppendUint32(tail, s.Database)
			tail = binary.LittleEndian.AppendUint32(tail, uint32(s.Object)) // #nosec G115 -- test WAL: small, known values
			if p.version >= 18 {
				tail = binary.LittleEndian.AppendUint32(tail, uint32(s.Object>>32)) // #nosec G115 -- test WAL: small, known values
			}
		}
	}
	if p.invals > 0 {
		xinfo |= xinfoHasInvals
		tail = binary.LittleEndian.AppendUint32(tail, uint32(p.invals)) // #nosec G115 -- test WAL: small, known values
		tail = append(tail, make([]byte, p.invals*sharedInvalSize)...)
	}
	op := uint8(xactCommit)
	if p.twophase != 0 {
		xinfo |= xinfoHasTwoPhase
		tail = binary.LittleEndian.AppendUint32(tail, p.twophase)
		op = xactCommitPrepared
	}
	main := binary.LittleEndian.AppendUint64(nil, uint64(p.time.Sub(pgEpoch).Microseconds())) // #nosec G115 -- test WAL: small, known values
	info := op
	if xinfo != 0 {
		info |= xactHasInfo
		main = binary.LittleEndian.AppendUint32(main, xinfo)
		main = append(main, tail...)
	}
	return info, main
}

func encodeDatabaseDrop(db uint32, tablespaces ...uint32) []byte {
	b := binary.LittleEndian.AppendUint32(nil, db)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(tablespaces))) // #nosec G115 -- test WAL: small, known values
	for _, t := range tablespaces {
		b = binary.LittleEndian.AppendUint32(b, t)
	}
	return b
}

// leave writes skipped records until the next record starts with exactly
// k bytes left on its page (k a multiple of 8); k = 0 ends the last
// record exactly at a page's end.
func (w *walWriter) leave(k uint64) {
	for {
		aligned := (w.pos() + 7) / 8 * 8
		off := aligned % BlockSize
		if off == 0 {
			off = shortHeader
			if aligned%w.segSize == 0 {
				off = longHeader
			}
		}
		left := BlockSize - off
		if left == k {
			return
		}
		// The record's size, a multiple of 8.
		s := int(left) - int(k) // #nosec G115 -- test WAL: small, known values
		switch {
		case s >= recHeader+2 && s <= recHeader+2+255:
			w.fill(s - recHeader - 2)
			return
		case s >= recHeader+5+256:
			w.fill(s - recHeader - 5)
			return
		default:
			w.fill(1) // move along and try again
		}
	}
}
