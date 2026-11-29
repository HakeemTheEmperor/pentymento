// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Package walrec decodes Postgres WAL as it streams: page headers, records
// that span pages, and the few record types event detection reads
// (commits and database drops). It follows the on-disk format of
// Postgres 16, 17 and 18 (src/include/access/xlog_internal.h and
// xlogrecord.h), which is little-endian on every platform pentym supports.
package walrec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

// Resource managers whose records are read (rmgrlist.h order).
const (
	RmgrXLOG  = 0
	RmgrXact  = 1
	RmgrDbase = 4
)

// xlogSwitch is the XLOG record that ends a segment early: the rest of the
// segment is unused.
const xlogSwitch = 0x40

// Page and record layout.
const (
	// BlockSize is XLOG_BLCKSZ. Postgres can be built with another; a
	// segment's long page header says which, and a mismatch stops decoding.
	BlockSize = 8192

	shortHeader = 24 // MAXALIGN(sizeof(XLogPageHeaderData))
	longHeader  = 40 // MAXALIGN(sizeof(XLogLongPageHeaderData))
	recHeader   = 24 // SizeOfXLogRecord
	crcOffset   = 20 // offsetof(XLogRecord, xl_crc)

	xlpFirstIsContRecord = 0x0001
	xlpLongHeader        = 0x0002
	xlpAllFlags          = 0x000F

	// maxRecord bounds a record pentym reads whole; the commits it reads
	// are far smaller. Larger records of those types are skipped.
	maxRecord = 64 << 20
	// maxTotLen is XLogRecordMaxSize.
	maxTotLen = 1020 << 20
)

// Versions maps a WAL page magic number to the Postgres major version
// that writes it.
var Versions = map[uint16]int{0xD113: 16, 0xD116: 17, 0xD118: 18}

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// Record is one decoded WAL record of a type the decoder keeps.
type Record struct {
	// LSN is where the record starts; End is just after it.
	LSN, End uint64
	XID      uint32
	Rmgr     uint8
	// Info is xl_info, with the resource manager's bits in the high
	// nibble.
	Info uint8
	// Version is the Postgres major version that wrote it.
	Version int
	// Main is the record's main data.
	Main []byte
}

// Damage reports WAL the decoder could not read: it skipped forward to the
// next page that starts a record and carried on.
type Damage struct {
	LSN    uint64
	Reason string
}

func (d *Damage) Error() string {
	return fmt.Sprintf("WAL at %X/%X: %s", d.LSN>>32, uint32(d.LSN), d.Reason)
} // #nosec G115 -- the low half

// ErrVersion means the WAL is from a Postgres version whose format the
// decoder does not know.
var ErrVersion = errors.New("WAL from an unsupported Postgres version")

// Decoder turns a stream of WAL bytes into records. Feed it the bytes in
// order with Write; it keeps only records of the resource managers asked
// for, and skips the rest without buffering them.
type Decoder struct {
	segSize uint64
	keep    func(rmgr, info uint8) bool

	pos     uint64 // LSN of the next byte
	version int

	// The page header being read.
	hdr     [longHeader]byte
	hdrLen  int
	hdrNeed int

	// state is where the decoder stands between headers.
	state state
	// skip is how many bytes to pass over before the next record: the
	// continuation of a record that began before the stream did, or a
	// record not kept.
	skip uint64
	// head is the record header being read; rec the record kept.
	head    [recHeader]byte
	headLen int
	recLSN  uint64
	totLen  uint32
	rec     []byte
	keeping bool
	// toSegEnd is set after an XLOG switch record: the rest of the
	// segment is unused and is passed over unread.
	toSegEnd bool
	// afterSwitch is set for the first page after a switched segment.
	afterSwitch bool
	// resync is set after damage, until a page that starts a record.
	resync bool
	// switchLSN is where the last XLOG_SWITCH read starts; hasSwitch says
	// there was one.
	switchLSN uint64
	hasSwitch bool
}

type state int

const (
	stateHeader state = iota // reading a record's fixed header
	stateBody                // reading a record's body
)

// NewDecoder returns a decoder for a stream starting at start, which must
// be the start of a page, in WAL of the given segment size. keep chooses
// the records returned by resource manager and xl_info; nil keeps commit
// and database-drop records.
func NewDecoder(start, segSize uint64, keep func(rmgr, info uint8) bool) (*Decoder, error) {
	if segSize == 0 || segSize%BlockSize != 0 {
		return nil, fmt.Errorf("WAL segment size %d is not a multiple of the %d-byte page", segSize, BlockSize)
	}
	if start%BlockSize != 0 {
		return nil, fmt.Errorf("WAL decoding must start at a page boundary, not %X/%X", start>>32, uint32(start)) // #nosec G115 -- the low half
	}
	if keep == nil {
		keep = func(rmgr, _ uint8) bool { return rmgr == RmgrXact || rmgr == RmgrDbase }
	}
	return &Decoder{segSize: segSize, keep: keep, pos: start}, nil
}

