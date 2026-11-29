// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"testing"
	"time"
)

// TestVerifyResults: runs are kept in order; a snapshot is verified only by
// a passed run, and stays verified after a later failure.
func TestVerifyResults(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tid, _ := f.repo.TargetID("prod-pg")
	if v, err := f.repo.LastVerify(ctx, tid); v != nil || err != nil {
		t.Fatalf("LastVerify with none = %+v, %v", v, err)
	}
	t0 := time.Date(2026, 11, 29, 4, 0, 0, 0, time.UTC)
	for i, v := range []VerifyResult{
		{Snapshot: "s1", Preset: "quick", Passed: false, Levels: []VerifyLevel{{Level: "L0", Problems: []string{"pack missing"}}}},
		{Snapshot: "s1", Preset: "quick", Passed: true},
		{Snapshot: "s2", Preset: "standard", Passed: true},
		{Snapshot: "s2", Preset: "deep", Passed: false},
		{Snapshot: "s3", Preset: "quick", Passed: false},
	} {
		v.Target, v.Start, v.End = tid, t0.Add(time.Duration(i)*time.Hour), t0.Add(time.Duration(i)*time.Hour+time.Minute)
		if err := f.repo.PutVerifyResult(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	all, err := f.repo.VerifyResults(ctx, tid)
	if err != nil || len(all) != 5 || all[0].Levels[0].Problems[0] != "pack missing" || all[4].Snapshot != "s3" {
		t.Fatalf("VerifyResults = %+v, %v", all, err)
	}
	last, err := f.repo.LastVerify(ctx, tid)
	if err != nil || last.Snapshot != "s3" || last.Passed {
		t.Errorf("LastVerify = %+v, %v", last, err)
	}
	ok, err := f.repo.Verified(ctx, tid)
	if err != nil || len(ok) != 2 || ok["s1"].Preset != "quick" || ok["s2"].Preset != "standard" {
		t.Errorf("Verified = %+v, %v", ok, err)
	}
	other, _ := f.repo.TargetID("prod-mg")
	if v, err := f.repo.LastVerify(ctx, other); v != nil || err != nil {
		t.Errorf("another target's LastVerify = %+v, %v", v, err)
	}
}
