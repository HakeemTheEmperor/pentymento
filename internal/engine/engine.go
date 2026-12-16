// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// This is the engine interface (SDD 4.2), finalized against the Postgres
// (C13) and MongoDB (C14) engines: callers use only this interface and
// build engines through the registry, so no caller names an engine. The
// capture, restore and verification methods are fixed here and filled in
// by later chunks.

// Capabilities are what an engine supports (SDD 4.2, first row).
type Capabilities struct {
	Snapshots bool
	PITR      bool
	// PITRNote qualifies PITR, such as "replica sets only".
	PITRNote string
	// Capture is how logs are captured: "physical replication slot" or
	// "oplog tail".
	Capture string
	// ExtractionUnit is what can be extracted on its own: "table" or
	// "collection".
	ExtractionUnit string
	// Versions are the supported major versions, such as "16", "17", "18"
	// or "7.0", "8.0".
	Versions []string
}

// Target is a configured database as an engine sees it.
type Target struct {
	// Name is the configured name; ID is its opaque ID in the repository.
	Name, ID string
	Config   config.Target
}

// Position is a place in an engine's log: a Postgres LSN ("0/1A2B3C4D")
// or a MongoDB oplog timestamp. Only the engine interprets it; to the rest
// of pentym it is opaque and compared only by the engine.
type Position string

// Finding is one result of a connection or privilege check, worded as a
// message (Brand 11).
type Finding struct {
	Level msg.Level
	ID    msg.ID
	Fact  string
	Next  string
}

// CheckResult is what Check found: the server, the role, and anything
// wrong, including too much privilege as well as too little (SDD 8.5).
type CheckResult struct {
	ServerVersion string
	Role          string
	Findings      []Finding
}

// BaseBackup describes a finished base-backup stream: what the snapshot
// records besides its chunks.
type BaseBackup struct {
	EngineVersion string
	// Method is how the backup was taken: "native" or "pg_basebackup"
	// (Postgres), "mongodump" (MongoDB).
	Method string
	// SystemID identifies the database cluster (Postgres) or replica set
	// (MongoDB, its set name); empty for a MongoDB standalone.
	SystemID string
	// Start and End are the log positions the snapshot covers; a MongoDB
	// standalone has no oplog, so neither.
	Start, End Position
	// Timeline is the Postgres timeline; empty for MongoDB.
	Timeline string
	// WALSegmentSize is the Postgres cluster's WAL segment size in bytes,
	// which captured WAL coverage is measured with; 0 for MongoDB.
	WALSegmentSize int64
	Inventory      json.RawMessage
	// Catalog is a snapshot of the catalog read when the backup ended,
	// for the catalog timeline (Postgres; SDD 6.3), and CatalogTime when it
	// was read, by the server's clock. Empty when it could not be read.
	Catalog     json.RawMessage
	CatalogTime time.Time
}

// ArchiveSink receives a base backup's archives in order. A Postgres
// backup has base.tar, one <oid>.tar per tablespace, and backup_manifest;
// a MongoDB backup has one archive. Each is stored as its own stream, so
// no framing between them disturbs deduplication.
type ArchiveSink interface {
	// Archive ends the previous archive, if any, and returns a writer for
	// the next one.
	Archive(ctx context.Context, name string) (io.Writer, error)
}

// Segment is one unit of captured log data, stored as one object: a WAL
// segment (complete or partial), a timeline history file, or an oplog
// batch.
type Segment struct {
	// Kind is "wal", "wal-partial", "history" or "oplog".
	Kind string
	// Name is the engine's name for it: the WAL file name, or empty for an
	// oplog batch.
	Name        string
	Timeline    string
	First, Last Position
	// Checkpoint is where capture resumes once this segment is stored, in
	// the engine's own form; the agent records it in the checkpoint as it
	// is.
	Checkpoint Position
	Data       []byte
}

// ErrGap means capture cannot continue from the position asked for: the
// log since it is gone. DetectGap says what was lost.
var ErrGap = errors.New("the log since the checkpoint can no longer be captured")