// Switched reports where the last XLOG_SWITCH record read starts, if one
// was: the decoder passes over it, and the rest of its segment, without
// returning it.
func (d *Decoder) Switched() (uint64, bool) { return d.switchLSN, d.hasSwitch }

// Pos is the LSN of the next byte the decoder expects.
func (d *Decoder) Pos() uint64 { return d.pos }

// Version is the Postgres major version of the WAL read so far, or 0.
func (d *Decoder) Version() int { return d.version }

// Write decodes the next bytes of the stream and returns the records
// kept that it completed. A *Damage error reports WAL it skipped; the
// decoder can still be used after it. ErrVersion stops it.
func (d *Decoder) Write(p []byte) ([]Record, error) {
	var out []Record
	var damage error
	for len(p) > 0 {
		if d.toSegEnd {
			if d.pos%d.segSize != 0 {
				n := min(uint64(len(p)), d.segSize-d.pos%d.segSize)
				d.pos += n
				p = p[n:]
				continue
			}
			d.toSegEnd = false
			d.afterSwitch = true
		}
		if d.pos%BlockSize == 0 && d.hdrNeed == 0 && d.hdrLen == 0 {
			d.hdrNeed = shortHeader
		}
		if d.hdrNeed > 0 {
			n := copy(d.hdr[d.hdrLen:d.hdrNeed], p)
			d.hdrLen += n
			d.pos += uint64(n) // #nosec G115 -- small
			p = p[n:]
			if d.hdrLen < d.hdrNeed {
				continue
			}
			info := binary.LittleEndian.Uint16(d.hdr[2:])
			if d.hdrNeed == shortHeader && info&xlpLongHeader != 0 {
				d.hdrNeed = longHeader // read the rest of the long header
				continue
			}
			if err := d.page(); err != nil {
				if errors.Is(err, ErrVersion) {
					return out, err
				}
				damage = err
			}
			d.hdrLen, d.hdrNeed = 0, 0
			continue
		}
		room := BlockSize - d.pos%BlockSize // bytes to the page's end
		chunk := p[:min(uint64(len(p)), room)]
		used, rec, err := d.content(chunk)
		d.pos += uint64(used) // #nosec G115 -- at most a page
		p = p[used:]
		if rec != nil {
			out = append(out, *rec)
		}
		if err != nil {
			damage = err
		}
	}
	return out, damage
}

// page checks the page header just read and sets up the page.
func (d *Decoder) page() error {
	start := d.pos - uint64(d.hdrNeed) // #nosec G115 -- small
	magic := binary.LittleEndian.Uint16(d.hdr[0:])
	info := binary.LittleEndian.Uint16(d.hdr[2:])
	addr := binary.LittleEndian.Uint64(d.hdr[8:])
	remLen := binary.LittleEndian.Uint32(d.hdr[16:])
	v, ok := Versions[magic]
	if !ok {
		return fmt.Errorf("%w: page magic %#04x at %X/%X", ErrVersion, magic, start>>32, uint32(start)) // #nosec G115 -- the low half
	}
	if d.version != 0 && v != d.version {
		return fmt.Errorf("%w: page magic %#04x at %X/%X after Postgres %d WAL", ErrVersion, magic, start>>32, uint32(start), d.version) // #nosec G115 -- the low half
	}
	d.version = v
	if addr != start || info&^xlpAllFlags != 0 {
		return d.damaged(start, fmt.Sprintf("the page header says %X/%X, flags %#x", addr>>32, uint32(addr), info)) // #nosec G115 -- the low half
	}
	if d.hdrNeed == longHeader {
		// XLogLongPageHeaderData: the 24-byte short header, then
		// xlp_sysid (8 bytes), xlp_seg_size and xlp_xlog_blcksz.
		segSize := binary.LittleEndian.Uint32(d.hdr[32:])
		blcksz := binary.LittleEndian.Uint32(d.hdr[36:])
		if uint64(segSize) != d.segSize || blcksz != BlockSize {
			return fmt.Errorf("%w: the WAL has %d-byte segments and %d-byte pages, not %d and %d", ErrVersion, segSize, blcksz, d.segSize, BlockSize)
		}
	} else if start%d.segSize == 0 {
		return d.damaged(start, "a segment's first page has a short header")
	}
	cont := info&xlpFirstIsContRecord != 0
	switch {
	case d.afterSwitch:
		d.afterSwitch = false
		if cont {
			return d.damaged(start, "a segment after a switch starts inside a record")
		}
	case d.resync:
		if cont {
			return nil // keep looking for a page that starts a record
		}
		d.resync = false
	case d.state == stateBody || d.headLen > 0:
		// A record continues onto this page.
		if !cont {
			return d.damaged(start, "a record continues onto a page that does not say so")
		}
		// What is left of the record: its length is known once the header
		// is read, and before that from xl_tot_len, which always fits on
		// the record's first page (records start 8-byte aligned).
		var left uint64
		switch {
		case d.state == stateBody && !d.keeping:
			left = d.skip
		case d.state == stateBody:
			left = uint64(d.totLen) - recHeader - uint64(len(d.rec))
		case d.headLen >= 4:
			left = uint64(binary.LittleEndian.Uint32(d.head[0:])) - uint64(d.headLen)
		default:
			return d.damaged(start, "a record header is split before its length")
		}
		if uint64(remLen) != left {
			return d.damaged(start, fmt.Sprintf("the page continues a record with %d bytes, not %d", remLen, left))
		}
	case d.skip == 0 && cont:
		// The stream began inside a record: pass over its tail.
		d.skip = uint64(remLen)
		d.state = stateBody
		d.keeping = false
	}
	return nil
}

