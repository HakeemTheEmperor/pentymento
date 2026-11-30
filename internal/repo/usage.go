// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"strings"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
)

// Kinds of stored bytes, for pentym_repo_bytes{kind}.
const (
	UsagePacks    = "packs"
	UsageIndex    = "index"
	UsageWAL      = "wal"
	UsageOplog    = "oplog"
	UsageMetadata = "metadata"
)

// UsageKinds lists every kind Usage reports.
var UsageKinds = []string{UsagePacks, UsageIndex, UsageWAL, UsageOplog, UsageMetadata}

// Usage returns the bytes stored, by kind, from one listing of the whole
// repository. Every kind is present, zero when empty.
func (r *Repository) Usage(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	for _, k := range UsageKinds {
		out[k] = 0
	}
	err := r.be.List(ctx, "", func(oi backend.ObjectInfo) error {
		switch {
		case strings.HasPrefix(oi.Key, dataPrefix):
			out[UsagePacks] += oi.Size
		case strings.HasPrefix(oi.Key, indexPrefix):
			out[UsageIndex] += oi.Size
		case strings.HasPrefix(oi.Key, walPrefixRoot):
			out[UsageWAL] += oi.Size
		case strings.HasPrefix(oi.Key, oplogPrefixRoot):
			out[UsageOplog] += oi.Size
		default:
			out[UsageMetadata] += oi.Size
		}
		return nil
	})
	return out, err
}
