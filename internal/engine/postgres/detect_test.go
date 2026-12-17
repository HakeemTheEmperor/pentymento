// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres/walrec"
)

const (
	appDB     = 16384
	pgDefault = 1663
	fastSpc   = 16700
)

var commitTime = time.Date(2026, 11, 29, 14, 3, 12, 0, time.UTC)

// orders is a table with a TOAST table, its index and a primary key,
// whose storage still has its oids' numbers; events was rewritten once,
// so its storage number differs from its oid.
func ordersRels() []CatalogRel {
	return []CatalogRel{
		{OID: 16400, Schema: "public", Name: "orders", Kind: "r", Filenode: 16400},
		{OID: 16403, Schema: "pg_toast", Name: "pg_toast_16400", Kind: "t", Parent: 16400, Filenode: 16403},
		{OID: 16405, Schema: "pg_toast", Name: "pg_toast_16400_index", Kind: "i", Parent: 16403, Filenode: 16405},
		{OID: 16406, Schema: "public", Name: "orders_pkey", Kind: "i", Parent: 16400, Filenode: 16406},
		{OID: 16410, Schema: "billing", Name: "events", Kind: "r", Filenode: 16520},
		{OID: 16420, Schema: "public", Name: "recent", Kind: "v"},
		{OID: 16430, Schema: "public", Name: "measurements", Kind: "p"},
		{OID: 16431, Schema: "public", Name: "measurements_2026", Kind: "r", Filenode: 16431},
		{OID: 1259, Schema: "pg_catalog", Name: "pg_class", Kind: "r"},
		{OID: 2600, Schema: "pg_catalog", Name: "pg_aggregate", Kind: "r", Filenode: 2600},
	}
}

func catalog(at time.Time, rels ...CatalogRel) *Catalog {
	return &Catalog{Time: at, Databases: []CatalogDB{
		{OID: 5, Name: "postgres", Tablespace: pgDefault},
		{OID: appDB, Name: "app", Tablespace: pgDefault, Relations: rels},
	}}
}

// with returns rels with the relation oid changed by fn.
func with(rels []CatalogRel, oid uint32, fn func(*CatalogRel)) []CatalogRel {
	out := slices.Clone(rels)
	for i := range out {
		if out[i].OID == oid {
			fn(&out[i])
		}
	}
	return out
}

func loc(n uint32) walrec.Locator {
	return walrec.Locator{Tablespace: pgDefault, Database: appDB, RelNumber: n}
}

func stats(oids ...uint32) []walrec.DroppedStats {
	var out []walrec.DroppedStats
	for _, o := range oids {
		out = append(out, walrec.DroppedStats{Kind: walrec.StatsKindRelation, Database: appDB, Object: uint64(o)})
	}
	return out
}

func commit(dropped []walrec.Locator, st []walrec.DroppedStats) *walrec.Commit {
	return &walrec.Commit{XID: 8812, LSN: 0x3A00F128, Time: commitTime, Database: appDB, Dropped: dropped, Stats: st}
}

func objects(evs []engine.Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type+" "+e.Object)
	}
	return out
}

// classify runs a commit through ClassifyCommit and, for its candidates,
// ConfirmTruncate against post.
func classify(c *walrec.Commit, pre, post *Catalog) []string {
	d := ClassifyCommit(c, pre)
	evs := d.Events
	for _, cand := range d.Candidates {
		if e := ConfirmTruncate(cand, post); e != nil {
			evs = append(evs, *e)
		}
	}
	return objects(evs)
}

