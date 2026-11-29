// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// corpus is a stretch of real WAL with the catalog timeline that names
// it and the events it holds (testdata/walcorpus, written by
// TestPostgresEvents with PENTYM_WRITE_WAL_CORPUS).
type corpus struct {
	Version  string            `json:"version"`
	SegSize  uint64            `json:"seg_size"`
	Start    uint64            `json:"start"`
	Catalogs []json.RawMessage `json:"catalogs"`
	Want     []string          `json:"want"`
}

// described lists events as "<type> <object> in <database>".
func described(s *eventSink) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, e := range s.events {
		d := e.Type + " " + e.Object
		if e.Database != "" {
			d += " in " + e.Database
		}
		out = append(out, d)
	}
	return out
}

// TestWALCorpus decodes WAL written by real Postgres 16, 17 and 18 servers
// with the catalog timeline captured beside it, on every OS: TRUNCATE,
// DROP TABLE and DROP DATABASE are found, and VACUUM FULL, CLUSTER, a
// rewriting ALTER TABLE, REINDEX and SET TABLESPACE are not.
func TestWALCorpus(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "walcorpus", "pg*.json"))
	if len(files) == 0 {
		t.Skip("no WAL corpus in testdata/walcorpus; see its README")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			meta, err := os.ReadFile(f) // #nosec G304 -- test data
			if err != nil {
				t.Fatal(err)
			}
			var c corpus
			if err := json.Unmarshal(meta, &c); err != nil {
				t.Fatal(err)
			}
			wal, err := os.ReadFile(f[:len(f)-len(".json")] + ".wal") // #nosec G304 -- test data
			if err != nil {
				t.Fatal(err)
			}
			store := &memStore{}
			for _, raw := range c.Catalogs {
				cat, err := decodeCatalog(raw)
				if err != nil {
					t.Fatal(err)
				}
				_ = store.PutCatalog(context.Background(), cat.Time, raw)
			}
			sink := &eventSink{}
			noServer := func(context.Context) (*Catalog, error) { return nil, errors.New("the corpus has no server to read") }
			d := newDetector("corpus", sink, store, noServer, slog.New(slog.NewTextHandler(io.Discard, nil)), c.SegSize)
			if err := d.load(context.Background()); err != nil {
				t.Fatal(err)
			}
			for pos, p := c.Start, wal; len(p) > 0; {
				n := min(8192, len(p))
				d.feed(context.Background(), pos, p[:n])
				pos, p = pos+uint64(n), p[n:] // #nosec G115 -- a page
			}
			if d.off {
				t.Fatal("detection turned itself off")
			}
			if v := strconv.Itoa(d.dec.Version()); v != c.Version {
				t.Errorf("the WAL reads as Postgres %s, the corpus is %s", v, c.Version)
			}
			if got := described(sink); !slices.Equal(got, c.Want) {
				t.Errorf("events = %q\nwant     %q", got, c.Want)
			}
		})
	}
}
