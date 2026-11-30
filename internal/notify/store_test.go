// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestClaimExclusive: processes claiming from one outbox at once each get
// a message at most once. (Renames alone are not enough on Windows.)
func TestClaimExclusive(t *testing.T) {
	s := store{dir: t.TempDir()}
	now := time.Now()
	for i := range 50 {
		if err := s.put(message{ID: newID(now.Add(time.Duration(i))), Channel: "c", Next: now}); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	got := map[string]int{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				c, ok, err := s.claimNext(now)
				if err != nil {
					t.Error(err)
					return
				}
				if !ok {
					return
				}
				mu.Lock()
				got[c.m.ID]++
				mu.Unlock()
				c.done()
			}
		})
	}
	wg.Wait()
	if len(got) != 50 {
		t.Errorf("%d messages claimed, want 50", len(got))
	}
	for id, n := range got {
		if n != 1 {
			t.Errorf("%s claimed %d times", id, n)
		}
	}
}

// TestStaleClaim: a claim a dead process left is returned to the outbox
// after staleClaim; a live one is not.
func TestStaleClaim(t *testing.T) {
	s := store{dir: t.TempDir()}
	now := time.Now()
	if err := s.put(message{ID: newID(now), Channel: "c", Next: now}); err != nil {
		t.Fatal(err)
	}
	c, ok, err := s.claimNext(now)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, ok, _ := s.claimNext(now); ok {
		t.Fatal("a live claim was taken again")
	}
	old := time.Now().Add(-staleClaim - time.Minute)
	if err := os.Chtimes(c.cpath, old, old); err != nil {
		t.Fatal(err)
	}
	c2, ok, err := s.claimNext(now)
	if err != nil || !ok || c2.m.ID != c.m.ID {
		t.Fatalf("stale claim not recovered: %v %v", ok, err)
	}
	c2.done()
	if ents, _ := os.ReadDir(filepath.Join(s.dir, outboxDir)); len(ents) != 0 {
		t.Errorf("left in the outbox: %v", ents)
	}
}
