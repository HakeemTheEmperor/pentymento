// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zeebo/blake3"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/lock"
)

// Objects that change over time are never rewritten: each change is a new
// object with a sortable name, and readers take the newest. This keeps
// every object write-once, so write-only credentials and S3 Object Lock
// work; prune removes superseded records.

// TargetInfo maps an opaque target ID back to the target's name.
type TargetInfo struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
}

// PutTargetInfo records a target's name and engine. It is idempotent for
// the same target.
func (r *Repository) PutTargetInfo(ctx context.Context, info TargetInfo) (string, error) {
	tid, err := r.TargetID(info.Name)
	if err != nil {
		return "", err
	}
	err = r.putMeta(ctx, targetInfoKey(tid), info, backend.PutOptions{IfNotExists: true})
	if errors.Is(err, backend.ErrExists) {
		err = nil
	}
	return tid, err
}

// Targets returns every recorded target, by ID.
func (r *Repository) Targets(ctx context.Context) (map[string]TargetInfo, error) {
	keys, err := r.listKeys(ctx, targetsPrefix)
	if err != nil {
		return nil, err
	}
	out := map[string]TargetInfo{}
	for _, k := range keys {
		tid, rest, ok := strings.Cut(strings.TrimPrefix(k, targetsPrefix), "/")
		if !ok || rest != "info" {
			continue
		}
		var info TargetInfo
		if err := r.getMeta(ctx, k, &info); err != nil {
			return nil, err
		}
		out[tid] = info
	}
	return out, nil
}

// Checkpoint is the last position of a target's log capture that is safely
// stored, written with the capture lease's generation (SDD 5.2, 7.2).
type Checkpoint struct {
	Target     string `json:"target"`
	Generation uint64 `json:"generation"`
	Seq        uint64 `json:"seq"`
	// Position is the engine's position: an LSN and timeline for Postgres,
	// an oplog timestamp for MongoDB.
	Position string    `json:"position"`
	Time     time.Time `json:"time"`
}

// ErrFenced means a checkpoint was written with an older capture-lease
// generation than the target's current lease: another agent has taken
// over, so this one must stop capturing.
var ErrFenced = errors.New("checkpoint refused: a newer capture lease exists, so this agent no longer holds the target")

// PutCheckpoint writes a checkpoint carrying the writer's lease generation.
// It is refused with ErrFenced when a newer generation exists (SDD 7.2).
// Even a write that slips past the check is harmless: keys sort by
// generation, so the newest lease's checkpoints always come last.
func (r *Repository) PutCheckpoint(ctx context.Context, c Checkpoint) error {
	current, err := lock.CurrentGeneration(ctx, r.be, c.Target)
	if err != nil {
		return err
	}
	if c.Generation < current {
		return fmt.Errorf("%w (checkpoint generation %d, lease generation %d)", ErrFenced, c.Generation, current)
	}
	return r.putMeta(ctx, checkpointKey(c.Target, c.Generation, c.Seq), c, backend.PutOptions{IfNotExists: true})
}

// LatestCheckpoint returns a target's newest checkpoint, or nil if there is
// none.
func (r *Repository) LatestCheckpoint(ctx context.Context, tid string) (*Checkpoint, error) {
	k, err := r.lastKey(ctx, checkpointPrefix(tid))
	if err != nil || k == "" {
		return nil, err
	}
	var c Checkpoint
	return &c, r.getMeta(ctx, k, &c)
}

// Heartbeat records that an agent is alive (SDD 5.2).
type Heartbeat struct {
	Host    string    `json:"host"`
	AgentID string    `json:"agent_id"`
	State   string    `json:"state"` // "running" or "stopped"
	Time    time.Time `json:"time"`
}

// Heartbeat states.
const (
	StateRunning = "running"
	StateStopped = "stopped"
)

// PutHeartbeat writes a heartbeat.
func (r *Repository) PutHeartbeat(ctx context.Context, h Heartbeat) error {
	return r.putMeta(ctx, heartbeatKey(h.Host, h.Time), h, backend.PutOptions{IfNotExists: true})
}