// Event is a destructive event detected in the log (PRD 7.4): a drop,
// truncate, database drop, rename, or a burst of deletes.
type Event struct {
	// Type is the operation: "DROP TABLE", "TRUNCATE", "DROP DATABASE"
	// (Postgres); "drop", "dropDatabase", "renameCollection", "bulk
	// delete" (MongoDB).
	Type string
	// Object is what it affected: a schema-qualified table, a
	// db.collection, or a database.
	Object string
	// Database is the Postgres database a table event happened in.
	Database string
	// XID is the Postgres transaction ID; empty for MongoDB.
	XID string
	// Position is where a restore must stop to undo it: the commit's WAL
	// position, or for a database drop its drop record's, as X/Y; for
	// MongoDB the oplog timestamp of its first entry.
	Position Position
	Time     time.Time
}

// LogSink receives what capture produces, in log order. A segment is safe
// only once Segment returns nil; capture then acknowledges it to the
// server (Postgres) or moves on (MongoDB).
type LogSink interface {
	Segment(ctx context.Context, s Segment) error
	Event(ctx context.Context, e Event) error
}

// CaptureStarter is told, once, when capture has fixed where it starts:
// from then on every log entry after from is captured. A LogSink that
// implements it learns when a base backup taken from then on is continued
// by the captured log, with nothing missing in between.
type CaptureStarter interface {
	CaptureStarted(from Position)
}

// CatalogStore keeps a target's catalog timeline (SDD 6.3): snapshots of
// its catalog, by the time the server read them, that event detection
// names what the log refers to with. A LogSink that implements it lets
// capture detect events that need one (Postgres).
type CatalogStore interface {
	PutCatalog(ctx context.Context, at time.Time, data json.RawMessage) error
	// CatalogTimes lists the stored snapshots' times, oldest first.
	CatalogTimes(ctx context.Context) ([]time.Time, error)
	Catalog(ctx context.Context, at time.Time) (json.RawMessage, error)
}

// Gap is a stretch of log that cannot be captured any more: a dropped or
// invalidated slot, removed WAL, or an oplog that rolled past the
// checkpoint. A new base backup is needed.
type Gap struct {
	From, To Position
	Reason   string
}

// LogHealth is the state of the log capture depends on, for monitoring
// against the alert thresholds (PRD 9.1).
type LogHealth struct {
	// Head is the server's newest log position.
	Head Position
	// RetainedBytes is the WAL the replication slot holds back on the
	// server (Postgres); RetainedLimit is max_slot_wal_keep_size in bytes,
	// or 0 when the server sets no limit.
	RetainedBytes, RetainedLimit int64
	// Lost reports a slot the server has invalidated.
	Lost bool
	// Oplog reports a MongoDB oplog: Window applies, and the retained
	// fields do not.
	Oplog bool
	// Window is how far back the oplog reaches (MongoDB), or will once it
	// is full: how long capture can stop before entries are lost.
	Window time.Duration
}

// Point is a restore target: exactly one field is set.
type Point struct {
	Time time.Time
	// XID restores to just before this Postgres transaction.
	XID string
	// Before restores to just before this position (an event's).
	Before Position
	// End replays all of the stored log after the snapshot, for verify.
	End bool
}

// LogSource gives restore the stored log segments.
type LogSource interface {
	// Names lists, in log order, the stored segments needed to replay
	// from one position to another.
	Names(ctx context.Context, from, to Position) ([]string, error)
	// Segment returns one stored segment's content by its engine name.
	Segment(ctx context.Context, name string) ([]byte, error)
}

// StartFunc starts a side instance of the engine's version (a Postgres
// major version such as "17", a MongoDB release such as "8.0") over a
// data directory, through the configured instance providers. An empty
// directory gets a fresh server; one the engine filled is used as it is.
type StartFunc func(ctx context.Context, version, dataDir string) (instance.Instance, error)

// ArchiveSource reads a snapshot's archives back, decrypted, in the
// order the engine wrote them.
type ArchiveSource interface {
	// Names lists the archives in order.
	Names() []string
	// Archive writes one archive to w.
	Archive(ctx context.Context, name string, w io.Writer) error
}

