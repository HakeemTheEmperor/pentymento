// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// oplogFile is the name mongorestore --oplogReplay looks for at the top
// of the directory it restores.
const oplogFile = "oplog.bson"

// staged is one captured oplog entry: where it is in the oplog and when
// the primary wrote it.
type staged struct {
	raw  bson.Raw
	ts   bson.Timestamp
	wall time.Time
}

// splitBatch splits a stored oplog batch, BSON documents one after another,
// into its entries.
func splitBatch(data []byte) ([]staged, error) {
	var out []staged
	for len(data) > 0 {
		if len(data) < 5 {
			return nil, errors.New("an oplog batch ends inside an entry")
		}
		n := int(binary.LittleEndian.Uint32(data))
		if n < 5 || n > len(data) {
			return nil, fmt.Errorf("an oplog entry of %d bytes does not fit in the %d bytes left of its batch", n, len(data))
		}
		raw := bson.Raw(data[:n])
		if err := raw.Validate(); err != nil {
			return nil, fmt.Errorf("an oplog entry is not valid BSON: %w", err)
		}
		sec, inc, ok := raw.Lookup("ts").TimestampOK()
		if !ok {
			return nil, errors.New("an oplog entry has no timestamp")
		}
		e := staged{raw: raw, ts: bson.Timestamp{T: sec, I: inc}}
		if ms, ok := raw.Lookup("wall").DateTimeOK(); ok {
			e.wall = time.UnixMilli(ms).UTC()
		} else {
			e.wall = time.Unix(int64(sec), 0).UTC() // entries from before MongoDB 3.6
		}
		out = append(out, e)
		data = data[n:]
	}
	return out, nil
}

// stopsAt reports whether replay to p stops before e: e was written at
// or after the point's time, or is the point's oplog entry or later.
func stopsAt(p engine.Point, stop bson.Timestamp, e staged) bool {
	if p.End {
		return false // replay all of it
	}
	if !p.Time.IsZero() {
		return !e.wall.Before(p.Time)
	}
	return !e.ts.Before(stop)
}

// next is the oplog timestamp just after ts.
func next(ts bson.Timestamp) bson.Timestamp {
	if ts.I == 1<<32-1 {
		return bson.Timestamp{T: ts.T + 1}
	}
	return bson.Timestamp{T: ts.T, I: ts.I + 1}
}

// pointStop reads the oplog entry a point stops before, for a point given
// as a position; a time point has none.
func pointStop(p engine.Point) (bson.Timestamp, error) {
	switch {
	case p.XID != "":
		return bson.Timestamp{}, &msg.Error{Code: msg.ExitUsage, Message: msg.Message{Level: msg.LevelFailed,
			Fact: "MongoDB has no transaction IDs to restore to", Next: "restore to a time with --at"}}
	case p.Before != "":
		return ParsePosition(p.Before)
	}
	return bson.Timestamp{}, nil
}

// stageOplog writes the stored oplog entries after the snapshot's end and
// before the point to dir/oplog.bson, in oplog order, each once. It
// returns the last entry written, if any, and the entry replay stops
// before: the first one at or after the point, or, when every stored
// entry is before it, the position after the last.
func stageOplog(ctx context.Context, req engine.RestoreRequest, dir string) (last *staged, limit bson.Timestamp, err error) {
	end, err := ParsePosition(req.Backup.End)
	if err != nil {
		return nil, limit, fmt.Errorf("the snapshot's end: %w", err)
	}
	stop, err := pointStop(req.Point)
	if err != nil {
		return nil, limit, err
	}
	names, err := req.Logs.Names(ctx, req.Backup.End, req.Point.Before)
	if err != nil {
		return nil, limit, err
	}
	f, err := os.OpenFile(filepath.Join(dir, oplogFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- pentym's own temporary directory
	if err != nil {
		return nil, limit, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	w := bufio.NewWriter(f)
	after := end // entries up to here are in the snapshot or written already
	found := false
	for _, name := range names {
		data, err := req.Logs.Segment(ctx, name)
		if err != nil {
			return nil, limit, err
		}
		es, err := splitBatch(data)
		if err != nil {
			return nil, limit, fmt.Errorf("oplog batch %s: %w", name, err)
		}
		for i := range es {
			e := es[i]
			if !e.ts.After(after) {
				continue
			}
			if stopsAt(req.Point, stop, e) {
				limit, found = e.ts, true
				break
			}
			if _, err := w.Write(e.raw); err != nil {
				return nil, limit, err
			}
			after, last = e.ts, &e
		}
		if found {
			break
		}
	}
	if !found {
		limit = next(after)
	}
	return last, limit, w.Flush()
}

// replay applies the stored oplog from the snapshot's end to just before
// req.Point to the side instance (SDD 6.4 step 5): the entries are staged
// in a private directory under req.WorkDir, then replayed with
// mongorestore --oplogReplay --oplogLimit, which applies only entries
// before the limit. It returns where replay stopped.
func (e *Engine) replay(ctx context.Context, c instance.Conn, req engine.RestoreRequest) (*engine.Reached, error) {
	if req.Logs == nil {
		return nil, errors.New("restoring to a point needs the stored oplog")
	}
	if req.WorkDir == "" {
		return nil, errors.New("restoring to a point needs a work directory to stage the oplog in")
	}
	dir, err := os.MkdirTemp(req.WorkDir, "oplog-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	last, limit, err := stageOplog(ctx, req, dir)
	if err != nil {
		return nil, err
	}
	if last == nil {
		// The snapshot already ends just before the point.
		return &engine.Reached{Position: req.Backup.End}, nil
	}
	if err := e.mongorestore(ctx, c, nil, "--stopOnError", "--oplogReplay", "--oplogLimit="+string(Position(limit)), "--dir="+dir); err != nil {
		return nil, fmt.Errorf("replay the oplog: %w", err)
	}
	return &engine.Reached{Position: Position(last.ts), Time: last.wall}, nil
}
