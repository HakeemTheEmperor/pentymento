// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"context"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/ops"
)

// How often the agent refreshes the metrics it reads from the repository
// (SDD 10.2): the actual PITR window of each target it captures, and the
// bytes stored, which takes a listing of the whole repository.
const (
	WindowInterval = 5 * time.Minute
	UsageInterval  = time.Hour
)

// metricsLoop keeps the repository-derived metrics current until ctx
// ends: at once, then every WindowInterval and UsageInterval.
func (a *Agent) metricsLoop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	window := time.NewTicker(a.o.WindowInterval)
	usage := time.NewTicker(a.o.UsageInterval)
	defer window.Stop()
	defer usage.Stop()
	a.refreshUsage(ctx)
	a.refreshWindows(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.windowNow:
			a.refreshWindows(ctx)
		case <-window.C:
			a.refreshWindows(ctx)
		case <-usage.C:
			a.refreshUsage(ctx)
		}
	}
}

// refreshWindows sets pentym_pitr_window_seconds for every target this
// agent holds the lease of: the window actually covered, gaps included.
func (a *Agent) refreshWindows(ctx context.Context) {
	cfg := a.Config()
	for _, ts := range a.Status().Targets {
		if !ts.Holding {
			continue
		}
		st, err := ops.ReadTargetStatus(ctx, a.o.Repo, cfg, ts.Name, nil, nil, time.Now())
		if err != nil {
			if ctx.Err() == nil {
				a.log.Warn("could not read the recovery window for its metric", "target", ts.Name, "error", err)
			}
			continue
		}
		a.o.Telemetry.Metrics.PITRWindow.WithLabelValues(ts.Name).Set(st.Window.Actual().Seconds())
	}
}

// refreshUsage sets pentym_repo_bytes{kind}.
func (a *Agent) refreshUsage(ctx context.Context) {
	u, err := a.o.Repo.Usage(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("could not measure the repository for its metric", "error", err)
		}
		return
	}
	for kind, n := range u {
		a.o.Telemetry.Metrics.RepoBytes.WithLabelValues(kind).Set(float64(n))
	}
}
