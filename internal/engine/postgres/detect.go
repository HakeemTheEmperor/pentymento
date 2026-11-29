// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres/walrec"
)

// Event types detected in Postgres WAL (PRD 7.4).
const (
	EventDropTable    = "DROP TABLE"
	EventTruncate     = "TRUNCATE"
	EventDropDatabase = "DROP DATABASE"
)

// Catalog is one snapshot of the cluster's catalog (the catalog timeline,
// SDD 6.3): every connectable database's relations, to name what the WAL
// refers to by number, as it was at Time.
type Catalog struct {
	Time      time.Time   `json:"time"`
	Databases []CatalogDB `json:"databases"`

	index map[uint32]*dbIndex
}

// CatalogDB is one database's relations.
type CatalogDB struct {
	OID  uint32 `json:"oid"`
	Name string `json:"name"`
	// Time is when its relations were read, by the server's clock: they
	// are the catalog as of that instant. Zero means the snapshot's Time.
	Time time.Time `json:"time,omitzero"`
	// Tablespace is the database's default tablespace, which a relation
	// with tablespace 0 is in.
	Tablespace uint32       `json:"tablespace"`
	Relations  []CatalogRel `json:"relations"`
}

// CatalogRel is one relation (pg_class), temporary ones left out.
type CatalogRel struct {
	OID    uint32 `json:"oid"`
	Schema string `json:"schema"`
	Name   string `json:"name"`
	// Kind is pg_class.relkind: r table, p partitioned table, t TOAST
	// table, i index, and so on.
	Kind string `json:"kind"`
	// Parent is the table a TOAST table or index belongs to; 0 otherwise.
	Parent uint32 `json:"parent,omitempty"`
	// Filenode is pg_class.relfilenode; 0 for a mapped catalog.
	Filenode uint32 `json:"filenode"`
	// Tablespace is pg_class.reltablespace: 0 for the database's default.
	Tablespace uint32 `json:"tablespace,omitempty"`
}

type dbIndex struct {
	db     *CatalogDB
	byOID  map[uint32]*CatalogRel
	byFile map[[2]uint32]*CatalogRel // tablespace, filenode
}

func (c *Catalog) db(oid uint32) *dbIndex {
	if c == nil {
		return nil
	}
	if c.index == nil {
		c.index = map[uint32]*dbIndex{}
		for i := range c.Databases {
			d := &c.Databases[i]
			x := &dbIndex{db: d, byOID: map[uint32]*CatalogRel{}, byFile: map[[2]uint32]*CatalogRel{}}
			for j := range d.Relations {
				r := &d.Relations[j]
				x.byOID[r.OID] = r
				if r.Filenode != 0 {
					x.byFile[[2]uint32{d.tablespaceOf(r), r.Filenode}] = r
				}
			}
			c.index[d.OID] = x
		}
	}
	return c.index[oid]
}

// tablespaceOf is the tablespace a relation's files are in.
func (d *CatalogDB) tablespaceOf(r *CatalogRel) uint32 {
	if r.Tablespace == 0 {
		return d.Tablespace
	}
	return r.Tablespace
}

// relation looks a relation up by oid.
func (c *Catalog) relation(db, oid uint32) *CatalogRel {
	if x := c.db(db); x != nil {
		return x.byOID[oid]
	}
	return nil
}

// byFilenode looks a relation up by where its files are.
func (c *Catalog) byFilenode(db uint32, l walrec.Locator) *CatalogRel {
	if x := c.db(db); x != nil {
		return x.byFile[[2]uint32{l.Tablespace, l.RelNumber}]
	}
	return nil
}

// readAt is when a database's relations were read: the catalog as of that
// time.
func (c *Catalog) readAt(db uint32) time.Time {
	if x := c.db(db); x != nil && !x.db.Time.IsZero() {
		return x.db.Time
	}
	return c.Time
}

func (c *Catalog) databaseName(db uint32) (string, bool) {
	if x := c.db(db); x != nil {
		return x.db.Name, true
	}
	return "", false
}

