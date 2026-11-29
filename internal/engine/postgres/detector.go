// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres/walrec"
)

// Bounds on what the detector holds in memory, and how far it looks.
const (
	maxCachedCatalogs = 8
	// maxLook bounds how many stored snapshots a lookup reads to find one
	// whose database was read on the right side of a commit.
	maxLook = 8
	// postMargin is how long after a commit's time its database must have
	// been read for the read to show the commit: a commit takes its time a
	// moment before it becomes visible.
	postMargin = time.Second
	// maxPendingDrops bounds database drops waiting for their commit.
	maxPendingDrops = 1024
)

// detector finds destructive events in WAL as capture streams it (SDD
// 6.3), with the catalog timeline it keeps in the store: every interval,
// and whenever a commit needs the catalog as it is after it, it reads the
// catalog and stores it if it changed.
type detector struct {
	target  string
	sink    engine.LogSink
	store   engine.CatalogStore
	read    func(context.Context) (*Catalog, error)
	log     *slog.Logger
	segSize uint64
	// from is where capture starts: the checkpoint, or where the slot
	// began holding WAL. Replication streams from the start of its
	// segment, so commits before it come too: those before a checkpoint
	// were detected when first captured, and those before the slot was
	// created were made before pentym watched, with no catalog timeline
	// yet to name what they dropped. Commits before from are not events.
	from uint64

	dec   *walrec.Decoder
	off   bool
	drops map[uint32]*walrec.DatabaseDrop

	mu     sync.Mutex
	times  []time.Time // stored snapshots, oldest first
	cache  map[time.Time]*Catalog
	stored [32]byte // the newest stored snapshot's content digest
}

func newDetector(target string, sink engine.LogSink, store engine.CatalogStore, read func(context.Context) (*Catalog, error), log *slog.Logger, segSize uint64) *detector {
	return &detector{target: target, sink: sink, store: store, read: read, log: log, segSize: segSize,
		drops: map[uint32]*walrec.DatabaseDrop{}, cache: map[time.Time]*Catalog{}}
}

// load reads the stored timeline's times, and the newest snapshot's
// digest so an unchanged catalog is not stored again.
func (d *detector) load(ctx context.Context) error {
	times, err := d.store.CatalogTimes(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.times = times
	d.mu.Unlock()
	if len(times) == 0 {
		return nil
	}
	c, err := d.snapshot(ctx, times[len(times)-1])
	if err != nil {
		return err
	}
	_, digest, err := c.encode()
	d.mu.Lock()
	d.stored = digest
	d.mu.Unlock()
	return err
}

// snapshot returns a stored snapshot, through a small cache.
func (d *detector) snapshot(ctx context.Context, at time.Time) (*Catalog, error) {
	d.mu.Lock()
	c := d.cache[at]
	d.mu.Unlock()
	if c != nil {
		return c, nil
	}
	data, err := d.store.Catalog(ctx, at)
	if err != nil {
		return nil, err
	}
	if c, err = decodeCatalog(data); err != nil {
		return nil, err
	}
	d.remember(at, c)
	return c, nil
}

func (d *detector) remember(at time.Time, c *Catalog) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.cache) >= maxCachedCatalogs {
		oldest := at
		for t := range d.cache {
			if t.Before(oldest) {
				oldest = t
			}
		}
		delete(d.cache, oldest)
	}
	d.cache[at] = c
}

// refresh reads the catalog, stores it if it changed since the newest
// stored snapshot, and returns it.
func (d *detector) refresh(ctx context.Context) (*Catalog, error) {
	c, err := d.read(ctx)
	if err != nil {
		return nil, err
	}
	data, digest, err := c.encode()
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	changed := digest != d.stored
	d.mu.Unlock()
	if changed {
		if err := d.store.PutCatalog(ctx, c.Time, data); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.stored = digest
		i := sort.Search(len(d.times), func(i int) bool { return !d.times[i].Before(c.Time) })
		if i == len(d.times) || !d.times[i].Equal(c.Time) {
			d.times = append(d.times, time.Time{})
			copy(d.times[i+1:], d.times[i:])
			d.times[i] = c.Time
		}
		d.mu.Unlock()
	}
	d.remember(c.Time, c)
	return c, nil
}

// loop refreshes the timeline at once, then every interval, until ctx
// ends.
func (d *detector) loop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := d.refresh(ctx); err != nil && ctx.Err() == nil {
			d.log.Warn("cannot read the catalog for event detection", "target", d.target, "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// before returns the newest snapshot that shows database db (0: the list
// of databases) as it was at or before at, or nil. A snapshot begun before
// at can have read db after it, so the database's own read time decides.
func (d *detector) before(ctx context.Context, at time.Time, db uint32) *Catalog {
	d.mu.Lock()
	times := append([]time.Time(nil), d.times...)
	d.mu.Unlock()
	i := sort.Search(len(times), func(i int) bool { return times[i].After(at) })
	for j := i - 1; j >= 0 && j >= i-maxLook; j-- {
		c, err := d.snapshot(ctx, times[j])
		if err != nil {
			d.log.Warn("cannot read the catalog timeline", "target", d.target, "error", err.Error())
			return nil
		}
		if db == 0 || !c.readAt(db).After(at) {
			return c
		}
	}
	return nil
}

// after returns the oldest snapshot that read database db at least
// postMargin after at, so it shows a commit made at at. With none stored,
// it reads the catalog now, and once more if that read came too soon.
func (d *detector) after(ctx context.Context, at time.Time, db uint32) *Catalog {
	need := at.Add(postMargin)
	d.mu.Lock()
	times := append([]time.Time(nil), d.times...)
	d.mu.Unlock()
	i := sort.Search(len(times), func(i int) bool { return times[i].After(at) })
	for j := i; j < len(times) && j < i+maxLook; j++ {
		c, err := d.snapshot(ctx, times[j])
		if err == nil && !c.readAt(db).Before(need) {
			return c
		}
	}
	c, err := d.refresh(ctx)
	if err == nil {
		if wait := need.Sub(c.readAt(db)); wait > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(min(wait, postMargin)):
			}
			c, err = d.refresh(ctx)
		}
	}
	if err != nil {
		d.log.Warn("cannot read the catalog after a commit; a TRUNCATE in it is reported unconfirmed", "target", d.target, "error", err.Error())
		return nil
	}
	return c
}

