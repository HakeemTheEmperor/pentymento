// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/chunker"
	"github.com/HakeemTheEmperor/pentymento/internal/compress"
)

// Kinds of object prune deletes.
const (
	KindSnapshot   = "snapshot"
	KindWAL        = "wal"
	KindOplog      = "oplog"
	KindEvent      = "event"
	KindCheckpoint = "checkpoint"
	KindHeartbeat  = "heartbeat"
	KindSchedule   = "schedule"
	KindPin        = "pin"
	KindVerify     = "verify"
	KindCatalog    = "catalog"
	KindJournal    = "journal"
)

// Deletion is one object prune deletes.
type Deletion struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	// Target is the target ID it belongs to, if any.
	Target string `json:"target,omitempty"`
	Size   int64  `json:"size"`
}

// ForgetSnapshot is the deletion of a snapshot's record (prune phase 1).
// Its data stays until garbage collection finds it unreferenced.
func ForgetSnapshot(s Snapshot) Deletion {
	return Deletion{Kind: KindSnapshot, Key: snapshotKey(s.ID), Target: s.Target}
}

// Delete deletes objects in order. An object already gone counts as
// deleted, so an interrupted prune can run again.
func (r *Repository) Delete(ctx context.Context, ds []Deletion) error {
	for _, d := range ds {
		if err := r.be.Delete(ctx, d.Key); err != nil && !errors.Is(err, backend.ErrNotFound) {
			return fmt.Errorf("delete %s: %w", d.Key, err)
		}
		if r.cache != nil {
			r.cache.remove(d.Key)
		}
	}
	return nil
}

// ErrIndexIncomplete means a remaining snapshot references a chunk the
// index does not list: garbage collection cannot tell which packs are in
// use, so it deletes nothing.
var ErrIndexIncomplete = errors.New("a snapshot references a chunk the index does not list")

// GCOptions configure garbage collection.
type GCOptions struct {
	// Margin is the safety margin: packs stored more recently are never
	// deleted, whatever references them.
	Margin time.Duration
	// Now is the current time; zero means the repository's clock.
	Now time.Time
	// Ignore lists snapshots to treat as already forgotten, so a dry run
	// can show what garbage collection would free after phase 1.
	Ignore map[string]bool
	// DryRun finds the packs to delete without deleting anything.
	DryRun bool
}

// GCStats describe a garbage collection.
type GCStats struct {
	Snapshots int `json:"snapshots"`
	// Packs is how many packs are stored; Used how many a remaining
	// snapshot references.
	Packs int `json:"packs"`
	Used  int `json:"packs_used"`
	// Young are unreferenced packs kept because they are within the
	// safety margin.
	Young int `json:"packs_young"`
	// Deleted and DeletedBytes are the unreferenced packs deleted, or that
	// a dry run would delete; Unindexed how many of them no index listed.
	Deleted      int   `json:"packs_deleted"`
	DeletedBytes int64 `json:"bytes_deleted"`
	Unindexed    int   `json:"packs_unindexed_deleted"`
	// IndexFiles is how many index files were rewritten without them.
	IndexFiles int `json:"index_files_rewritten"`
}

