// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
)

// The catalog timeline (SDD 6.3): snapshots of a Postgres target's
// catalog, which name the relations WAL refers to by number as they were
// at the time. Each is a metadata object under catalog/<target-id>/,
// named by when it was read, in the engine's own JSON.

// PutCatalog stores a catalog snapshot read at the given time. A snapshot
// already stored for that instant is kept.
func (r *Repository) PutCatalog(ctx context.Context, tid string, at time.Time, data json.RawMessage) error {
	err := r.putMeta(ctx, catalogKey(tid, at), data, backend.PutOptions{IfNotExists: true})
	if err == nil || errors.Is(err, backend.ErrExists) {
		return nil
	}
	return err
}

// CatalogTimes lists when a target's stored catalog snapshots were read,
// oldest first.
func (r *Repository) CatalogTimes(ctx context.Context, tid string) ([]time.Time, error) {
	keys, err := r.listKeys(ctx, catalogPrefix(tid))
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, len(keys))
	for _, k := range keys {
		ns, err := strconv.ParseInt(strings.TrimPrefix(k, catalogPrefix(tid)), 10, 64)
		if err != nil {
			continue // not a snapshot
		}
		out = append(out, time.Unix(0, ns).UTC())
	}
	return out, nil
}

// Catalog returns the catalog snapshot read at a time CatalogTimes
// listed.
func (r *Repository) Catalog(ctx context.Context, tid string, at time.Time) (json.RawMessage, error) {
	var data json.RawMessage
	if err := r.getMetaCached(ctx, catalogKey(tid, at), &data); err != nil {
		return nil, err
	}
	return data, nil
}
