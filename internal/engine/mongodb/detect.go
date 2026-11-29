// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

// Event types MongoDB event detection reports (PRD 7.4): the oplog's
// command names, and a burst of deletes.
const (
	EventDrop         = "drop"
	EventDropDatabase = "dropDatabase"
	EventRename       = "renameCollection"
	EventBulkDelete   = "bulk delete"
)

// Bulk deletes (PRD 7.4): BurstDeletes deletes on one collection, each
// within BurstGap of the one before, are one bulk delete.
const (
	BurstDeletes = 1000
	BurstGap     = 10 * time.Second
)

const (
	// maxApplyOpsDepth bounds applyOps inside applyOps; the server allows
	// no nesting deeper than this either.
	maxApplyOpsDepth = 16
	// ttlTimeout bounds asking the server whether a collection expires
	// documents.
	ttlTimeout = 10 * time.Second
)

// oplogOp is one operation in an oplog entry: the entry itself, or one of
// the operations in its applyOps.
type oplogOp struct {
	kind string // "i", "u", "d", "c", "n"
	ns   string
	// cmd is a command's name, the first field of its o; arg is its value.
	cmd string
	arg bson.RawValue
	o   bson.Raw
}

// detEntry is an oplog entry as event detection reads it.
type detEntry struct {
	ts   bson.Timestamp
	wall time.Time
	ops  []oplogOp
}

// parseEntry reads an oplog entry, with the operations of applyOps
// (transactions, batched deletes) in place of the applyOps command.
func parseEntry(raw bson.Raw) (*detEntry, error) {
	if err := raw.Validate(); err != nil {
		return nil, fmt.Errorf("an oplog entry is not a BSON document: %w", err)
	}
	sec, inc, ok := raw.Lookup("ts").TimestampOK()
	if !ok {
		return nil, errors.New("an oplog entry has no timestamp")
	}
	e := &detEntry{ts: bson.Timestamp{T: sec, I: inc}}
	if w, ok := raw.Lookup("wall").DateTimeOK(); ok {
		e.wall = time.UnixMilli(w).UTC()
	} else {
		e.wall = time.Unix(int64(sec), 0).UTC()
	}
	if err := flatten(raw, 0, &e.ops); err != nil {
		return nil, err
	}
	return e, nil
}

func flatten(raw bson.Raw, depth int, into *[]oplogOp) error {
	kind, _ := raw.Lookup("op").StringValueOK()
	ns, _ := raw.Lookup("ns").StringValueOK()
	op := oplogOp{kind: kind, ns: ns}
	if o, ok := raw.Lookup("o").DocumentOK(); ok {
		op.o = o
		if kind == "c" {
			if first, err := o.IndexErr(0); err == nil {
				op.cmd, op.arg = first.Key(), first.Value()
			}
		}
	}
	if op.cmd != "applyOps" {
		*into = append(*into, op)
		return nil
	}
	if depth >= maxApplyOpsDepth {
		return errors.New("an oplog entry nests applyOps too deeply")
	}
	arr, ok := op.arg.ArrayOK()
	if !ok {
		return errors.New("an oplog entry's applyOps is not an array")
	}
	vals, err := arr.Values()
	if err != nil {
		return fmt.Errorf("an oplog entry's applyOps is not understood: %w", err)
	}
	for _, v := range vals {
		d, ok := v.DocumentOK()
		if !ok {
			return errors.New("an oplog entry's applyOps holds something other than operations")
		}
		if err := flatten(d, depth+1, into); err != nil {
			return err
		}
	}
	return nil
}

// splitNS splits a namespace into its database and collection.
func splitNS(ns string) (db, coll string) {
	db, coll, _ = strings.Cut(ns, ".")
	return db, coll
}

// userCollection returns the collection a namespace's events are about:
// a time-series collection for its buckets, and nothing (false) for
// pentym's own concerns: the local and config databases, system
// collections, and the temporary collections of $out and mapReduce.
func userCollection(db, coll string) (string, bool) {
	if db == "" || coll == "" || db == "local" || db == "config" {
		return "", false
	}
	if b, ok := strings.CutPrefix(coll, "system.buckets."); ok {
		return b, b != ""
	}
	if strings.HasPrefix(coll, "system.") || temporary(coll) {
		return "", false
	}
	return coll, true
}

// temporary reports whether a collection is one aggregation's $out or
// mapReduce writes before renaming it over its output.
func temporary(coll string) bool {
	return strings.HasPrefix(coll, "tmp.agg_out.") || strings.HasPrefix(coll, "tmp.mr.")
}