// GarbageCollect is prune phase 2 (SDD 6.6): it marks every pack a
// remaining snapshot references, through its chunk lists, then deletes the
// packs nothing references that are older than the safety margin. Index
// files are rewritten without those packs before any is deleted, so a
// crash at any point leaves surviving index entries pointing at existing
// packs, and at worst unindexed packs that the next run deletes. Partly
// used packs are kept whole.
//
// It needs a full key slot, since chunk lists are encrypted data, and the
// caller holds the exclusive lock, so no backup can start relying on a
// pack while it runs.
func (r *Repository) GarbageCollect(ctx context.Context, o GCOptions) (*GCStats, error) {
	if !r.CanRead() && !r.cfg.Insecure() {
		return nil, ErrNoPrivateKey
	}
	now := o.Now
	if now.IsZero() {
		now = r.now()
	}
	idx, err := r.LoadIndex(ctx)
	if err != nil {
		return nil, err
	}
	snaps, err := r.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	stats := &GCStats{}
	used, err := r.markPacks(ctx, idx, snaps, o.Ignore, stats)
	if err != nil {
		return nil, err
	}
	packs, _, err := r.listPacks(ctx)
	if err != nil {
		return nil, err
	}
	stats.Packs, stats.Used = len(packs), len(used)
	doomed := map[PackID]packObject{}
	for _, p := range packs {
		switch {
		case used[p.id]:
		case now.Sub(p.mod) < o.Margin:
			stats.Young++
		default:
			doomed[p.id] = p
		}
	}
	for _, p := range doomed {
		stats.Deleted++
		stats.DeletedBytes += p.size
		if !idx.hasPack(p.id) {
			stats.Unindexed++
		}
	}
	if o.DryRun || len(doomed) == 0 {
		return stats, nil
	}
	if stats.IndexFiles, err = r.dropFromIndex(ctx, doomed); err != nil {
		return stats, err
	}
	ids := make([]PackID, 0, len(doomed))
	for id := range doomed {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	for _, id := range ids {
		if err := r.be.Delete(ctx, doomed[id].key); err != nil && !errors.Is(err, backend.ErrNotFound) {
			return stats, fmt.Errorf("delete pack %s: %w", id, err)
		}
	}
	return stats, nil
}

// hasPack reports whether the index lists a pack.
func (x *Index) hasPack(id PackID) bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	_, ok := x.keys[id]
	return ok
}

// markPacks returns the packs the snapshots reference: those holding their
// chunk-list blocks and their chunks. A snapshot that cannot be read in
// full stops it, since what it references would be unknown.
func (r *Repository) markPacks(ctx context.Context, idx *Index, snaps []Snapshot, ignore map[string]bool, stats *GCStats) (map[PackID]bool, error) {
	cr, err := r.newChunkReader(idx)
	if err != nil {
		return nil, err
	}
	defer cr.close()
	used := map[PackID]bool{}
	for _, s := range snaps {
		if ignore[s.ID] {
			continue
		}
		stats.Snapshots++
		for _, p := range s.streams() {
			for _, lid := range p.List {
				id, err := chunker.ParseID(lid)
				if err != nil {
					return nil, fmt.Errorf("snapshot %s: %w", s.ID, err)
				}
				loc, _, ok := idx.Lookup(id)
				if !ok {
					return nil, fmt.Errorf("snapshot %s chunk list block %s: %w", s.ID, id, ErrIndexIncomplete)
				}
				used[loc.Pack] = true
				block, err := cr.read(ctx, id)
				if err != nil {
					return nil, fmt.Errorf("snapshot %s chunk list: %w", s.ID, err)
				}
				if len(block)%32 != 0 {
					return nil, fmt.Errorf("snapshot %s chunk list block %s: %w", s.ID, id, ErrCorrupt)
				}
				for off := 0; off < len(block); off += 32 {
					var cid chunker.ID
					copy(cid[:], block[off:])
					loc, _, ok := idx.Lookup(cid)
					if !ok {
						return nil, fmt.Errorf("snapshot %s chunk %s: %w", s.ID, cid, ErrIndexIncomplete)
					}
					used[loc.Pack] = true
				}
			}
		}
	}
	return used, nil
}