// damaged gives up on the record in progress and skips to the next page
// that starts a record.
func (d *Decoder) damaged(lsn uint64, reason string) error {
	d.resync = true
	d.reset()
	d.toSegEnd, d.afterSwitch = false, false
	return &Damage{LSN: lsn, Reason: reason}
}

func (d *Decoder) reset() {
	d.state, d.skip, d.headLen, d.totLen, d.rec, d.keeping = stateHeader, 0, 0, 0, nil, false
}

// content consumes bytes within one page, after its header.
func (d *Decoder) content(p []byte) (used int, rec *Record, err error) {
	if d.resync {
		return len(p), nil, nil
	}
	for used < len(p) {
		b := p[used:]
		switch d.state {
		case stateHeader:
			if d.headLen == 0 {
				// Records start MAXALIGNed.
				if mis := (d.pos + uint64(used)) % 8; mis != 0 { // #nosec G115 -- small
					n := min(int(8-mis), len(b))
					used += n
					continue
				}
				d.recLSN = d.pos + uint64(used) // #nosec G115 -- small
			}
			n := copy(d.head[d.headLen:], b)
			d.headLen += n
			used += n
			if d.headLen < recHeader {
				continue
			}
			d.totLen = binary.LittleEndian.Uint32(d.head[0:])
			if d.totLen == 0 {
				// Postgres leaves no gaps between records other than their
				// alignment, so a zero length is not WAL.
				return used, nil, d.damaged(d.recLSN, "a record claims 0 bytes")
			}
			if d.totLen < recHeader || d.totLen > maxTotLen {
				return used, nil, d.damaged(d.recLSN, fmt.Sprintf("a record claims %d bytes", d.totLen))
			}
			rmgr, info := d.head[17], d.head[16]
			body := uint64(d.totLen) - recHeader
			d.state, d.keeping = stateBody, d.keep(rmgr, info) && d.totLen <= maxRecord
			if rmgr == RmgrXLOG && info&0xF0 == xlogSwitch {
				// The rest of the segment, this record's body included, is
				// passed over; the next record starts the next segment.
				d.switchLSN, d.hasSwitch = d.recLSN, true
				d.reset()
				d.toSegEnd = true
				return used, nil, nil
			}
			if d.keeping {
				// Grow with the bytes that arrive, not to the claimed
				// length, which damaged WAL can overstate.
				d.rec = make([]byte, 0, min(body, 64<<10))
			} else {
				d.skip = body
			}
			if body == 0 {
				return used, d.finish(d.pos + uint64(used)), nil // #nosec G115 -- small
			}
		case stateBody:
			if !d.keeping {
				n := int(min(uint64(len(b)), d.skip)) // #nosec G115 -- at most len(b)
				used += n
				d.skip -= uint64(n) // #nosec G115 -- small
				if d.skip == 0 {
					return used, d.finish(d.pos + uint64(used)), nil // #nosec G115 -- small
				}
				continue
			}
			want := int(d.totLen) - recHeader - len(d.rec)
			n := min(want, len(b))
			d.rec = append(d.rec, b[:n]...)
			used += n
			if len(d.rec) == int(d.totLen)-recHeader {
				r, err := d.complete(d.pos + uint64(used)) // #nosec G115 -- small
				return used, r, err
			}
		}
	}
	return used, nil, nil
}

