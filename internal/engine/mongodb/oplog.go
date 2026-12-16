// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// Batch limits and timings for oplog capture (PRD 9.1): a batch is stored
// after FlushInterval, BatchBytes or BatchEntries, whichever comes first.
const (
	FlushInterval = 10 * time.Second
	BatchBytes    = 16 << 20
	BatchEntries  = 10000
	// awaitWake bounds a wait for new entries, so timers and a stop are
	// noticed quickly.
	awaitWake = 500 * time.Millisecond
	// majorityWake is how often capture asks for the majority commit point
	// while it waits for one.
	majorityWake = 50 * time.Millisecond
	// flushTimeout bounds, on a stop, finishing what is being stored and
	// storing the last batch.
	flushTimeout = 20 * time.Second
)

// codeCappedPositionLost is the server's error when the oplog was deleted
// at the position a read stood on: it rolled past an open cursor, or the
// server removed old entries in the background while a scan read them.
const codeCappedPositionLost = 136

// positionLost reports whether err is codeCappedPositionLost.
func positionLost(err error) bool {
	var se mongo.ServerError
	return errors.As(err, &se) && se.HasErrorCode(codeCappedPositionLost)
}

// oplogEndTries bounds reading an end of the oplog while the server
// deletes old entries under the read.
const oplogEndTries = 5

// maxWindowEstimate caps the window estimated for an oplog that is not
// full: a young one fills too slowly to say more than that it is long.
const maxWindowEstimate = 30 * 24 * time.Hour

// OplogObserver receives oplog entries as they arrive, before they are
// stored: the event detector (SDD 6.3) plugs in here. The entry is only
// valid during the call.
type OplogObserver interface {
	Entry(entry bson.Raw)
}

// errStandalone means a server has no oplog to capture.
var errStandalone = fmt.Errorf("a standalone MongoDB server has no oplog to capture; point-in-time recovery needs a replica set: %w", errors.ErrUnsupported)

func (e *Engine) logger() *slog.Logger {
	if e.Logger == nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return e.Logger
}

// captureCred is the user capture connects as: the replication
// credential, or the backup credential when none is set.
func captureCred(t engine.Target) (config.Credential, error) {
	c := t.Config.Credentials.CaptureCredential()
	if c.User == "" && !x509(targetURI(t.Config)) {
		return c, &msg.Error{Code: msg.ExitConfig, Message: msg.Message{
			Level: msg.LevelFailed, Target: t.Name,
			Fact: "no user configured for oplog capture (credentials.replication.user or credentials.backup.user)",
			Next: "set targets." + t.Name + ".credentials.backup.user in the config, or authenticate with a client certificate (authMechanism=MONGODB-X509 in uri)",
		}}
	}
	return c, nil
}

// ParsePosition reads a log position written by Position.
func ParsePosition(p engine.Position) (bson.Timestamp, error) {
	t, i, ok := strings.Cut(string(p), ":")
	ts, err1 := strconv.ParseUint(t, 10, 32)
	inc, err2 := strconv.ParseUint(i, 10, 32)
	if !ok || err1 != nil || err2 != nil {
		return bson.Timestamp{}, fmt.Errorf("oplog position %q is not understood", p)
	}
	return bson.Timestamp{T: uint32(ts), I: uint32(inc)}, nil // #nosec G115 -- parsed as 32-bit numbers
}

// captureSession connects as the capture user to a replica set member.
func (e *Engine) captureSession(ctx context.Context, t engine.Target) (*session, error) {
	cred, err := captureCred(t)
	if err != nil {
		return nil, err
	}
	s, err := e.connectAs(ctx, t, cred)
	if err != nil {
		return nil, err
	}
	switch {
	case s.hello.sharded():
		s.close(ctx)
		return nil, errors.New("target " + t.Name + " is a sharded cluster, which pentym does not capture")
	case !s.hello.replicaSet():
		s.close(ctx)
		return nil, errStandalone
	}
	return s, nil
}

// oplog returns the replica set's oplog. The server ignores read concern
// on the local database, so capture keeps to the majority commit point
// itself (see majority).
func (s *session) oplog() *mongo.Collection {
	return s.client.Database("local").Collection("oplog.rs")
}