// dropFromIndex rewrites every index file that lists a doomed pack without
// it, each new file written before the old one is deleted. It returns how
// many files it rewrote.
func (r *Repository) dropFromIndex(ctx context.Context, doomed map[PackID]packObject) (int, error) {
	c, err := compress.New(compress.Default, indexMaxBytes)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close() }()
	n := 0
	err = r.eachIndexFile(ctx, func(key string, records []packRecord, err error) error {
		if err != nil {
			return fmt.Errorf("an index file is unreadable, so packs cannot be removed from it safely: %w", err)
		}
		kept := records[:0:0]
		for _, p := range records {
			if _, gone := doomed[p.id]; !gone {
				kept = append(kept, p)
			}
		}
		if len(kept) == len(records) {
			return nil
		}
		newKey, err := r.writeIndex(ctx, c, kept)
		if err != nil {
			return err
		}
		if newKey != key {
			if err := r.be.Delete(ctx, key); err != nil && !errors.Is(err, backend.ErrNotFound) {
				return err
			}
			if r.cache != nil {
				r.cache.remove(key)
			}
		}
		n++
		return nil
	})
	return n, err
}

// MetaPolicy says which metadata records prune phase 1 trims.
type MetaPolicy struct {
	// Before: checkpoints, heartbeats and schedule states stored before it
	// are deleted, except the newest of each stream (a target's
	// checkpoints, a host's heartbeats, a job's schedule states).
	Before time.Time
	// Snapshots are the snapshots that remain: the pins and verify results
	// of any other are deleted.
	Snapshots map[string]bool
	// Anchors are, per target ID, the start of the snapshot the target's
	// log is kept from. A catalog snapshot read before it is deleted,
	// except the newest such; an event before it and before EventsBefore
	// is deleted. A target without an anchor keeps both.
	Anchors      map[string]time.Time
	EventsBefore time.Time
}

// PlanMetadataTrim lists the metadata records the policy trims. It reads
// listings only, apart from verify results, which name their snapshot
// inside.
func (r *Repository) PlanMetadataTrim(ctx context.Context, p MetaPolicy) ([]Deletion, error) {
	var out []Deletion
	targets, err := r.Targets(ctx)
	if err != nil {
		return nil, err
	}
	tids := make([]string, 0, len(targets))
	for tid := range targets {
		tids = append(tids, tid)
	}
	sort.Strings(tids)
	for _, tid := range tids {
		ds, err := r.trimStreams(ctx, KindCheckpoint, tid, checkpointPrefix(tid), p.Before)
		if err != nil {
			return nil, err
		}
		out = append(out, ds...)
		if ds, err = r.trimStreams(ctx, KindSchedule, tid, targetsPrefix+tid+"/schedule/", p.Before); err != nil {
			return nil, err
		}
		out = append(out, ds...)
		if ds, err = r.trimVerify(ctx, tid, p.Snapshots); err != nil {
			return nil, err
		}
		out = append(out, ds...)
		anchor, ok := p.Anchors[tid]
		if !ok {
			continue
		}
		if ds, err = r.trimCatalog(ctx, tid, anchor); err != nil {
			return nil, err
		}
		out = append(out, ds...)
		cut := anchor
		if p.EventsBefore.Before(cut) {
			cut = p.EventsBefore
		}
		if ds, err = r.trimByKeyTime(ctx, KindEvent, tid, eventPrefix(tid), cut); err != nil {
			return nil, err
		}
		out = append(out, ds...)
	}
	ds, err := r.trimStreams(ctx, KindHeartbeat, "", heartbeatPrefix, p.Before)
	if err != nil {
		return nil, err
	}
	out = append(out, ds...)
	if ds, err = r.trimPins(ctx, p.Snapshots); err != nil {
		return nil, err
	}
	return append(out, ds...), nil
}

// trimStreams deletes the objects under prefix stored before cutoff,
// grouped into streams by the key's last directory, keeping each stream's
// last key.
func (r *Repository) trimStreams(ctx context.Context, kind, tid, prefix string, cutoff time.Time) ([]Deletion, error) {
	var objs []backend.ObjectInfo
	if err := r.be.List(ctx, prefix, func(oi backend.ObjectInfo) error { objs = append(objs, oi); return nil }); err != nil {
		return nil, err
	}
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key < objs[j].Key })
	last := map[string]string{}
	for _, o := range objs {
		last[o.Key[:strings.LastIndexByte(o.Key, '/')+1]] = o.Key
	}
	var out []Deletion
	for _, o := range objs {
		if o.ModTime.Before(cutoff) && last[o.Key[:strings.LastIndexByte(o.Key, '/')+1]] != o.Key {
			out = append(out, Deletion{Kind: kind, Key: o.Key, Target: tid, Size: o.Size})
		}
	}
	return out, nil
}

