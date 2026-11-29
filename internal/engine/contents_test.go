// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import "testing"

// TestWithinTolerance: a count may move by ContentsTolerance of what was
// recorded, or by the slack, whichever is more.
func TestWithinTolerance(t *testing.T) {
	for _, tt := range []struct {
		got, want, slack int64
		ok               bool
	}{
		{1_100_000, 1_000_000, 1000, true},  // +10%
		{899_999, 1_000_000, 1000, false},   // -10% and one
		{1_100_001, 1_000_000, 1000, false}, // +10% and one
		{900, 0, 1000, true},                // small: the slack
		{1001, 0, 1000, false},
		{11, 10, 1, true}, // tables: one more
		{12, 10, 1, false},
		{0, 3, 1, false}, // tables gone
	} {
		if got := WithinTolerance(tt.got, tt.want, tt.slack); got != tt.ok {
			t.Errorf("WithinTolerance(%d, %d, %d) = %v", tt.got, tt.want, tt.slack, got)
		}
	}
}
