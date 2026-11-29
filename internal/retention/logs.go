// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package retention

import (
	"strconv"
	"strings"

	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// defaultWALSegmentSize is Postgres' default, for snapshots that do not
// record their cluster's.
const defaultWALSegmentSize = 16 << 20

// staleWAL returns the WAL segments prune deletes (SDD 6.6): every segment
// that ends at or before the anchor's start position, and every partial
// segment that a complete one, or a longer partial of the same segment,
// has replaced. Timeline history files are never listed, so they stay.
// Without an anchor whose position is known, only replaced partials go.
func staleWAL(segs []repo.WALSegment, anchor *repo.Snapshot) []repo.Deletion {
	var start repo.LSN
	var size uint64 = defaultWALSegmentSize
	known := false
	if anchor != nil {
		start, known = lsnOf(anchor.StartPosition)
		if anchor.WALSegmentSize > 0 {
			size = uint64(anchor.WALSegmentSize)
		}
	}
	complete := map[string]bool{}
	longest := map[string]repo.LSN{}
	for _, s := range segs {
		if !s.Partial {
			complete[s.Name] = true
		} else if s.EndLSN > longest[s.Name] {
			longest[s.Name] = s.EndLSN
		}
	}
	var out []repo.Deletion
	for _, s := range segs {
		del := s.Partial && (complete[s.Name] || s.EndLSN < longest[s.Name])
		if !del && known {
			if n, ok := segmentNumber(s.Name, size); ok && (n+1)*size <= uint64(start) {
				del = true
			}
		}
		if del {
			out = append(out, repo.Deletion{Kind: repo.KindWAL, Key: s.Key, Size: s.Size})
		}
	}
	return out
}

// staleOplog returns the oplog batches that end before the anchor's start
// position.
func staleOplog(batches []repo.OplogBatch, anchor *repo.Snapshot) []repo.Deletion {
	if anchor == nil {
		return nil
	}
	start, ok := oplogTS(anchor.StartPosition)
	if !ok {
		return nil // a standalone server's snapshot: no oplog to keep or delete
	}
	var out []repo.Deletion
	for _, b := range batches {
		if b.Last.Less(start) {
			out = append(out, repo.Deletion{Kind: repo.KindOplog, Key: b.Key, Size: b.Size})
		}
	}
	return out
}

// segmentNumber reads a WAL file name's segment number for a segment
// size.
func segmentNumber(name string, size uint64) (uint64, bool) {
	if len(name) != 24 || size == 0 || size > 1<<32 {
		return 0, false
	}
	logID, err1 := strconv.ParseUint(name[8:16], 16, 32)
	segID, err2 := strconv.ParseUint(name[16:24], 16, 32)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return logID*((1<<32)/size) + segID, true
}

// lsnOf reads a snapshot's LSN, X/Y in hex.
func lsnOf(s string) (repo.LSN, bool) {
	hi, lo, ok := strings.Cut(s, "/")
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if !ok || err1 != nil || err2 != nil {
		return 0, false
	}
	return repo.LSN(h<<32 | l), true
}

// oplogTS reads an oplog position, seconds:increment.
func oplogTS(s string) (repo.OplogTS, bool) {
	t, i, ok := strings.Cut(s, ":")
	ts, err1 := strconv.ParseUint(t, 10, 32)
	inc, err2 := strconv.ParseUint(i, 10, 32)
	if !ok || err1 != nil || err2 != nil {
		return repo.OplogTS{}, false
	}
	return repo.OplogTS{T: uint32(ts), I: uint32(inc)}, true // #nosec G115 -- parsed as 32-bit numbers
}
