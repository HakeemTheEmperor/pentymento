// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package backend

import (
	"context"
	"errors"
	"io"
	"time"
)

// Observer is told about every request a backend makes: its operation
// (put, get, stat, list or delete), how long it took, and its error.
// A missing object, or one that already exists on a conditional put, is
// an answer rather than a failure: err is nil for those.
type Observer func(op string, d time.Duration, err error)

// Observe wraps a backend so obs sees every request, for metrics. A Get
// is timed until its first byte, not to the end of the body.
func Observe(be Backend, obs Observer) Backend {
	o := &observed{be: be, obs: obs}
	if bi, ok := be.(BucketInspector); ok {
		return &observedInspector{observed: o, bi: bi}
	}
	if tc, ok := be.(TempCleaner); ok {
		return &observedCleaner{observed: o, tc: tc}
	}
	return o
}

type observed struct {
	be  Backend
	obs Observer
}

func (o *observed) note(op string, start time.Time, err error) {
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrExists) {
		err = nil
	}
	o.obs(op, time.Since(start), err)
}

func (o *observed) Put(ctx context.Context, key string, r io.Reader, opts PutOptions) error {
	start := time.Now()
	err := o.be.Put(ctx, key, r, opts)
	o.note("put", start, err)
	return err
}

func (o *observed) Get(ctx context.Context, key string, rng *Range) (io.ReadCloser, error) {
	start := time.Now()
	rc, err := o.be.Get(ctx, key, rng)
	o.note("get", start, err)
	return rc, err
}

func (o *observed) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	start := time.Now()
	oi, err := o.be.Stat(ctx, key)
	o.note("stat", start, err)
	return oi, err
}

func (o *observed) List(ctx context.Context, prefix string, fn func(ObjectInfo) error) error {
	start := time.Now()
	err := o.be.List(ctx, prefix, fn)
	o.note("list", start, err)
	return err
}

func (o *observed) Delete(ctx context.Context, key string) error {
	start := time.Now()
	err := o.be.Delete(ctx, key)
	o.note("delete", start, err)
	return err
}

func (o *observed) Capabilities() Capabilities { return o.be.Capabilities() }

// observedInspector keeps a bucket backend's settings reachable.
type observedInspector struct {
	*observed
	bi BucketInspector
}

func (o *observedInspector) BucketSettings(ctx context.Context) (BucketSettings, error) {
	return o.bi.BucketSettings(ctx)
}

// observedCleaner keeps a local backend's clean-up reachable.
type observedCleaner struct {
	*observed
	tc TempCleaner
}

func (o *observedCleaner) CleanTemp(ctx context.Context, olderThan time.Duration) (int, error) {
	return o.tc.CleanTemp(ctx, olderThan)
}