func TestClassify(t *testing.T) {
	pre := catalog(commitTime.Add(-10*time.Second), ordersRels()...)
	gone := func(oids ...uint32) []CatalogRel {
		return slices.DeleteFunc(ordersRels(), func(r CatalogRel) bool { return slices.Contains(oids, r.OID) })
	}
	for _, tt := range []struct {
		name    string
		dropped []walrec.Locator
		stats   []walrec.DroppedStats
		post    []CatalogRel
		want    []string
	}{
		{"DROP TABLE, with its TOAST table and indexes",
			[]walrec.Locator{loc(16400), loc(16403), loc(16405), loc(16406)}, stats(16400, 16403, 16405, 16406),
			gone(16400, 16403, 16405, 16406), []string{"DROP TABLE public.orders"}},
		{"DROP TABLE of a rewritten table, by its oid",
			[]walrec.Locator{loc(16520)}, stats(16410), gone(16410), []string{"DROP TABLE billing.events"}},
		{"TRUNCATE: new storage, same oid, same tablespace",
			[]walrec.Locator{loc(16400), loc(16403), loc(16405), loc(16406)}, nil,
			with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16800 }), []string{"TRUNCATE public.orders"}},
		{"VACUUM FULL or CLUSTER: a temporary heap is swapped in and dropped",
			[]walrec.Locator{loc(16400), loc(16403), loc(16405), loc(16406)}, stats(16900),
			with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16900 }), nil},
		{"a rewriting ALTER TABLE: the temporary heap and its TOAST table",
			[]walrec.Locator{loc(16400), loc(16403), loc(16405), loc(16406)}, stats(16900, 16903, 16403),
			with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16900 }), nil},
		{"SET TABLESPACE: new storage in another tablespace",
			[]walrec.Locator{loc(16400)}, nil,
			with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode, r.Tablespace = 16801, fastSpc }), nil},
		{"REINDEX: only an index's storage", []walrec.Locator{loc(16406)}, nil,
			with(ordersRels(), 16406, func(r *CatalogRel) { r.Filenode = 16802 }), nil},
		{"REINDEX CONCURRENTLY: the old index is dropped", []walrec.Locator{loc(16406)}, stats(16406), gone(16406), nil},
		{"DROP VIEW", nil, stats(16420), gone(16420), nil},
		{"a temporary table: its stats, no storage logged", nil, stats(17500), ordersRels(), nil},
		{"DROP of a partitioned table and its partition", []walrec.Locator{loc(16431)}, stats(16430, 16431), gone(16430, 16431),
			[]string{"DROP TABLE public.measurements", "DROP TABLE public.measurements_2026"}},
		{"a system catalog", []walrec.Locator{loc(2600)}, nil, with(ordersRels(), 2600, func(r *CatalogRel) { r.Filenode = 2601 }), nil},
		{"DROP of a table created after the refresh", []walrec.Locator{loc(17000), loc(17003)}, stats(17000, 17003), ordersRels(),
			[]string{"DROP TABLE unknown table (oid 17000), created after the last catalog refresh"}},
		{"DROP of a known table with an index created after the refresh",
			[]walrec.Locator{loc(16400), loc(17010)}, stats(16400, 17010), gone(16400), []string{"DROP TABLE public.orders"}},
		{"TRUNCATE of a table created after the refresh", []walrec.Locator{loc(17100)}, nil,
			append(ordersRels(), CatalogRel{OID: 17100, Schema: "public", Name: "fresh", Kind: "r", Filenode: 17200}), []string{"TRUNCATE public.fresh"}},
		{"REINDEX of an index created after the refresh", []walrec.Locator{loc(17110)}, nil,
			append(ordersRels(), CatalogRel{OID: 17110, Schema: "public", Name: "fresh_idx", Kind: "i", Parent: 16400, Filenode: 17210}), nil},
		{"a rewrite of one table and a TRUNCATE of another, together",
			[]walrec.Locator{loc(16400), loc(16520)}, stats(16900),
			with(with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16900 }), 16410, func(r *CatalogRel) { r.Filenode = 16901 }),
			[]string{"TRUNCATE billing.events"}},
		{"TRUNCATE of a table dropped before the next refresh", []walrec.Locator{loc(16400)}, nil, gone(16400), []string{"TRUNCATE public.orders"}},
		{"a rewrite of a table dropped before the next refresh", []walrec.Locator{loc(16400)}, stats(16900), gone(16400), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := classify(commit(tt.dropped, tt.stats), pre, catalog(commitTime.Add(time.Second), tt.post...))
			if !slices.Equal(got, tt.want) {
				t.Errorf("events = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClassifyEventFields(t *testing.T) {
	pre := catalog(commitTime, ordersRels()...)
	d := ClassifyCommit(commit([]walrec.Locator{loc(16400)}, stats(16400)), pre)
	want := engine.Event{Type: EventDropTable, Object: "public.orders", Database: "app", XID: "8812", Position: "0/3A00F128", Time: commitTime}
	if len(d.Events) != 1 || d.Events[0] != want {
		t.Errorf("events = %+v", d.Events)
	}
	// A two-phase commit reports the prepared transaction.
	c := commit([]walrec.Locator{loc(16400)}, nil)
	c.XID = 9001
	d = ClassifyCommit(c, pre)
	post := catalog(commitTime, with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16800 })...)
	if len(d.Candidates) != 1 {
		t.Fatalf("candidates = %+v", d.Candidates)
	}
	if e := ConfirmTruncate(d.Candidates[0], post); e == nil || e.XID != "9001" || e.Database != "app" || e.Position != "0/3A00F128" {
		t.Errorf("truncate = %+v", e)
	}
	// Shared catalogs only: nothing.
	c = commit([]walrec.Locator{loc(16400)}, stats(16400))
	c.Database = 0
	if d := ClassifyCommit(c, pre); len(d.Events)+len(d.Candidates) != 0 {
		t.Errorf("a commit without a database = %+v", d)
	}
	// Storage in another database is not this commit's.
	c = commit([]walrec.Locator{{Tablespace: pgDefault, Database: 5, RelNumber: 16400}}, nil)
	if d := ClassifyCommit(c, pre); len(d.Candidates) != 0 {
		t.Errorf("another database's storage = %+v", d.Candidates)
	}
	// No catalog at all: drops are still reported, unnamed.
	if d := ClassifyCommit(commit([]walrec.Locator{loc(17000)}, stats(17000)), nil); len(d.Events) != 1 || !strings.Contains(d.Events[0].Object, "unknown table") {
		t.Errorf("without a catalog = %+v", d.Events)
	}
}

