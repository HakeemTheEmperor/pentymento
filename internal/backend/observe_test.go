// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package backend_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/backend/backendtest"
	"github.com/HakeemTheEmperor/pentymento/internal/backend/local"
)

// TestObserve: the wrapper keeps the backend's behaviour (the
// conformance suite), and reports each request with misses and
// conflicts as answers, not errors.
func TestObserve(t *testing.T) {
	backendtest.Run(t, func(*testing.T) backend.Backend {
		return backend.Observe(backendtest.NewMemory(), func(string, time.Duration, error) {})
	})
	var mu sync.Mutex
	got := map[string]int{}
	failed := map[string]int{}
	be := backend.Observe(backendtest.NewMemory(), func(op string, _ time.Duration, err error) {
		mu.Lock()
		defer mu.Unlock()
		got[op]++
		if err != nil {
			failed[op]++
		}
	})
	ctx := context.Background()
	_ = be.Put(ctx, "a", bytes.NewReader([]byte("1")), backend.PutOptions{IfNotExists: true})
	_ = be.Put(ctx, "a", bytes.NewReader([]byte("1")), backend.PutOptions{IfNotExists: true}) // exists: an answer
	if _, err := be.Get(ctx, "missing", nil); !errors.Is(err, backend.ErrNotFound) {
		t.Fatal(err)
	}
	_, _ = be.Stat(ctx, "a")
	_ = be.List(ctx, "", func(backend.ObjectInfo) error { return nil })
	_ = be.Delete(ctx, "a")
	_ = be.Put(ctx, "b", bytes.NewReader([]byte("2")), backend.PutOptions{})
	_ = be.List(ctx, "", func(backend.ObjectInfo) error { return errors.New("stop") }) // a failed listing
	want := map[string]int{"put": 3, "get": 1, "stat": 1, "list": 2, "delete": 1}
	for op, n := range want {
		if got[op] != n {
			t.Errorf("%s observed %d times, want %d", op, got[op], n)
		}
	}
	if failed["put"] != 0 || failed["get"] != 0 || failed["list"] != 1 {
		t.Errorf("failures = %v", failed)
	}
}

// TestObserveOptional: what only some backends can do stays reachable
// through the wrapper, and is not claimed for the others.
func TestObserveOptional(t *testing.T) {
	be, err := local.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	obs := func(string, time.Duration, error) {}
	if _, ok := backend.Observe(be, obs).(backend.TempCleaner); !ok {
		t.Error("the wrapped local backend cannot clean up temporary files")
	}
	mem := backend.Observe(backendtest.NewMemory(), obs)
	if _, ok := mem.(backend.TempCleaner); ok {
		t.Error("the wrapped memory backend claims to clean up temporary files")
	}
}