// trimByKeyTime deletes the objects under prefix whose key starts with a
// sortable time before cutoff.
func (r *Repository) trimByKeyTime(ctx context.Context, kind, tid, prefix string, cutoff time.Time) ([]Deletion, error) {
	var out []Deletion
	err := r.be.List(ctx, prefix, func(oi backend.ObjectInfo) error {
		name := strings.TrimPrefix(oi.Key, prefix)
		if len(name) < 19 {
			return nil
		}
		ns, err := strconv.ParseInt(name[:19], 10, 64)
		if err == nil && time.Unix(0, ns).Before(cutoff) {
			out = append(out, Deletion{Kind: kind, Key: oi.Key, Target: tid, Size: oi.Size})
		}
		return nil
	})
	return out, err
}

// trimCatalog deletes a target's catalog snapshots read before the
// anchor, except the newest of them: replaying the anchor's WAL needs the
// catalog as it was then.
func (r *Repository) trimCatalog(ctx context.Context, tid string, anchor time.Time) ([]Deletion, error) {
	ds, err := r.trimByKeyTime(ctx, KindCatalog, tid, catalogPrefix(tid), anchor)
	if err != nil || len(ds) == 0 {
		return nil, err
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Key < ds[j].Key })
	return ds[:len(ds)-1], nil
}