// finish ends a record that was skipped, or one with no body, at end.
func (d *Decoder) finish(end uint64) *Record {
	var r *Record
	if d.keeping {
		r, _ = d.complete(end)
		return r
	}
	d.reset()
	return nil
}

// complete checks a kept record's CRC and returns it. end is the LSN
// just after its last byte, past any page headers inside it.
func (d *Decoder) complete(end uint64) (*Record, error) {
	head, body, lsn := d.head, d.rec, d.recLSN
	d.reset()
	crc := crc32.Update(0, crcTable, body)
	crc = crc32.Update(crc, crcTable, head[:crcOffset])
	if crc != binary.LittleEndian.Uint32(head[crcOffset:]) {
		return nil, d.damaged(lsn, "a record fails its CRC check")
	}
	main, err := mainData(body)
	if err != nil {
		return nil, &Damage{LSN: lsn, Reason: err.Error()}
	}
	return &Record{
		LSN: lsn, End: end,
		XID: binary.LittleEndian.Uint32(head[4:]), Info: head[16], Rmgr: head[17],
		Version: d.version, Main: main,
	}, nil
}

// Block-reference header ids and flags (xlogrecord.h).
const (
	maxBlockID       = 32
	blockIDDataShort = 255
	blockIDDataLong  = 254
	blockIDOrigin    = 253
	blockIDTopXID    = 252

	bkpHasImage = 0x10
	bkpHasData  = 0x20
	bkpSameRel  = 0x80

	bimgHasHole    = 0x01
	bimgCompressed = 0x04 | 0x08 | 0x10
)

// mainData finds a record's main data, after its block references and
// their data, as xlogreader's DecodeXLogRecord walks them.
func mainData(body []byte) ([]byte, error) {
	pos, datatotal, mainLen := 0, 0, 0
	need := func(n int) error {
		if pos+n > len(body) {
			return errors.New("a record's headers run past its end")
		}
		return nil
	}
	for len(body)-pos > datatotal {
		if err := need(1); err != nil {
			return nil, err
		}
		id := body[pos]
		pos++
		switch {
		case id == blockIDDataShort:
			if err := need(1); err != nil {
				return nil, err
			}
			mainLen = int(body[pos])
			pos++
			datatotal += mainLen
			return finishMain(body, pos, datatotal, mainLen)
		case id == blockIDDataLong:
			if err := need(4); err != nil {
				return nil, err
			}
			mainLen = int(binary.LittleEndian.Uint32(body[pos:]))
			pos += 4
			if mainLen < 0 || mainLen > len(body) {
				return nil, errors.New("a record's main data is longer than the record")
			}
			datatotal += mainLen
			return finishMain(body, pos, datatotal, mainLen)
		case id == blockIDOrigin:
			if err := need(2); err != nil {
				return nil, err
			}
			pos += 2
		case id == blockIDTopXID:
			if err := need(4); err != nil {
				return nil, err
			}
			pos += 4
		case id <= maxBlockID:
			if err := need(3); err != nil {
				return nil, err
			}
			flags := body[pos]
			dataLen := int(binary.LittleEndian.Uint16(body[pos+1:]))
			pos += 3
			if flags&bkpHasData == 0 && dataLen != 0 || flags&bkpHasData != 0 && dataLen == 0 {
				return nil, errors.New("a block reference's data flag and length disagree")
			}
			datatotal += dataLen
			if flags&bkpHasImage != 0 {
				if err := need(5); err != nil {
					return nil, err
				}
				imgLen := int(binary.LittleEndian.Uint16(body[pos:]))
				bimg := body[pos+4]
				pos += 5
				if bimg&bimgHasHole != 0 && bimg&bimgCompressed != 0 {
					if err := need(2); err != nil {
						return nil, err
					}
					pos += 2
				}
				datatotal += imgLen
			}
			if flags&bkpSameRel == 0 {
				if err := need(12); err != nil {
					return nil, err
				}
				pos += 12
			}
			if err := need(4); err != nil {
				return nil, err
			}
			pos += 4
		default:
			return nil, fmt.Errorf("a record has an unknown block id %d", id)
		}
	}
	if len(body)-pos != datatotal {
		return nil, errors.New("a record's data does not add up to its length")
	}
	return nil, nil // no main data
}

func finishMain(body []byte, pos, datatotal, mainLen int) ([]byte, error) {
	if len(body)-pos != datatotal {
		return nil, errors.New("a record's data does not add up to its length")
	}
	return body[len(body)-mainLen:], nil
}
