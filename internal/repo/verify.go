// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
)

// VerifyResult is one run of verify on a snapshot (PRD 7.11, SDD 6.5),
// passed or failed. A snapshot with a passed run is verified: retention
// relies on that.
type VerifyResult struct {
	Target   string `json:"target"`
	Snapshot string `json:"snapshot"`
	// Preset is quick, standard or deep.
	Preset string `json:"preset"`
	Passed bool   `json:"passed"`
	// Levels are the levels run, in order, each passed or failed.
	Levels []VerifyLevel `json:"levels"`
	// ReachedPosition and ReachedTime are the recovery point a side
	// instance reached (L3), when one ran.
	ReachedPosition string    `json:"reached_position,omitempty"`
	ReachedTime     time.Time `json:"reached_time,omitzero"`
	RunID           string    `json:"run_id"`
	Start           time.Time `json:"start"`
	End             time.Time `json:"end"`
}

// VerifyLevel is how one level of a verify run went.
type VerifyLevel struct {
	// Level is L0 to L5.
	Level  string `json:"level"`
	Passed bool   `json:"passed"`
	// Summary says what was checked; Problems what failed, if anything.
	Summary         string   `json:"summary"`
	Problems        []string `json:"problems,omitempty"`
	DurationSeconds float64  `json:"duration_seconds"`
}

func verifyPrefix(tid string) string { return targetsPrefix + tid + "/verify/" }

// verifyKey sorts a target's verify runs by when they ended.
func verifyKey(tid string, t time.Time) string {
	return fmt.Sprintf("%s%s-%s", verifyPrefix(tid), sortableTime(t), randomHex(4))
}

// PutVerifyResult records a verify run.
func (r *Repository) PutVerifyResult(ctx context.Context, v VerifyResult) error {
	return r.putMeta(ctx, verifyKey(v.Target, v.End), v, backend.PutOptions{IfNotExists: true})
}

// VerifyResults returns a target's verify runs, oldest first.
func (r *Repository) VerifyResults(ctx context.Context, tid string) ([]VerifyResult, error) {
	keys, err := r.listKeys(ctx, verifyPrefix(tid))
	if err != nil {
		return nil, err
	}
	out := make([]VerifyResult, 0, len(keys))
	for _, k := range keys {
		var v VerifyResult
		if err := r.getMeta(ctx, k, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// LastVerify returns a target's newest verify run, or nil.
func (r *Repository) LastVerify(ctx context.Context, tid string) (*VerifyResult, error) {
	k, err := r.lastKey(ctx, verifyPrefix(tid))
	if err != nil || k == "" {
		return nil, err
	}
	var v VerifyResult
	return &v, r.getMeta(ctx, k, &v)
}

// Verified returns a target's verified snapshots: each with its newest
// passed run.
func (r *Repository) Verified(ctx context.Context, tid string) (map[string]VerifyResult, error) {
	all, err := r.VerifyResults(ctx, tid)
	if err != nil {
		return nil, err
	}
	out := map[string]VerifyResult{}
	for _, v := range all {
		if v.Passed {
			out[v.Snapshot] = v
		}
	}
	return out, nil
}