// RestoreRequest asks for a side instance at a point.
type RestoreRequest struct {
	// Target is the configured target the snapshot was taken from.
	Target Target
	// Archives are the snapshot's archives; Backup describes them.
	Archives ArchiveSource
	Backup   BaseBackup
	// Logs and Point are for replay to a point, which later chunks add;
	// a zero Point restores the snapshot as it is.
	Logs  LogSource
	Point Point
	// DataDir is an empty directory for the instance's data.
	DataDir string
	// WorkDir is a private directory for temporary files, such as the
	// oplog staged for replay.
	WorkDir string
}

// Reached is where a side instance stopped replaying: the point actually
// reached, for verify L3 and for reporting.
type Reached struct {
	Position Position
	Time     time.Time
}

// Message IDs for extraction, shared by the engines (see docs/errors).
const (
	// IDObjectExists: an object cannot be loaded in place, because its
	// name is taken in production.
	IDObjectExists msg.ID = "PTM-6003"
	// IDObjectMissing: an object asked for was not there at the restore
	// point, or has nowhere to go in production.
	IDObjectMissing msg.ID = "PTM-6004"
)

// ExtractRequest asks to copy objects from a side instance into
// production, under a safe name unless InPlace (PRD 7.5).
type ExtractRequest struct {
	// Objects are tables ("orders", "billing.invoices") or collections.
	Objects []string
	// InPlace loads them under their own names; they must not exist.
	InPlace bool
	// Suffix makes the safe name, such as "_recovered_20261122"; when that
	// name is taken, _2, _3… follow it. Objects belonging to a table
	// (indexes, sequences) get the same suffix.
	Suffix string
}

// Extracted is one object loaded into production.
type Extracted struct {
	// Source is the object as asked for; Name what it is called in
	// production, both schema-qualified.
	Source, Name string
	Rows         int64
}

// SkippedConstraint is a foreign key left out of an extraction because
// it refers to a table that was not extracted.
type SkippedConstraint struct {
	// Table is the extracted table, as named in production.
	Table, Name string
	// References is the table it refers to; Statement adds it back.
	References, Statement string
}

// ExtractResult is what an extraction loaded.
type ExtractResult struct {
	Objects            []Extracted
	SkippedForeignKeys []SkippedConstraint
}

// Engine is one database engine (SDD 4.2). Every method that talks to a
// server uses the target's configured connection and secret references;
// child tools go through the tool runner.
type Engine interface {
	Name() string
	Capabilities() Capabilities
	// Check connects and checks the server version, the role and its
	// privileges, for doctor and before a backup.
	Check(ctx context.Context, t Target) (*CheckResult, error)
	// BaseBackup streams a base backup into sink, one archive after
	// another, and describes it. It returns only after the stream and any
	// child process finished cleanly; an error means nothing it wrote may
	// become a snapshot.
	BaseBackup(ctx context.Context, t Target, sink ArchiveSink) (*BaseBackup, error)
	// Capture streams the log from a checkpoint into sink until ctx ends.
	Capture(ctx context.Context, t Target, from Position, sink LogSink) error
	// DetectGap reports whether the log since a checkpoint can still be
	// captured; nil means it can.
	DetectGap(ctx context.Context, t Target, checkpoint Position) (*Gap, error)
	// LogHealth reports how much log the server retains for capture, for
	// monitoring.
	LogHealth(ctx context.Context, t Target) (*LogHealth, error)
	// Restore brings up a side instance with the snapshot restored (and,
	// later, replayed to req.Point), calling start when the data directory
	// is ready (Postgres) or first (MongoDB). The instance's Conn logs in
	// as a superuser of the side instance; the caller stops it.
	Restore(ctx context.Context, req RestoreRequest, start StartFunc) (instance.Instance, *Reached, error)
	// Extract copies objects from a side instance into the target.
	Extract(ctx context.Context, from instance.Instance, to Target, req ExtractRequest) (*ExtractResult, error)
	// Rewind restores the whole cluster to req.Point into req.DataDir and
	// stops it cleanly, ready to replace production's (opt-in,
	// destructive once swapped in); it never touches production itself.
	Rewind(ctx context.Context, t Target, req RestoreRequest, start StartFunc) (*Reached, error)
	// Inventory summarizes a server's contents for the snapshot record.
	Inventory(ctx context.Context, t Target) (json.RawMessage, error)
	// VerifyContents checks a side instance's integrity (pg_amcheck,
	// validate) and compares it with an inventory, for verify L4. A
	// finding of LevelFailed fails it.
	VerifyContents(ctx context.Context, inst instance.Instance, inventory json.RawMessage, opts ContentsOptions) ([]Finding, error)
}