// renameTemporary reports whether a collection is the one a rename
// between databases copies into before renaming it over its target, named
// tmpXXXXX.renameCollection.
func renameTemporary(coll string) bool {
	return strings.HasPrefix(coll, "tmp") && strings.HasSuffix(coll, ".renameCollection")
}

// dropRun is collection drops in one database not yet followed by
// anything else in it: a dropDatabase writes one per collection before
// its own entry.
type dropRun struct {
	first   bson.Timestamp
	wall    time.Time
	pending []engine.Event
}

// burst is deletes on one collection, each within BurstGap of the last.
type burst struct {
	first    bson.Timestamp
	wall     time.Time
	last     time.Time
	count    int
	reported bool
}

// detector finds destructive events in the oplog as capture reads it (SDD
// 6.3). It runs in capture's goroutine. Collection drops are held until
// something else happens in their database or a batch is stored, so a
// dropDatabase is one event, at its first collection drop. A burst is
// reported once it reaches BurstDeletes, at its first delete, unless the
// collection expires documents itself (a TTL index, or a time-series
// collection's expireAfterSeconds). What it holds is lost when capture
// restarts, so a burst split by a restart is counted afresh.
type detector struct {
	target string
	sink   engine.LogSink
	log    *slog.Logger
	// expires reports whether a collection expires documents itself.
	expires func(ctx context.Context, db, coll string) (bool, error)

	runs      map[string]*dropRun
	bursts    map[string]*burst
	lastPrune time.Time
}

func newDetector(target string, sink engine.LogSink, log *slog.Logger, expires func(context.Context, string, string) (bool, error)) *detector {
	return &detector{target: target, sink: sink, log: log, expires: expires,
		runs: map[string]*dropRun{}, bursts: map[string]*burst{}}
}

// entry reads the next oplog entry. Detection never stops capture: an
// entry it does not understand is logged and skipped.
func (d *detector) entry(ctx context.Context, raw bson.Raw) {
	e, err := parseEntry(raw)
	if err != nil {
		d.log.Warn("cannot read an oplog entry for event detection; it is stored, but events in it are not detected",
			"target", d.target, "error", err.Error())
		return
	}
	for _, op := range e.ops {
		d.op(ctx, e, op)
	}
	d.prune(e.wall)
}

func (d *detector) op(ctx context.Context, e *detEntry, op oplogOp) {
	db, coll := splitNS(op.ns)
	switch {
	case op.kind == "c" && op.cmd == "drop":
		name, _ := op.arg.StringValueOK()
		d.drop(e, db, name)
		return
	case op.kind == "c" && op.cmd == "dropDatabase":
		d.dropDatabase(ctx, e, db)
		return
	}
	// Anything else in a database ends its run of drops, but for the
	// views catalog, which a view's drop and a dropDatabase change.
	if r := d.runs[db]; r != nil && coll != "system.views" {
		delete(d.runs, db)
		d.emitAll(ctx, r.pending)
	}
	switch {
	case op.kind == "d":
		d.delete(ctx, e, db, coll)
	case op.kind == "c" && op.cmd == "renameCollection":
		d.rename(ctx, e, op)
	}
}

func (d *detector) drop(e *detEntry, db, coll string) {
	r := d.runs[db]
	if r == nil {
		r = &dropRun{first: e.ts, wall: e.wall}
		d.runs[db] = r
	}
	name, ok := userCollection(db, coll)
	if !ok {
		return
	}
	ev := engine.Event{Type: EventDrop, Object: db + "." + name, Position: Position(e.ts), Time: e.wall}
	for _, p := range r.pending {
		if p.Object == ev.Object {
			return // a time-series collection: its view and its buckets
		}
	}
	r.pending = append(r.pending, ev)
}

func (d *detector) dropDatabase(ctx context.Context, e *detEntry, db string) {
	at, wall := e.ts, e.wall
	if r := d.runs[db]; r != nil {
		at, wall = r.first, r.wall
		delete(d.runs, db)
	}
	if db == "" || db == "local" || db == "config" {
		return
	}
	d.emit(ctx, engine.Event{Type: EventDropDatabase, Object: db, Position: Position(at), Time: wall})
}