// userTable reports whether a relation is a table pentym reports on: a
// table or partitioned table outside the system schemas. TOAST tables
// and indexes belong to their table and are never reported themselves.
func userTable(r *CatalogRel) bool {
	if r == nil || (r.Kind != "r" && r.Kind != "p") {
		return false
	}
	switch {
	case r.Schema == "pg_catalog", r.Schema == "information_schema", r.Schema == "pg_toast",
		strings.HasPrefix(r.Schema, "pg_temp_"), strings.HasPrefix(r.Schema, "pg_toast_temp_"):
		return false
	}
	return true
}

func (r *CatalogRel) qualified() string { return r.Schema + "." + r.Name }

// TruncateCandidate is a table whose storage a commit removed while the
// table itself survived: a TRUNCATE, or a rewrite (VACUUM FULL, CLUSTER, a
// rewriting ALTER TABLE) or a move to another tablespace, which must not
// be reported. ConfirmTruncate tells them apart from the catalog read
// after the commit.
type TruncateCandidate struct {
	Commit   *walrec.Commit
	Database string
	// Table is the table's oid; Name its name before the commit, empty
	// when it was created after the last catalog refresh.
	Table uint32
	Name  string
	// Old is the storage the commit removed.
	Old walrec.Locator
	// dropped are the relations whose statistics the commit dropped.
	dropped map[uint32]bool
	// transients reports a relation the commit dropped that the catalog
	// never held and that had no storage of its own: the temporary heap a
	// rewrite swaps in.
	transients bool
}

// Detection is what one commit record says happened.
type Detection struct {
	// Events are certain: drops.
	Events []engine.Event
	// Candidates need the catalog read after the commit.
	Candidates []*TruncateCandidate
}

// relationsDropped returns the relations whose statistics a commit
// dropped in its database: exactly the relations it dropped (heap.c drops
// each dropped relation's statistics; PRD 7.4, "oid gone").
func relationsDropped(c *walrec.Commit) map[uint32]bool {
	out := map[uint32]bool{}
	for _, s := range c.Stats {
		if s.Kind == walrec.StatsKindRelation && s.Database == c.Database && s.Object <= 0xFFFFFFFF {
			out[uint32(s.Object)] = true
		}
	}
	return out
}

func lsnText(lsn uint64) string { return fmt.Sprintf("%X/%X", lsn>>32, uint32(lsn)) } // #nosec G115 -- the low half