// trimVerify deletes the verify results of snapshots that no longer
// remain.
func (r *Repository) trimVerify(ctx context.Context, tid string, remain map[string]bool) ([]Deletion, error) {
	var objs []backend.ObjectInfo
	if err := r.be.List(ctx, verifyPrefix(tid), func(oi backend.ObjectInfo) error { objs = append(objs, oi); return nil }); err != nil {
		return nil, err
	}
	var out []Deletion
	for _, o := range objs {
		var v VerifyResult
		if err := r.getMeta(ctx, o.Key, &v); err != nil {
			if errors.Is(err, backend.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if !remain[v.Snapshot] {
			out = append(out, Deletion{Kind: KindVerify, Key: o.Key, Target: tid, Size: o.Size})
		}
	}
	return out, nil
}

// trimPins deletes the pin records of snapshots that no longer remain.
func (r *Repository) trimPins(ctx context.Context, remain map[string]bool) ([]Deletion, error) {
	var out []Deletion
	err := r.be.List(ctx, pinsPrefix, func(oi backend.ObjectInfo) error {
		snap, _, ok := strings.Cut(strings.TrimPrefix(oi.Key, pinsPrefix), "/")
		if ok && !remain[snap] {
			out = append(out, Deletion{Kind: KindPin, Key: oi.Key, Size: oi.Size})
		}
		return nil
	})
	return out, err
}

const journalSummaryPrefix = "journal-summary/"

func journalSummaryKey(month string) string {
	y, m, _ := strings.Cut(month, "-")
	return journalSummaryPrefix + y + "/" + m
}

// JournalCount is how many entries of one kind a summarised month held.
type JournalCount struct {
	Operation string `json:"operation"`
	Target    string `json:"target,omitempty"`
	Result    string `json:"result"`
	Count     int    `json:"count"`
}

// JournalSummary replaces a month of journal entries older than the
// journal's retention (PRD 7.10).
type JournalSummary struct {
	// Month is YYYY-MM, in UTC.
	Month   string         `json:"month"`
	Entries int            `json:"entries"`
	First   time.Time      `json:"first"`
	Last    time.Time      `json:"last"`
	Counts  []JournalCount `json:"counts"`
	Created time.Time      `json:"created"`
}

// JournalMonth is a month of entries prune summarises, then deletes.
type JournalMonth struct {
	Summary JournalSummary `json:"summary"`
	Entries []Deletion     `json:"-"`
}

// PlanJournalSummaries reads the journal's months that ended before
// cutoff and summarises each.
func (r *Repository) PlanJournalSummaries(ctx context.Context, cutoff time.Time) ([]JournalMonth, error) {
	var objs []backend.ObjectInfo
	if err := r.be.List(ctx, journalPrefix, func(oi backend.ObjectInfo) error { objs = append(objs, oi); return nil }); err != nil {
		return nil, err
	}
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key < objs[j].Key })
	months := map[string]*JournalMonth{}
	var order []string
	counts := map[string]map[JournalCount]int{}
	for _, o := range objs {
		// journal/<yyyy>/<mm>/<time>-<rand>
		parts := strings.Split(strings.TrimPrefix(o.Key, journalPrefix), "/")
		if len(parts) != 3 {
			continue
		}
		y, err1 := strconv.Atoi(parts[0])
		m, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			continue
		}
		if end := time.Date(y, time.Month(m)+1, 1, 0, 0, 0, 0, time.UTC); end.After(cutoff) {
			continue
		}
		var e JournalEntry
		if err := r.getMeta(ctx, o.Key, &e); err != nil {
			if errors.Is(err, backend.ErrNotFound) {
				continue
			}
			return nil, err
		}
		month := parts[0] + "-" + parts[1]
		jm := months[month]
		if jm == nil {
			jm = &JournalMonth{Summary: JournalSummary{Month: month, First: e.Start}}
			months[month] = jm
			counts[month] = map[JournalCount]int{}
			order = append(order, month)
		}
		jm.Entries = append(jm.Entries, Deletion{Kind: KindJournal, Key: o.Key, Target: e.Target, Size: o.Size})
		jm.Summary.Entries++
		if e.Start.Before(jm.Summary.First) {
			jm.Summary.First = e.Start
		}
		if e.Start.After(jm.Summary.Last) {
			jm.Summary.Last = e.Start
		}
		counts[month][JournalCount{Operation: e.Operation, Target: e.Target, Result: e.Result}]++
	}
	out := make([]JournalMonth, 0, len(order))
	for _, month := range order {
		jm := months[month]
		for c, n := range counts[month] {
			c.Count = n
			jm.Summary.Counts = append(jm.Summary.Counts, c)
		}
		sort.Slice(jm.Summary.Counts, func(i, j int) bool {
			a, b := jm.Summary.Counts[i], jm.Summary.Counts[j]
			if a.Operation != b.Operation {
				return a.Operation < b.Operation
			}
			if a.Target != b.Target {
				return a.Target < b.Target
			}
			return a.Result < b.Result
		})
		out = append(out, *jm)
	}
	return out, nil
}

// SummariseJournal writes each month's summary, then deletes its entries.
// A month already summarised by an interrupted run keeps that summary,
// which was written before any of its entries were deleted.
func (r *Repository) SummariseJournal(ctx context.Context, months []JournalMonth) error {
	for _, jm := range months {
		s := jm.Summary
		s.Created = r.now().UTC()
		err := r.putMeta(ctx, journalSummaryKey(s.Month), s, backend.PutOptions{IfNotExists: true})
		if err != nil && !errors.Is(err, backend.ErrExists) {
			return fmt.Errorf("write the journal summary of %s: %w", s.Month, err)
		}
		if err := r.Delete(ctx, jm.Entries); err != nil {
			return err
		}
	}
	return nil
}

// JournalSummaries returns the summarised months, oldest first.
func (r *Repository) JournalSummaries(ctx context.Context) ([]JournalSummary, error) {
	keys, err := r.listKeys(ctx, journalSummaryPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]JournalSummary, 0, len(keys))
	for _, k := range keys {
		var s JournalSummary
		if err := r.getMeta(ctx, k, &s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