// feed decodes the next WAL capture received, starting at start, and
// records the events it finds. Detection never stops capture: problems
// are logged, and WAL from a Postgres version it does not know turns it
// off.
func (d *detector) feed(ctx context.Context, start uint64, data []byte) {
	if d.off {
		return
	}
	if d.dec == nil || d.dec.Pos() != start {
		// A new stream: decode from its first page boundary.
		if skip := (walrec.BlockSize - start%walrec.BlockSize) % walrec.BlockSize; skip > 0 {
			if uint64(len(data)) <= skip {
				d.dec = nil
				return
			}
			data, start = data[skip:], start+skip
		}
		dec, err := walrec.NewDecoder(start, d.segSize, nil)
		if err != nil {
			d.log.Warn("event detection is off", "target", d.target, "error", err.Error())
			d.off = true
			return
		}
		d.dec = dec
	}
	recs, err := d.dec.Write(data)
	var dmg *walrec.Damage
	switch {
	case errors.Is(err, walrec.ErrVersion):
		d.log.Error("event detection is off: the WAL is in a format pentym does not read", "target", d.target, "error", err.Error())
		d.off = true
	case errors.As(err, &dmg):
		d.log.Warn("event detection skipped WAL it could not read", "target", d.target, "error", err.Error())
	}
	for _, r := range recs {
		d.handle(ctx, r)
	}
}

func (d *detector) handle(ctx context.Context, r walrec.Record) {
	switch {
	case walrec.IsDatabaseDrop(r):
		dd, err := walrec.ParseDatabaseDrop(r)
		if err != nil {
			d.log.Warn("event detection skipped a database drop it could not read", "target", d.target, "error", err.Error())
			return
		}
		if len(d.drops) < maxPendingDrops {
			d.drops[dd.XID] = dd
		}
	case walrec.IsAbort(r):
		delete(d.drops, r.XID)
	case walrec.IsCommit(r):
		c, err := walrec.ParseCommit(r)
		if err != nil {
			d.log.Warn("event detection skipped a commit it could not read", "target", d.target, "error", err.Error())
			return
		}
		d.commit(ctx, c)
	}
}

func (d *detector) commit(ctx context.Context, c *walrec.Commit) {
	dd, dbDrop := d.drops[c.XID]
	if dbDrop {
		delete(d.drops, c.XID)
	}
	if c.LSN < d.from {
		return
	}
	if !dbDrop && len(c.Dropped) == 0 && len(c.Stats) == 0 {
		return // nearly every commit: it removes nothing
	}
	if dbDrop {
		d.emit(ctx, DatabaseDropEvent(dd, c, d.before(ctx, c.Time, 0)))
	}
	if len(c.Dropped) == 0 && len(c.Stats) == 0 {
		return
	}
	det := ClassifyCommit(c, d.before(ctx, c.Time, c.Database))
	for _, e := range det.Events {
		d.emit(ctx, e)
	}
	if len(det.Candidates) == 0 {
		return
	}
	post := d.after(ctx, c.Time, c.Database)
	for _, cand := range det.Candidates {
		if e := ConfirmTruncate(cand, post); e != nil {
			d.emit(ctx, *e)
		}
	}
}

func (d *detector) emit(ctx context.Context, e engine.Event) {
	d.log.Warn("destructive event detected", "target", d.target, "type", e.Type, "object", e.Object,
		"database", e.Database, "xid", e.XID, "position", string(e.Position), "time", e.Time)
	if err := d.sink.Event(ctx, e); err != nil {
		d.log.Error("cannot record a destructive event", "target", d.target, "type", e.Type, "object", e.Object, "error", err.Error())
	}
}

// detection is event detection running beside capture.
type detection struct {
	d      *detector
	cancel context.CancelFunc
	done   chan struct{}
}

func (x *detection) detector() *detector {
	if x == nil {
		return nil
	}
	return x.d
}

func (x *detection) stop() {
	x.cancel()
	<-x.done
}

// startDetection starts event detection for capture when the sink keeps a
// catalog timeline; without one it is off.
func (e *Engine) startDetection(ctx context.Context, t engine.Target, sink engine.LogSink, segSize, from uint64) *detection {
	store, ok := sink.(engine.CatalogStore)
	if !ok {
		return nil
	}
	read := func(ctx context.Context) (*Catalog, error) { return e.readCatalog(ctx, t) }
	d := newDetector(t.Name, sink, store, read, e.logger(), segSize)
	d.from = from
	if err := d.load(ctx); err != nil {
		e.logger().Warn("cannot read the catalog timeline; events found before the next catalog read are unnamed",
			"target", t.Name, "error", err.Error())
	}
	every := e.CatalogEvery
	if every <= 0 {
		every = CatalogInterval
	}
	lctx, cancel := context.WithCancel(ctx)
	x := &detection{d: d, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(x.done)
		d.loop(lctx, every)
	}()
	return x
}
