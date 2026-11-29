// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

var _ engine.LogEnder = (*Engine)(nil)

// LogEnd tells, from the stored oplog alone, where replaying all of it
// after the snapshot reaches (verify L3): its last entry, by timestamp and
// wall time, or the snapshot's own end when nothing follows it.
func (*Engine) LogEnd(ctx context.Context, logs engine.LogSource, b engine.BaseBackup) (*engine.Reached, error) {
	end, err := ParsePosition(b.End)
	if err != nil {
		return nil, fmt.Errorf("the snapshot's end: %w", err)
	}
	names, err := logs.Names(ctx, b.End, "")
	if err != nil {
		return nil, err
	}
	for i := len(names) - 1; i >= 0; i-- {
		data, err := logs.Segment(ctx, names[i])
		if err != nil {
			return nil, err
		}
		es, err := splitBatch(data)
		if err != nil {
			return nil, fmt.Errorf("oplog batch %s: %w", names[i], err)
		}
		if n := len(es); n > 0 && es[n-1].ts.After(end) {
			return &engine.Reached{Position: Position(es[n-1].ts), Time: es[n-1].wall}, nil
		}
	}
	return &engine.Reached{Position: b.End}, nil
}

// collRef is a collection of a side instance.
type collRef struct{ db, name string }

// VerifyContents is verify L4 on a side instance: every database the
// inventory recorded at backup time is there, with its collections, views
// and estimated documents within tolerance (engine.WithinTolerance), and
// validate finds a sample of the collections valid (all of them with
// opts.Sample 1). A time-series collection is validated through its
// buckets.
func (*Engine) VerifyContents(ctx context.Context, inst instance.Instance, inventory json.RawMessage, opts engine.ContentsOptions) ([]engine.Finding, error) {
	cl, err := sideClient(inst.Conn())
	if err != nil {
		return nil, err
	}
	defer func() { _ = cl.Disconnect(context.WithoutCancel(ctx)) }()
	dbs, err := cl.ListDatabaseNames(ctx, bson.D{})
	if err != nil {
		return nil, fmt.Errorf("list the side instance's databases: %w", err)
	}
	var out []engine.Finding
	failed := func(format string, a ...any) {
		out = append(out, engine.Finding{Level: msg.LevelFailed, Fact: fmt.Sprintf(format, a...)})
	}
	got := map[string]DatabaseSummary{}
	var colls []collRef
	for _, name := range dbs {
		if internalDBs[name] {
			continue // as the inventory leaves them out
		}
		db := cl.Database(name)
		s := DatabaseSummary{Name: name}
		if err := summarize(ctx, db, &s); err != nil {
			return nil, fmt.Errorf("read database %s: %w", name, err)
		}
		got[name] = s
		specs, err := db.ListCollectionSpecifications(ctx, bson.D{})
		if err != nil {
			return nil, fmt.Errorf("read database %s: %w", name, err)
		}
		for _, sp := range specs {
			switch {
			case strings.HasPrefix(sp.Name, "system."), sp.Type == "view":
			case sp.Type == "timeseries":
				colls = append(colls, collRef{name, "system.buckets." + sp.Name})
			default:
				colls = append(colls, collRef{name, sp.Name})
			}
		}
	}
	if len(inventory) > 0 {
		var inv Inventory
		if err := json.Unmarshal(inventory, &inv); err != nil {
			return nil, fmt.Errorf("the snapshot's inventory is not understood: %w", err)
		}
		for _, want := range inv.Databases {
			if want.Error != "" {
				continue // not read at backup time
			}
			s, ok := got[want.Name]
			if !ok {
				failed("database %s, in the inventory recorded at backup time, is missing", want.Name)
				continue
			}
			if !engine.WithinTolerance(int64(s.Collections), int64(want.Collections), 1) {
				failed("database %s has %d collections; %d at backup time", want.Name, s.Collections, want.Collections)
			}
			if !engine.WithinTolerance(int64(s.Views), int64(want.Views), 1) {
				failed("database %s has %d views; %d at backup time", want.Name, s.Views, want.Views)
			}
			if !engine.WithinTolerance(s.EstimatedDocuments, want.EstimatedDocuments, engine.ContentsSlack) {
				failed("database %s holds about %d documents; about %d at backup time", want.Name, s.EstimatedDocuments, want.EstimatedDocuments)
			}
		}
	}
	picked := sampleColls(colls, opts)
	sort.Slice(picked, func(i, j int) bool {
		return picked[i].db < picked[j].db || picked[i].db == picked[j].db && picked[i].name < picked[j].name
	})
	for _, c := range picked {
		var res struct {
			Valid    bool     `bson:"valid"`
			Errors   []string `bson:"errors"`
			Warnings []string `bson:"warnings"`
		}
		if err := cl.Database(c.db).RunCommand(ctx, bson.D{{Key: "validate", Value: c.name}}).Decode(&res); err != nil {
			return nil, fmt.Errorf("validate %s.%s: %w", c.db, c.name, err)
		}
		if !res.Valid {
			why := strings.Join(res.Errors, "; ")
			if why == "" {
				why = "validate reports it is not valid"
			}
			failed("collection %s.%s: %s", c.db, c.name, why)
		}
	}
	return out, nil
}

// sampleColls picks opts.Sample of the collections, at least one.
func sampleColls(all []collRef, opts engine.ContentsOptions) []collRef {
	if opts.Sample >= 1 || len(all) == 0 {
		return all
	}
	n := max(1, int(math.Ceil(opts.Sample*float64(len(all)))))
	perm := rand.Perm(len(all)) // #nosec G404 -- a sample, not a secret
	if opts.Rand != nil {
		perm = opts.Rand.Perm(len(all))
	}
	out := make([]collRef, 0, n)
	for _, i := range perm[:n] {
		out = append(out, all[i])
	}
	return out
}