// ClassifyCommit reads a commit against the catalog as it was before it
// (SDD 6.3):
//
//   - A table whose oid the commit drops is a DROP TABLE, named from the
//     catalog; its TOAST table and indexes are part of it. A dropped oid the
//     catalog never held, whose storage the commit removes under the same
//     number (so it was never rewritten), is a table created after the last
//     refresh, reported as unknown unless a known table was dropped with it
//     (its new index, say).
//   - A table that keeps its oid while the commit removes its heap's
//     storage is a TRUNCATE candidate. So is storage the catalog never held
//     whose number is a surviving oid: a table created after the refresh.
//     Storage of indexes and TOAST tables alone (REINDEX) is not.
func ClassifyCommit(c *walrec.Commit, pre *Catalog) Detection {
	var d Detection
	if c.Database == 0 {
		return d // shared catalogs only
	}
	dbName, _ := pre.databaseName(c.Database)
	dropped := relationsDropped(c)
	storage := map[uint32]bool{}
	for _, l := range c.Dropped {
		if l.Database == c.Database {
			storage[l.RelNumber] = true
		}
	}
	event := func(typ, object string) engine.Event {
		return engine.Event{Type: typ, Object: object, Database: dbName, XID: strconv.FormatUint(uint64(c.XID), 10),
			Position: engine.Position(lsnText(c.LSN)), Time: c.Time}
	}
	oids := make([]uint32, 0, len(dropped))
	for o := range dropped {
		oids = append(oids, o)
	}
	sort.Slice(oids, func(i, j int) bool { return oids[i] < oids[j] })
	var unknown []uint32
	transients := false
	known := false
	for _, o := range oids {
		r := pre.relation(c.Database, o)
		switch {
		case r == nil && storage[o]:
			unknown = append(unknown, o)
		case r == nil:
			transients = true
		case userTable(r):
			known = true
			d.Events = append(d.Events, event(EventDropTable, r.qualified()))
		default:
			known = known || r.Kind == "t" || r.Kind == "i"
		}
	}
	if len(unknown) > 0 && !known {
		d.Events = append(d.Events, event(EventDropTable, fmt.Sprintf("unknown table (oid %d), created after the last catalog refresh", unknown[0])))
	}
	seen := map[uint32]bool{}
	for _, l := range c.Dropped {
		if l.Database != c.Database {
			continue
		}
		cand := &TruncateCandidate{Commit: c, Database: dbName, Old: l, dropped: dropped, transients: transients}
		switch r := pre.byFilenode(c.Database, l); {
		case r != nil:
			if r.Kind != "r" || !userTable(r) || dropped[r.OID] {
				continue
			}
			cand.Table, cand.Name = r.OID, r.qualified()
		case !dropped[l.RelNumber] && pre.relation(c.Database, l.RelNumber) == nil:
			cand.Table = l.RelNumber // created since the refresh: its first storage has its oid
		default:
			continue
		}
		if !seen[cand.Table] {
			seen[cand.Table] = true
			d.Candidates = append(d.Candidates, cand)
		}
	}
	return d
}

// ConfirmTruncate decides a candidate from the catalog read after its
// commit, and returns the TRUNCATE event, or nil when it was not one:
//
//   - A rewrite swaps in a temporary heap created in the transaction,
//     whose oid is its storage's number (heap.c), and drops it: the table's
//     storage afterwards is a relation the commit dropped.
//   - ALTER TABLE SET TABLESPACE moves the storage to another tablespace.
//   - A TRUNCATE gives the table new, empty storage in the same tablespace.
//
// A table gone from the later catalog cannot be checked: it counts as a
// rewrite when the commit dropped a temporary heap, and as a TRUNCATE
// otherwise. A table created after the refresh that is not a table in the
// later catalog (an index, say) is not reported.
func ConfirmTruncate(cand *TruncateCandidate, post *Catalog) *engine.Event {
	c := cand.Commit
	r := post.relation(c.Database, cand.Table)
	name := cand.Name
	switch {
	case r == nil && name == "":
		return nil
	case r == nil:
		if cand.transients {
			return nil
		}
	default:
		if name == "" {
			if r.Kind != "r" || !userTable(r) {
				return nil
			}
			name = r.qualified()
		}
		x := post.db(c.Database)
		if cand.dropped[r.Filenode] || x.db.tablespaceOf(r) != cand.Old.Tablespace || r.Filenode == cand.Old.RelNumber {
			return nil
		}
	}
	return &engine.Event{Type: EventTruncate, Object: name, Database: cand.Database, XID: strconv.FormatUint(uint64(c.XID), 10),
		Position: engine.Position(lsnText(c.LSN)), Time: c.Time}
}

// DatabaseDropEvent is the event for a database drop, once its
// transaction commits. Its position is the drop record's, not the
// commit's: the database's files are gone from that record on, so a
// restore must stop before it.
func DatabaseDropEvent(dd *walrec.DatabaseDrop, commit *walrec.Commit, pre *Catalog) engine.Event {
	name, ok := pre.databaseName(dd.Database)
	if !ok {
		name = fmt.Sprintf("unknown database (oid %d), created after the last catalog refresh", dd.Database)
	}
	return engine.Event{Type: EventDropDatabase, Object: name, XID: strconv.FormatUint(uint64(commit.XID), 10),
		Position: engine.Position(lsnText(dd.LSN)), Time: commit.Time}
}