// majority returns the replica set's majority commit point: the newest
// oplog entry a majority of members has written, which a failover cannot
// roll back. Capture stores no entry after it.
func (s *session) majority(ctx context.Context) (bson.Timestamp, error) {
	var h struct {
		LastWrite struct {
			MajorityOpTime struct {
				TS bson.Timestamp `bson:"ts"`
			} `bson:"majorityOpTime"`
		} `bson:"lastWrite"`
	}
	if err := s.client.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&h); err != nil {
		return bson.Timestamp{}, fmt.Errorf("read the majority commit point: %w", err)
	}
	if h.LastWrite.MajorityOpTime.TS.IsZero() {
		return bson.Timestamp{}, errors.New("the server does not report a majority commit point")
	}
	return h.LastWrite.MajorityOpTime.TS, nil
}

// oplogEnd returns the timestamp of the oldest (first) or newest (last)
// entry in the oplog.
func oplogEnd(ctx context.Context, oplog *mongo.Collection, first bool) (bson.Timestamp, error) {
	dir := -1
	if first {
		dir = 1
	}
	var e struct {
		TS bson.Timestamp `bson:"ts"`
	}
	var err error
	for range oplogEndTries {
		// The oldest entry can be deleted while it is read, as the server
		// removes rolled-over entries in the background: read the new
		// oldest.
		err = oplog.FindOne(ctx, bson.D{}, options.FindOne().
			SetSort(bson.D{{Key: "$natural", Value: dir}}).SetProjection(bson.D{{Key: "ts", Value: 1}})).Decode(&e)
		if !positionLost(err) {
			break
		}
	}
	if errors.Is(err, mongo.ErrNoDocuments) {
		return e.TS, errors.New("the oplog is empty")
	}
	if err != nil {
		return e.TS, fmt.Errorf("read the oplog: %w", err)
	}
	return e.TS, nil
}

// describe formats an oplog timestamp for a message: its time and
// position.
func describe(ts bson.Timestamp) string {
	return time.Unix(int64(ts.T), 0).UTC().Format(time.RFC3339) + " (" + string(Position(ts)) + ")"
}

// DetectGap reports whether the oplog still holds everything since a
// checkpoint: not if its oldest entry is newer than the checkpoint, when
// the oplog rolled over (PRD 7.3).
func (e *Engine) DetectGap(ctx context.Context, t engine.Target, checkpoint engine.Position) (*engine.Gap, error) {
	if checkpoint == "" {
		return nil, nil
	}
	cp, err := ParsePosition(checkpoint)
	if err != nil {
		return nil, err
	}
	s, err := e.captureSession(ctx, t)
	if err != nil {
		return nil, err
	}
	defer s.close(ctx)
	oldest, err := oplogEnd(ctx, s.oplog(), true)
	if err != nil {
		return nil, err
	}
	if cp.Before(oldest) {
		return &engine.Gap{From: checkpoint, To: Position(oldest),
			Reason: "the oplog rolled over: its oldest entry, from " + describe(oldest) + ", is newer than the checkpoint, " + describe(cp)}, nil
	}
	return nil, nil
}

// LogHealth reports the newest oplog entry capture may store (the
// majority commit point) and how far back the oplog reaches, or will once
// it is full, for monitoring the oplog window (PRD 7.3).
func (e *Engine) LogHealth(ctx context.Context, t engine.Target) (*engine.LogHealth, error) {
	s, err := e.captureSession(ctx, t)
	if err != nil {
		return nil, err
	}
	defer s.close(ctx)
	oplog := s.oplog()
	oldest, err := oplogEnd(ctx, oplog, true)
	if err != nil {
		return nil, err
	}
	newest, err := oplogEnd(ctx, oplog, false)
	if err != nil {
		return nil, err
	}
	head, err := s.majority(ctx)
	if err != nil {
		return nil, err
	}
	size, limit, err := oplogSize(ctx, oplog)
	if err != nil {
		return nil, err
	}
	held := time.Duration(int64(newest.T)-int64(oldest.T)) * time.Second
	return &engine.LogHealth{Oplog: true, Head: Position(head), Window: oplogWindow(held, size, limit)}, nil
}