func TestDatabaseDropEvent(t *testing.T) {
	pre := catalog(commitTime, ordersRels()...)
	dd := &walrec.DatabaseDrop{XID: 77, LSN: 0x5000028, Database: appDB}
	c := &walrec.Commit{XID: 77, LSN: 0x5000100, Time: commitTime}
	e := DatabaseDropEvent(dd, c, pre)
	if e.Type != EventDropDatabase || e.Object != "app" || e.Position != "0/5000028" || e.XID != "77" || !e.Time.Equal(commitTime) {
		t.Errorf("event = %+v", e)
	}
	dd.Database = 99999
	if e := DatabaseDropEvent(dd, c, pre); !strings.Contains(e.Object, "unknown database (oid 99999)") {
		t.Errorf("unknown database = %+v", e)
	}
}

// FuzzClassify: any commit, against any pairing of the fixture catalogs,
// classifies without failing, and never reports a TOAST table, an index or
// a view.
func FuzzClassify(f *testing.F) {
	f.Add([]byte{0x10, 0x40, 0x00, 0x00, 0x10, 0x40, 0x00, 0x00}, uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, mode uint8) {
		var dropped []walrec.Locator
		var st []walrec.DroppedStats
		for i := 0; i+4 <= len(data); i += 4 {
			n := uint32(data[i]) | uint32(data[i+1])<<8 | 16384
			if data[i+2]&1 == 0 {
				dropped = append(dropped, loc(n))
			}
			if data[i+3]&1 == 0 {
				st = append(st, walrec.DroppedStats{Kind: walrec.StatsKindRelation, Database: appDB, Object: uint64(n)})
			}
		}
		pre := catalog(commitTime, ordersRels()...)
		var post *Catalog
		switch mode % 3 {
		case 1:
			post = catalog(commitTime, with(ordersRels(), 16400, func(r *CatalogRel) { r.Filenode = 16900 })...)
		case 2:
			post = catalog(commitTime)
		}
		for _, o := range classify(commit(dropped, st), pre, post) {
			for _, bad := range []string{"pg_toast", "_pkey", "recent", "pg_catalog"} {
				if strings.Contains(o, bad) {
					t.Fatalf("reported %q", o)
				}
			}
		}
	})
}

// FuzzDecodeCatalog: any stored catalog decodes or is refused, and
// classifying a commit against one that decodes does not fail.
func FuzzDecodeCatalog(f *testing.F) {
	data, _, err := catalog(commitTime, ordersRels()...).encode()
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(data))
	f.Add([]byte(`{"databases":null}`))
	f.Fuzz(func(_ *testing.T, b []byte) {
		c, err := decodeCatalog(b)
		if err != nil {
			return
		}
		_ = c.readAt(appDB)
		_ = classify(commit([]walrec.Locator{loc(16400)}, nil), c, c)
	})
}