// LatestHeartbeats returns the newest heartbeat of every agent host.
func (r *Repository) LatestHeartbeats(ctx context.Context) ([]Heartbeat, error) {
	keys, err := r.listKeys(ctx, heartbeatPrefix)
	if err != nil {
		return nil, err
	}
	latest := map[string]string{} // host prefix → newest key
	var order []string
	for _, k := range keys {
		i := strings.LastIndex(k, "/")
		host := k[:i]
		if _, ok := latest[host]; !ok {
			order = append(order, host)
		}
		latest[host] = k
	}
	var out []Heartbeat
	for _, host := range order {
		var h Heartbeat
		if err := r.getMeta(ctx, latest[host], &h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

// Gap is a stretch of a target's log that capture could not store: the
// replication slot was invalidated or dropped, the WAL was removed, or
// the oplog rolled over (PRD 7.3). Point-in-time recovery cannot reach a
// time inside it; a base backup taken after it starts coverage again.
type Gap struct {
	Target string `json:"target"`
	// From is the last position stored before the gap; To is where
	// capture could resume. Either may be empty when unknown.
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	Reason string    `json:"reason"`
	Time   time.Time `json:"time"`
	// Generation is the capture lease generation of the agent that found
	// it.
	Generation uint64 `json:"generation,omitempty"`
}

// PutGap records a gap.
func (r *Repository) PutGap(ctx context.Context, g Gap) error {
	return r.putMeta(ctx, gapKey(g.Target, g.Time), g, backend.PutOptions{IfNotExists: true})
}

// Gaps returns a target's gaps, oldest first.
func (r *Repository) Gaps(ctx context.Context, tid string) ([]Gap, error) {
	keys, err := r.listKeys(ctx, gapPrefix(tid))
	if err != nil {
		return nil, err
	}
	out := make([]Gap, 0, len(keys))
	for _, k := range keys {
		var g Gap
		if err := r.getMeta(ctx, k, &g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// Event is a detected destructive operation (SDD 5.2, 6.3).
type Event struct {
	Target string `json:"target"`
	// Type is the operation, such as "DROP TABLE" or "dropDatabase".
	Type string `json:"type"`
	// Object is the table, database or collection affected.
	Object string `json:"object"`
	// Database is the Postgres database a table event happened in.
	Database string `json:"database,omitempty"`
	// XID and LSN (Postgres) or OplogTS (MongoDB) locate the event.
	XID      string    `json:"xid,omitempty"`
	LSN      string    `json:"lsn,omitempty"`
	OplogTS  string    `json:"oplog_ts,omitempty"`
	Position string    `json:"position"`
	Time     time.Time `json:"time"`

	// Number and ID are not stored; reading fills them in. Number counts
	// the target's stored events from the oldest, 1, so it stays the same
	// as new events arrive, until older ones are pruned. ID is the
	// event's own name in the repository, which never changes.
	Number int    `json:"-"`
	ID     string `json:"-"`
}

// PutEvent records an event and reports whether it is new. An event
// already recorded, the same type, object, transaction and position at
// the same time, is not recorded again.
func (r *Repository) PutEvent(ctx context.Context, e Event) (bool, error) {
	err := r.putMeta(ctx, eventPrefix(e.Target)+EventID(e), e, backend.PutOptions{IfNotExists: true})
	if errors.Is(err, backend.ErrExists) {
		return false, nil
	}
	return err == nil, err
}

// EventID is the ID an event is stored under: its time and a digest of
// what it is, the same each time the event is detected.
func EventID(e Event) string {
	h := blake3.Sum256([]byte(strings.Join([]string{e.Type, e.Object, e.Database, e.XID, e.LSN, e.OplogTS, e.Position}, "\x00")))
	return strings.TrimPrefix(eventKey(e.Target, e.Time, hex.EncodeToString(h[:8])), eventPrefix(e.Target))
}

// Events returns a target's events from since on, oldest first, with
// their numbers and IDs.
func (r *Repository) Events(ctx context.Context, tid string, since time.Time) ([]Event, error) {
	keys, err := r.listKeys(ctx, eventPrefix(tid))
	if err != nil {
		return nil, err
	}
	from := eventPrefix(tid) + sortableTime(since)
	var out []Event
	for i, k := range keys {
		if k < from {
			continue
		}
		e, err := r.event(ctx, tid, i, k)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, nil
}

// ErrNoEvent means a target has no event with the number or ID asked for.
var ErrNoEvent = errors.New("no such event")

// FindEvent returns a target's event by its number or its ID, or
// ErrNoEvent.
func (r *Repository) FindEvent(ctx context.Context, tid, ref string) (*Event, error) {
	keys, err := r.listKeys(ctx, eventPrefix(tid))
	if err != nil {
		return nil, err
	}
	if n, err := strconv.Atoi(ref); err == nil {
		if n < 1 || n > len(keys) {
			return nil, ErrNoEvent
		}
		return r.event(ctx, tid, n-1, keys[n-1])
	}
	for i, k := range keys {
		if k == eventPrefix(tid)+ref {
			return r.event(ctx, tid, i, k)
		}
	}
	return nil, ErrNoEvent
}

// event reads the i'th (from 0) of a target's events, stored at key.
func (r *Repository) event(ctx context.Context, tid string, i int, key string) (*Event, error) {
	var e Event
	if err := r.getMeta(ctx, key, &e); err != nil {
		return nil, err
	}
	e.Number, e.ID = i+1, strings.TrimPrefix(key, eventPrefix(tid))
	return &e, nil
}