// oplogSize returns the bytes of entries in the oplog, and how many it may
// hold before the server removes the oldest.
func oplogSize(ctx context.Context, oplog *mongo.Collection) (size, limit int64, err error) {
	cur, err := oplog.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}},
		{{Key: "$project", Value: bson.D{{Key: "size", Value: "$storageStats.size"}, {Key: "max", Value: "$storageStats.maxSize"}}}},
	})
	if err != nil {
		return 0, 0, fmt.Errorf("read the oplog's size: %w", err)
	}
	var out []struct {
		Size int64 `bson:"size"`
		Max  int64 `bson:"max"`
	}
	if err := cur.All(ctx, &out); err != nil {
		return 0, 0, fmt.Errorf("read the oplog's size: %w", err)
	}
	if len(out) != 1 {
		return 0, 0, fmt.Errorf("read the oplog's size: the server returned %d results", len(out))
	}
	return out[0].Size, out[0].Max, nil
}

// oplogWindow is how long capture can stop before the oplog loses entries.
// A full oplog, of size bytes of at most limit, loses what is older than
// the time it holds. One that still has room, as on a new replica set or
// after it was enlarged, has lost nothing: its window is estimated from how
// fast it has filled, up to maxWindowEstimate.
func oplogWindow(held time.Duration, size, limit int64) time.Duration {
	if size <= 0 || size >= limit {
		return held
	}
	est := held.Seconds() * float64(limit) / float64(size)
	if est >= maxWindowEstimate.Seconds() {
		return max(held, maxWindowEstimate)
	}
	return time.Duration(est * float64(time.Second))
}

// batch is oplog entries waiting to be stored.
type batch struct {
	data        []byte
	entries     int
	first, last bson.Timestamp
	// started is when the first entry arrived.
	started time.Time
}

// fits reports whether an entry of n bytes fits in the batch; an empty
// batch takes any entry.
func (b *batch) fits(n int) bool { return b.entries == 0 || len(b.data)+n <= BatchBytes }

// add appends an entry.
func (b *batch) add(entry []byte, ts bson.Timestamp, now time.Time) {
	if b.entries == 0 {
		b.first, b.started = ts, now
	}
	b.data = append(b.data, entry...)
	b.last = ts
	b.entries++
}

// full reports whether the batch reached a size limit.
func (b *batch) full() bool { return b.entries >= BatchEntries || len(b.data) >= BatchBytes }

// due reports whether the batch has waited FlushInterval.
func (b *batch) due(now time.Time) bool {
	return b.entries > 0 && now.Sub(b.started) >= FlushInterval
}

// segment takes the batch as a segment to store and empties it.
func (b *batch) segment() engine.Segment {
	s := engine.Segment{
		Kind: "oplog", First: Position(b.first), Last: Position(b.last), Checkpoint: Position(b.last), Data: b.data,
	}
	*b = batch{}
	return s
}

