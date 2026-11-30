// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"testing"
)

func TestUsage(t *testing.T) {
	d := newDataRepo(t)
	u, err := d.repo.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range UsageKinds {
		if u[k] <= 0 {
			t.Errorf("%s = %d, want some bytes (all: %v)", k, u[k], u)
		}
	}
	if len(u) != len(UsageKinds) {
		t.Errorf("kinds = %v", u)
	}
	// The packs hold the two 3 MiB snapshots, compressed and encrypted.
	if u[UsagePacks] < 1<<20 || u[UsageWAL] < 256<<10 || u[UsageOplog] < 128<<10 {
		t.Errorf("usage = %v", u)
	}
}
