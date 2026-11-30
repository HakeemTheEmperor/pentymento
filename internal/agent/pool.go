// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"context"
	"sync/atomic"
)

// Pool bounds the work the agent's jobs do at once: compression,
// encryption and uploads share it (SDD 9.1), so a backup and a capture
// loop together use no more than the agent allows.
type Pool struct {
	slots   chan struct{}
	waiting atomic.Int64
	// gauge, if set, is told the queue depth each time it changes.
	gauge func(int)
}

// observe reports the queue depth to gauge from now on; set it before
// the pool is used.
func (p *Pool) observe(gauge func(int)) {
	p.gauge = gauge
	gauge(0)
}

func (p *Pool) wait(delta int64) {
	n := p.waiting.Add(delta)
	if p.gauge != nil {
		p.gauge(int(n))
	}
}

// NewPool returns a pool of n slots (at least one).
func NewPool(n int) *Pool {
	if n < 1 {
		n = 1
	}
	return &Pool{slots: make(chan struct{}, n)}
}

// Size is the number of slots.
func (p *Pool) Size() int { return cap(p.slots) }

// Waiting is how many tasks wait for a slot: the upload queue depth.
func (p *Pool) Waiting() int { return int(p.waiting.Load()) }

// Do runs fn once a slot is free, or returns ctx's error.
func (p *Pool) Do(ctx context.Context, fn func() error) error {
	p.wait(1)
	select {
	case p.slots <- struct{}{}:
		p.wait(-1)
	case <-ctx.Done():
		p.wait(-1)
		return ctx.Err()
	}
	defer func() { <-p.slots }()
	return fn()
}
