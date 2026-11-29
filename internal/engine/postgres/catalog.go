// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zeebo/blake3"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

// CatalogInterval is how often capture reads the catalog for the timeline
// (PRD 9.1).
const CatalogInterval = 30 * time.Second

// catalogTimeout bounds one read of every database's catalog.
const catalogTimeout = time.Minute

// relationsSQL lists a database's relations for the timeline: every one
// but temporary relations, with the table an index or TOAST table belongs
// to.
const relationsSQL = `SELECT c.oid, n.nspname, c.relname, c.relkind,
	COALESCE(i.indrelid, o.oid, 0), c.relfilenode, c.reltablespace
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_index i ON i.indexrelid = c.oid
LEFT JOIN pg_class o ON o.reltoastrelid = c.oid
WHERE c.relpersistence <> 't'
ORDER BY c.oid`

// readCatalog reads the catalog timeline's snapshot of the target's
// cluster: every database that allows connections, each connected to in
// turn as the backup role. Its time is the server's clock when the read
// began, the clock commit records are stamped by. A database that cannot
// be read is listed without its relations, so its drop is still named.
func (e *Engine) readCatalog(ctx context.Context, t engine.Target) (*Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	cred, err := backupCred(t)
	if err != nil {
		return nil, err
	}
	conn, err := e.connectAs(ctx, t, cred, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := query(ctx, conn, `SELECT (extract(epoch FROM clock_timestamp()) * 1000000)::bigint`)
	if err != nil || len(rows) != 1 {
		return nil, fmt.Errorf("read the server's clock: %w", err)
	}
	us, err := strconv.ParseInt(rows[0][0], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read the server's clock: %w", err)
	}
	cat := &Catalog{Time: time.UnixMicro(us).UTC()}
	dbs, err := query(ctx, conn, `SELECT oid, datname, dattablespace FROM pg_database WHERE datallowconn ORDER BY oid`)
	if err != nil {
		return nil, fmt.Errorf("list the databases: %w", err)
	}
	current := t.Config.Database // the database conn is in
	if current == "" {
		current = "postgres"
	}
	for _, row := range dbs {
		oid, err1 := parseOID(row[0])
		spc, err2 := parseOID(row[2])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("database %q: unreadable oids", row[1])
		}
		d := CatalogDB{OID: oid, Name: row[1], Tablespace: spc}
		c := conn
		if d.Name != current {
			if c, err = e.connectDB(ctx, t, cred, d.Name, false); err != nil {
				e.logger().Warn("cannot read a database's catalog; its tables' events will be unnamed",
					"target", t.Name, "database", d.Name, "error", err.Error())
				cat.Databases = append(cat.Databases, d)
				continue
			}
		}
		d.Relations, err = relations(ctx, c)
		if c != conn {
			_ = c.Close(context.WithoutCancel(ctx))
		}
		if err != nil {
			return nil, fmt.Errorf("read the catalog of database %s: %w", d.Name, err)
		}
		cat.Databases = append(cat.Databases, d)
	}
	return cat, nil
}

func relations(ctx context.Context, conn *pgconn.PgConn) ([]CatalogRel, error) {
	rows, err := query(ctx, conn, relationsSQL)
	if err != nil {
		return nil, err
	}
	out := make([]CatalogRel, 0, len(rows))
	for _, r := range rows {
		var v [4]uint32
		for i, s := range []string{r[0], r[4], r[5], r[6]} {
			if v[i], err = parseOID(s); err != nil {
				return nil, fmt.Errorf("relation %s.%s: %w", r[1], r[2], err)
			}
		}
		out = append(out, CatalogRel{OID: v[0], Schema: r[1], Name: r[2], Kind: r[3], Parent: v[1], Filenode: v[2], Tablespace: v[3]})
	}
	return out, nil
}

func parseOID(s string) (uint32, error) {
	n, err := strconv.ParseUint(s, 10, 32)
	return uint32(n), err
}

// encode is the snapshot's stored form, and a digest of its content
// without its time, so an unchanged catalog is not stored again.
func (c *Catalog) encode() (json.RawMessage, [32]byte, error) {
	dbs := append([]CatalogDB(nil), c.Databases...)
	sort.Slice(dbs, func(i, j int) bool { return dbs[i].OID < dbs[j].OID })
	content, err := json.Marshal(dbs)
	if err != nil {
		return nil, [32]byte{}, err
	}
	data, err := json.Marshal(Catalog{Time: c.Time, Databases: dbs})
	return data, blake3.Sum256(content), err
}

// decodeCatalog reads a stored snapshot.
func decodeCatalog(data json.RawMessage) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("a catalog snapshot is not understood: %w", err)
	}
	return &c, nil
}