// Capture tails the target's oplog into sink until ctx ends (SDD 6.2),
// with a tailable cursor on local.oplog.rs rather than a change stream,
// whose output mongorestore --oplogReplay cannot read. It starts after
// the checkpoint's entry, or at the majority commit point's entry when
// there is no checkpoint: storing that entry too means the stored oplog
// reaches back to a snapshot that ended at it, as one taken on a quiet
// server while capture starts does. Once the cursor is open it tells a
// sink that is an engine.CaptureStarter. Only entries a majority of the
// replica set has written are stored, so a failover never rolls back a
// stored entry. Entries are stored as they are in the oplog, BSON
// documents one after another, in batches of up to FlushInterval,
// BatchBytes or BatchEntries; the batch in progress is stored once more
// when capture stops. Destructive events in the entries are detected as
// they arrive and recorded in sink before the batch holding them is
// stored. If the checkpoint's entry is no longer in the oplog, Capture
// returns engine.ErrGap.
func (e *Engine) Capture(ctx context.Context, t engine.Target, from engine.Position, sink engine.LogSink) error {
	s, err := e.captureSession(ctx, t)
	if err != nil {
		return err
	}
	defer s.close(ctx)
	oplog := s.oplog()
	var start bson.Timestamp
	if from != "" {
		if start, err = ParsePosition(from); err != nil {
			return err
		}
	} else if start, err = s.majority(ctx); err != nil {
		return err
	}
	cur, err := oplog.Find(ctx, bson.D{{Key: "ts", Value: bson.D{{Key: "$gte", Value: start}}}},
		options.Find().SetCursorType(options.TailableAwait).SetMaxAwaitTime(awaitWake))
	if err != nil {
		if positionLost(err) {
			// The oplog was deleted where the cursor started reading: it
			// rolled past the checkpoint, and the server was still removing
			// the old entries.
			return fmt.Errorf("%w: the oplog rolled over at %s while capture opened it: %w", engine.ErrGap, describe(start), err)
		}
		return fmt.Errorf("open the oplog: %w", err)
	}
	defer func() { _ = cur.Close(context.WithoutCancel(ctx)) }()
	e.logger().Info("capturing the oplog", "target", t.Name, "from", Position(start))
	if cs, ok := sink.(engine.CaptureStarter); ok {
		// The cursor holds the oplog from start: a snapshot taken from now
		// on ends at or after start, and the stored entries continue it.
		cs.CaptureStarted(Position(start))
	}
	det, stopDetection := e.startDetection(t, sink)
	defer stopDetection()

	var b batch
	// A stop ends ctx between entries; storing a batch, and recording the
	// events in it, finishes first.
	sctx, cancel := engine.WithGrace(ctx, flushTimeout)
	defer cancel()
	store := func() error {
		if b.entries == 0 {
			return nil
		}
		// Record the events in the batch before it is stored: capture
		// does not read it again.
		det.flush(sctx)
		return sink.Segment(sctx, b.segment())
	}
	majority, err := s.majority(ctx)
	if err != nil {
		return err
	}
	first := true
	for {
		if ctx.Err() != nil {
			return store()
		}
		if b.due(time.Now()) {
			if err := store(); err != nil {
				return err
			}
		}
		if !cur.TryNext(ctx) {
			if ctx.Err() != nil {
				return store()
			}
			if err := cur.Err(); err != nil {
				if positionLost(err) {
					// The oplog rolled past the cursor: store what arrived,
					// then report the gap.
					if serr := store(); serr != nil {
						return serr
					}
					return fmt.Errorf("%w: the oplog rolled over while capture read it: %w", engine.ErrGap, err)
				}
				return fmt.Errorf("read the oplog: %w", err)
			}
			if cur.ID() == 0 {
				return errors.New("the server closed the oplog cursor")
			}
			continue
		}
		sec, inc, ok := cur.Current.Lookup("ts").TimestampOK()
		if !ok {
			return errors.New("an oplog entry has no timestamp")
		}
		ts := bson.Timestamp{T: sec, I: inc}
		if first && from != "" {
			first = false
			if !ts.Equal(start) {
				return fmt.Errorf("%w: the oplog no longer holds the checkpoint's entry, %s; its oldest is from %s", engine.ErrGap, describe(start), describe(ts))
			}
			continue // stored already
		}
		if ts.Before(start) {
			continue // before capture began
		}
		// Wait until a majority has written the entry.
		for ts.After(majority) {
			if b.due(time.Now()) {
				if err := store(); err != nil {
					return err
				}
			}
			if majority, err = s.majority(ctx); err != nil {
				if ctx.Err() != nil {
					return store()
				}
				return err
			}
			if ts.After(majority) {
				select {
				case <-ctx.Done():
					return store()
				case <-time.After(majorityWake):
				}
			}
		}
		if e.Observer != nil {
			e.Observer.Entry(cur.Current)
		}
		det.entry(sctx, cur.Current)
		if !b.fits(len(cur.Current)) {
			if err := store(); err != nil {
				return err
			}
		}
		b.add(cur.Current, ts, time.Now())
		if b.full() {
			if err := store(); err != nil {
				return err
			}
		}
	}
}
