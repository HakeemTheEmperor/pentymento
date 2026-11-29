// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestCatalogTimeline(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tid, err := f.repo.PutTargetInfo(ctx, TargetInfo{Name: "prod-pg", Engine: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 29, 14, 0, 0, 0, time.UTC)
	if times, err := f.repo.CatalogTimes(ctx, tid); err != nil || len(times) != 0 {
		t.Fatalf("an empty timeline = %v, %v", times, err)
	}
	for i, s := range []string{`{"n":2}`, `{"n":1}`} {
		if err := f.repo.PutCatalog(ctx, tid, t0.Add(time.Duration(1-i)*time.Minute), json.RawMessage(s)); err != nil {
			t.Fatal(err)
		}
	}
	// The same instant again keeps the first.
	if err := f.repo.PutCatalog(ctx, tid, t0, json.RawMessage(`{"n":9}`)); err != nil {
		t.Fatal(err)
	}
	times, err := f.repo.CatalogTimes(ctx, tid)
	if err != nil || len(times) != 2 || !times[0].Equal(t0) || !times[1].Equal(t0.Add(time.Minute)) {
		t.Fatalf("times = %v, %v", times, err)
	}
	got, err := f.repo.Catalog(ctx, tid, t0)
	if err != nil || string(got) != `{"n":1}` {
		t.Errorf("catalog at t0 = %s, %v", got, err)
	}
	// A time no snapshot was read at has none.
	if _, err := f.repo.Catalog(ctx, tid, t0.Add(time.Hour)); err == nil {
		t.Error("a snapshot that was never stored was read")
	}
}

// TestEventsOnce: an event detected twice, as capture does when it
// resumes from a segment's start, is recorded once; a different event at
// the same instant is recorded too.
func TestEventsOnce(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tid, _ := f.repo.PutTargetInfo(ctx, TargetInfo{Name: "prod-pg", Engine: "postgres"})
	at := time.Date(2026, 11, 29, 14, 3, 12, 0, time.UTC)
	e := Event{Target: tid, Type: "DROP TABLE", Object: "public.orders", Database: "app", XID: "8812", LSN: "0/3A00F128", Position: "0/3A00F128", Time: at}
	for i := range 3 {
		created, err := f.repo.PutEvent(ctx, e)
		if err != nil || created != (i == 0) {
			t.Fatalf("recording it a %d. time: new %v, %v", i+1, created, err)
		}
	}
	other := e
	other.Object = "public.order_items"
	if created, err := f.repo.PutEvent(ctx, other); err != nil || !created {
		t.Fatalf("another event: new %v, %v", created, err)
	}
	all, err := f.repo.Events(ctx, tid, time.Time{})
	if err != nil || len(all) != 2 || all[0].Database != "app" {
		t.Errorf("events = %+v, %v", all, err)
	}
}
