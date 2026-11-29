// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package walrec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Transaction record kinds and commit-record parts (access/xact.h,
// identical in Postgres 16, 17 and 18).
const (
	xactOpMask         = 0x70
	xactCommit         = 0x00
	xactCommitPrepared = 0x30
	xactHasInfo        = 0x80

	xinfoHasDBInfo       = 1 << 0
	xinfoHasSubxacts     = 1 << 1
	xinfoHasRelLocators  = 1 << 2
	xinfoHasInvals       = 1 << 3
	xinfoHasTwoPhase     = 1 << 4
	xinfoHasDroppedStats = 1 << 8

	// sharedInvalSize is sizeof(SharedInvalidationMessage).
	sharedInvalSize = 16

	// dbaseDrop is XLOG_DBASE_DROP (commands/dbcommands_xlog.h).
	dbaseDrop = 0x20

	// StatsKindRelation is PGSTAT_KIND_RELATION in 16, 17 and 18.
	StatsKindRelation = 2
)

// pgEpoch is the Postgres epoch, which TimestampTz counts microseconds
// from.
var pgEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// Locator is a RelFileLocator: a relation's storage.
type Locator struct {
	Tablespace, Database, RelNumber uint32
}

// DroppedStats is a statistics entry a transaction dropped: for a
// relation, its oid (Postgres 18 widens the object id to 64 bits).
type DroppedStats struct {
	Kind     uint32
	Database uint32
	Object   uint64
}

// Commit is a committed transaction, as its commit record tells it.
type Commit struct {
	// XID is the transaction's ID: the prepared transaction's for COMMIT
	// PREPARED.
	XID      uint32
	LSN, End uint64
	Time     time.Time
	// Database is the transaction's database, when the record says.
	Database uint32
	// Dropped are the relations' storage the commit removes.
	Dropped []Locator
	// Stats are the statistics entries it drops, one per dropped relation
	// among them.
	Stats []DroppedStats
}

// DatabaseDrop is a DROP DATABASE: its files are removed as this record
// is written, before the transaction commits.
type DatabaseDrop struct {
	XID      uint32
	LSN, End uint64
	Database uint32
}

// IsCommit reports whether a record is a commit or a prepared
// transaction's commit.
func IsCommit(r Record) bool {
	op := r.Info & xactOpMask
	return r.Rmgr == RmgrXact && (op == xactCommit || op == xactCommitPrepared)
}

// IsDatabaseDrop reports whether a record is a database drop.
func IsDatabaseDrop(r Record) bool { return r.Rmgr == RmgrDbase && r.Info&0xF0 == dbaseDrop }

// reader reads little-endian fields, failing once past the end.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b) {
		r.err = errors.New("the record ends early")
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

// count reads an int count of items of size bytes each, checking they
// fit in what is left. It returns 0 once the reader has failed, so a
// damaged count never drives a loop.
func (r *reader) count(size int) int {
	n := int(int32(r.u32())) // #nosec G115 -- an int32 count
	if r.err == nil && (n < 0 || n > len(r.b)/size) {
		r.err = fmt.Errorf("the record lists %d items that do not fit in it", n)
	}
	if r.err != nil {
		return 0
	}
	return n
}

// XactTime reads a commit or abort record's time: the time
// pg_last_xact_replay_timestamp() reports once the record is replayed.
func XactTime(r Record) (time.Time, bool) {
	if (!IsCommit(r) && !IsAbort(r)) || len(r.Main) < 8 {
		return time.Time{}, false
	}
	us := int64(binary.LittleEndian.Uint64(r.Main)) // #nosec G115 -- TimestampTz is signed
	return pgEpoch.Add(time.Duration(us) * time.Microsecond), true
}

// ParseCommit reads a commit record (xactdesc.c ParseCommitRecord).
func ParseCommit(r Record) (*Commit, error) {
	if !IsCommit(r) {
		return nil, errors.New("not a commit record")
	}
	rd := &reader{b: r.Main}
	ts := rd.take(8)
	if rd.err != nil {
		return nil, fmt.Errorf("commit at %X/%X: %w", r.LSN>>32, uint32(r.LSN), rd.err) // #nosec G115 -- the low half
	}
	us := int64(binary.LittleEndian.Uint64(ts)) // #nosec G115 -- TimestampTz is signed
	c := &Commit{XID: r.XID, LSN: r.LSN, End: r.End, Time: pgEpoch.Add(time.Duration(us) * time.Microsecond)}
	var xinfo uint32
	if r.Info&xactHasInfo != 0 {
		xinfo = rd.u32()
	}
	if xinfo&xinfoHasDBInfo != 0 {
		c.Database = rd.u32()
		rd.u32() // tablespace
	}
	if xinfo&xinfoHasSubxacts != 0 {
		rd.take(4 * rd.count(4))
	}
	if xinfo&xinfoHasRelLocators != 0 {
		n := rd.count(12)
		for range n {
			c.Dropped = append(c.Dropped, Locator{Tablespace: rd.u32(), Database: rd.u32(), RelNumber: rd.u32()})
		}
	}
	if xinfo&xinfoHasDroppedStats != 0 {
		size := 12
		if r.Version >= 18 {
			size = 16 // objid as two uint32
		}
		n := rd.count(size)
		for range n {
			s := DroppedStats{Kind: rd.u32(), Database: rd.u32(), Object: uint64(rd.u32())}
			if size == 16 {
				s.Object |= uint64(rd.u32()) << 32
			}
			c.Stats = append(c.Stats, s)
		}
	}
	if xinfo&xinfoHasInvals != 0 {
		rd.take(sharedInvalSize * rd.count(sharedInvalSize))
	}
	if xinfo&xinfoHasTwoPhase != 0 {
		c.XID = rd.u32() // the prepared transaction
	}
	if rd.err != nil {
		return nil, fmt.Errorf("commit at %X/%X: %w", r.LSN>>32, uint32(r.LSN), rd.err) // #nosec G115 -- the low half
	}
	if c.Database == 0 {
		// No database info: take it from what the commit drops.
		for _, l := range c.Dropped {
			c.Database = l.Database
			break
		}
		for _, s := range c.Stats {
			if c.Database == 0 {
				c.Database = s.Database
			}
		}
	}
	return c, nil
}

// ParseDatabaseDrop reads a database-drop record.
func ParseDatabaseDrop(r Record) (*DatabaseDrop, error) {
	if !IsDatabaseDrop(r) {
		return nil, errors.New("not a database-drop record")
	}
	rd := &reader{b: r.Main}
	db := rd.u32()
	rd.take(4 * rd.count(4)) // the tablespaces it was in
	if rd.err != nil {
		return nil, fmt.Errorf("database drop at %X/%X: %w", r.LSN>>32, uint32(r.LSN), rd.err) // #nosec G115 -- the low half
	}
	return &DatabaseDrop{XID: r.XID, LSN: r.LSN, End: r.End, Database: db}, nil
}

// Abort kinds (access/xact.h).
const (
	xactAbort         = 0x20
	xactAbortPrepared = 0x40
)

// IsAbort reports whether a record is an abort or a prepared
// transaction's abort.
func IsAbort(r Record) bool {
	op := r.Info & xactOpMask
	return r.Rmgr == RmgrXact && (op == xactAbort || op == xactAbortPrepared)
}