func (d *detector) rename(ctx context.Context, e *detEntry, op oplogOp) {
	from, _ := op.arg.StringValueOK()
	to, _ := op.o.Lookup("to").StringValueOK()
	fdb, fcoll := splitNS(from)
	if temporary(fcoll) {
		return // $out or mapReduce replacing its output
	}
	if name, ok := userCollection(fdb, fcoll); ok && !renameTemporary(fcoll) {
		d.emit(ctx, engine.Event{Type: EventRename, Object: fdb + "." + name, Position: Position(e.ts), Time: e.wall})
	}
	// The collection renamed over, if there was one, is dropped.
	// It is the dropped collection's UUID, or true; false or absent when
	// nothing was renamed over.
	if dt := op.o.Lookup("dropTarget"); dt.Type != 0 && (dt.Type != bson.TypeBoolean || dt.Boolean()) {
		tdb, tcoll := splitNS(to)
		if name, ok := userCollection(tdb, tcoll); ok {
			d.emit(ctx, engine.Event{Type: EventDrop, Object: tdb + "." + name, Position: Position(e.ts), Time: e.wall})
		}
	}
}

func (d *detector) delete(ctx context.Context, e *detEntry, db, coll string) {
	name, ok := userCollection(db, coll)
	if !ok {
		return
	}
	ns := db + "." + name
	b := d.bursts[ns]
	if b == nil || e.wall.Sub(b.last) > BurstGap {
		b = &burst{first: e.ts, wall: e.wall}
		d.bursts[ns] = b
	}
	b.last = e.wall
	b.count++
	if b.count < BurstDeletes || b.reported {
		return
	}
	b.reported = true
	if d.expires != nil {
		ctx, cancel := context.WithTimeout(ctx, ttlTimeout)
		ttl, err := d.expires(ctx, db, coll)
		cancel()
		if err != nil {
			d.log.Warn("cannot tell whether a collection expires documents itself; its burst of deletes is reported",
				"target", d.target, "collection", ns, "error", err.Error())
		} else if ttl {
			return
		}
	}
	d.emit(ctx, engine.Event{Type: EventBulkDelete, Object: ns, Position: Position(b.first), Time: b.wall})
}

// prune forgets bursts that ended, so memory stays bounded by the
// collections deleted from recently.
func (d *detector) prune(now time.Time) {
	if now.Sub(d.lastPrune) < BurstGap {
		return
	}
	d.lastPrune = now
	for ns, b := range d.bursts {
		if now.Sub(b.last) > BurstGap {
			delete(d.bursts, ns)
		}
	}
}

// flush records the drops held so far, before the batch holding them is
// stored: once it is, capture does not read them again. A dropDatabase
// that follows still starts at its first drop.
func (d *detector) flush(ctx context.Context) {
	for _, r := range d.runs {
		p := r.pending
		r.pending = nil
		d.emitAll(ctx, p)
	}
}

func (d *detector) emitAll(ctx context.Context, evs []engine.Event) {
	for _, e := range evs {
		d.emit(ctx, e)
	}
}

func (d *detector) emit(ctx context.Context, e engine.Event) {
	d.log.Warn("destructive event detected", "target", d.target, "type", e.Type, "object", e.Object,
		"position", string(e.Position), "time", e.Time)
	if err := d.sink.Event(ctx, e); err != nil {
		d.log.Error("cannot record a destructive event", "target", d.target, "type", e.Type, "object", e.Object, "error", err.Error())
	}
}

// expiresDocs reports whether a collection expires documents itself: it
// has a TTL index, or it is a time-series collection with
// expireAfterSeconds. It reads as the backup user, whose backup role can
// list every collection and index.
func (s *session) expiresDocs(ctx context.Context, db, coll string) (bool, error) {
	if b, ok := strings.CutPrefix(coll, "system.buckets."); ok {
		specs, err := s.client.Database(db).ListCollectionSpecifications(ctx, bson.D{{Key: "name", Value: b}})
		if err != nil {
			return false, err
		}
		for _, sp := range specs {
			if sp.Options.Lookup("expireAfterSeconds").Type != 0 {
				return true, nil
			}
		}
		coll = b
	}
	cur, err := s.client.Database(db).Collection(coll).Indexes().List(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = cur.Close(context.WithoutCancel(ctx)) }()
	for cur.Next(ctx) {
		if cur.Current.Lookup("expireAfterSeconds").Type != 0 {
			return true, nil
		}
	}
	return false, cur.Err()
}

// startDetection starts event detection for capture. The backup user's
// session, for the TTL check, is opened when first needed; stop closes it.
func (e *Engine) startDetection(t engine.Target, sink engine.LogSink) (*detector, func()) {
	var s *session
	expires := func(ctx context.Context, db, coll string) (bool, error) {
		if s == nil {
			var err error
			if s, err = e.connect(ctx, t); err != nil {
				s = nil
				return false, err
			}
		}
		return s.expiresDocs(ctx, db, coll)
	}
	d := newDetector(t.Name, sink, e.logger(), expires)
	return d, func() {
		if s != nil {
			s.close(context.Background())
		}
	}
}