// ContentsOptions choose how much of a side instance VerifyContents
// checks.
type ContentsOptions struct {
	// Sample is the share of tables or collections whose integrity is
	// checked, above 0 and at most 1 (all); at least one is.
	Sample float64
	// Rand picks the sample; nil picks at random.
	Rand *rand.Rand
}

// Tolerances for comparing a side instance with the inventory recorded at
// backup time (verify L4): the instance has replayed the log since, so
// counts may have moved.
const (
	// ContentsTolerance is the share a count may differ by.
	ContentsTolerance = 0.10
	// ContentsSlack is how many rows or documents an estimate may differ
	// by when that is more than ContentsTolerance of it.
	ContentsSlack = 1000
)

// WithinTolerance reports whether got is close enough to want: within
// ContentsTolerance of it, or slack, whichever is more.
func WithinTolerance(got, want, slack int64) bool {
	diff := got - want
	if diff < 0 {
		diff = -diff
	}
	return diff <= max(int64(float64(max(want, 0))*ContentsTolerance), slack)
}

// CanaryValue is the canary's content: a number that grows by one with
// every update, and the server's clock when it was written.
type CanaryValue struct {
	Seq  int64
	Time time.Time
}

// Canarist is an engine that keeps the optional canary (PRD 7.11): a
// one-row pentym.canary table or collection the agent updates in
// production, which verify reads back from a side instance.
type Canarist interface {
	// WriteCanary updates the target's canary as credentials.canary,
	// creating it if it is missing, and returns what it wrote.
	WriteCanary(ctx context.Context, t Target) (*CanaryValue, error)
	// ReadCanary reads the canary from a side instance restored from t's
	// backups; nil when it has none.
	ReadCanary(ctx context.Context, inst instance.Instance, t Target) (*CanaryValue, error)
}

// LogEnder is an engine that can tell, from the stored log alone, where
// replaying all of it after a snapshot must reach, for verify L3: the
// position and the time a side instance reports after replaying it.
type LogEnder interface {
	LogEnd(ctx context.Context, logs LogSource, backup BaseBackup) (*Reached, error)
}

// StreamChecker is an engine that can check a snapshot's streams without
// a database, for verify L1: each stream, read back in full, is a
// complete archive of the kind the engine wrote.
type StreamChecker interface {
	// CheckStream reads one stream to its end and reports what is wrong
	// with it: name is the stream's, such as "base.tar".
	CheckStream(name string, r io.Reader) error
}

// Env is what an engine needs from the run that uses it.
type Env struct {
	// Resolver resolves the target's secret references.
	Resolver secrets.Resolver
	// Runner runs the engine's client tools.
	Runner *toolrun.Runner
	// Tools are the configured tool directories; each engine searches its
	// own (tools.postgres, tools.mongodb) before PATH.
	Tools config.Tools
	// Logger receives the engine's warnings; nil discards them.
	Logger *slog.Logger
}

// Factory builds an engine for a run.
type Factory func(Env) Engine

var (
	mu        sync.RWMutex
	factories = map[string]Factory{}
)

// Register makes an engine available by its configured name, such as
// "postgres". Engine packages register in init; registering a name twice
// panics.
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	if _, ok := factories[name]; ok {
		panic("engine registered twice: " + name)
	}
	factories[name] = f
}

// ErrUnavailable means no engine is registered under a name.
var ErrUnavailable = errors.New("engine not available in this build")

// New builds the engine for a configured engine name, so callers never
// name an engine themselves.
func New(name string, env Env) (Engine, error) {
	mu.RLock()
	f, ok := factories[name]
	mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnavailable, name)
	}
	return f(env), nil
}

// Names returns the registered engines' names, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(factories))
	for n := range factories {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
