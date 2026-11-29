// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// pruneEnv is a repository with two backups of prod-pg and a policy that
// keeps only the last snapshot.
func pruneEnv(t *testing.T) (*cliEnv, []snapshotInfo) {
	t.Helper()
	c := backupEnv(t, "env:K1")
	cfg, _ := os.ReadFile(c.config)
	cfg = append(cfg, []byte("retention:\n  snapshots:\n    keep_last: 1\n    keep_daily: 0\n    keep_weekly: 0\n    keep_monthly: 0\n")...)
	if err := os.WriteFile(c.config, cfg, 0o600); err != nil { // #nosec G703 -- the test's own config
		t.Fatal(err)
	}
	for range 2 {
		if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
			t.Fatalf("backup: %d %s", r.code, r.stderr)
		}
	}
	return c, c.snapshots()
}

// snapshots lists the snapshots, oldest first.
func (c *cliEnv) snapshots() []snapshotInfo {
	c.t.Helper()
	r := c.runFake("--json", "list")
	var doc struct{ Snapshots []snapshotInfo }
	if r.code != msg.ExitOK || json.Unmarshal([]byte(r.stdout), &doc) != nil {
		c.t.Fatalf("list: %d %s %s", r.code, r.stdout, r.stderr)
	}
	return doc.Snapshots
}

// runAt runs pentym with the fake engine and a clock moved on by d.
func (c *cliEnv) runAt(d time.Duration, stdin string, interactive bool, args ...string) result {
	c.t.Helper()
	var stdout, stderr bytes.Buffer
	a := newApp(strings.NewReader(stdin), &stdout, &stderr, func(k string) string { return c.env[k] })
	a.engineFor, a.interactive = fakeEngines, interactive
	a.clock = func() time.Time { return time.Now().Add(d) }
	code := a.execute(context.Background(), append([]string{"--config", c.config}, args...))
	return result{code, stdout.String(), stderr.String()}
}

func prunePlan(t *testing.T, r result) pruneReport {
	t.Helper()
	var rep pruneReport
	if r.code != msg.ExitOK || json.Unmarshal([]byte(r.stdout), &rep) != nil {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	return rep
}

func TestPrune(t *testing.T) {
	c, snaps := pruneEnv(t)
	if len(snaps) != 2 {
		t.Fatalf("%d snapshots", len(snaps))
	}
	older, newer := snaps[0], snaps[1]
	if older.End.After(newer.End) {
		older, newer = newer, older
	}
	const later = 48 * time.Hour // past the packs' safety margin

	// A dry run shows the plan and deletes nothing.
	rep := prunePlan(t, c.runAt(later, "", false, "--json", "prune", "--dry-run"))
	if !rep.DryRun || len(rep.Targets) != 1 || len(rep.Targets[0].Snapshots) != 2 || rep.MarginSeconds < 24*3600 {
		t.Fatalf("dry run = %+v", rep)
	}
	for _, s := range rep.Targets[0].Snapshots {
		if s.Keep != (s.ID == newer.ID) {
			t.Errorf("snapshot %s: keep = %v, reasons %v", s.ID, s.Keep, s.Reasons)
		}
	}
	// The fake engine's backups are identical, so they share their packs.
	if rep.Garbage == nil || rep.Garbage.Used != 1 || rep.Collected != nil {
		t.Errorf("garbage estimate %+v, collected %+v", rep.Garbage, rep.Collected)
	}
	if r := c.runAt(later, "", false, "prune", "--dry-run"); r.code != msg.ExitOK ||
		!strings.Contains(r.stdout, "prod-pg") || !strings.Contains(r.stderr, "✓ dry run: nothing was deleted") {
		t.Errorf("dry run text: %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if len(c.snapshots()) != 2 {
		t.Fatal("a dry run deleted a snapshot")
	}

	// A pinned snapshot is kept, for that reason.
	if r := c.runFake("pin", older.ID, "--reason", "pre-migration"); r.code != msg.ExitOK ||
		!strings.Contains(r.stderr, "✓ prod-pg: snapshot "+older.ID+" pinned (pre-migration)") {
		t.Fatalf("pin: %d %s", r.code, r.stderr)
	}
	rep = prunePlan(t, c.runAt(later, "", false, "--json", "prune", "--dry-run"))
	for _, s := range rep.Targets[0].Snapshots {
		if s.ID == older.ID && (!s.Keep || strings.Join(s.Reasons, ",") != "pinned") {
			t.Errorf("pinned snapshot: %+v", s)
		}
	}
	if r := c.runFake("--json", "unpin", older.ID); r.code != msg.ExitOK || !strings.Contains(r.stdout, `"pinned": false`) {
		t.Fatalf("unpin: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// Declined at the prompt, nothing is deleted.
	r := c.runAt(later, "n\n", true, "prune")
	if r.code != msg.ExitDeclined || !strings.Contains(r.stderr, "delete these? [y/N] ") ||
		!strings.Contains(r.stderr, "✗ prune declined; nothing was deleted") {
		t.Fatalf("declined: %d\nstderr: %s", r.code, r.stderr)
	}
	if len(c.snapshots()) != 2 {
		t.Fatal("a declined prune deleted a snapshot")
	}

	// Without a terminal it prunes, as from cron.
	r = c.runAt(later, "", false, "prune")
	if r.code != msg.ExitOK || !strings.Contains(r.stderr, "✓ pruned: forgot 1 snapshot") {
		t.Fatalf("prune: %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if left := c.snapshots(); len(left) != 1 || left[0].ID != newer.ID {
		t.Errorf("snapshots left: %+v", left)
	}
	var ops []string
	for _, e := range c.journal() {
		ops = append(ops, e.Operation)
	}
	if got := strings.Join(ops, ","); !strings.Contains(got, "pin,unpin") || !strings.HasSuffix(got, "prune") {
		t.Errorf("journal: %s", got)
	}
	if j := c.journal(); j[len(j)-1].Result != repo.ResultOK || !strings.Contains(j[len(j)-1].Detail, "deleted") {
		t.Errorf("prune journal entry: %+v", j[len(j)-1])
	}
	// Nothing left to do.
	if r := c.runAt(later, "", false, "prune"); r.code != msg.ExitOK || !strings.Contains(r.stderr, "✓ nothing to prune") {
		t.Errorf("second prune: %d %s", r.code, r.stderr)
	}
	if r := c.pentym("check", "--full"); r.code != msg.ExitOK {
		t.Errorf("check after prune: %d %s", r.code, r.stderr)
	}
}

func TestPinErrors(t *testing.T) {
	c, _ := pruneEnv(t)
	if r := c.runFake("pin", strings.Repeat("ab", 16)); r.code != msg.ExitNotFound || !strings.Contains(r.stderr, "no snapshot") {
		t.Errorf("a missing snapshot: %d %s", r.code, r.stderr)
	}
	if r := c.runFake("pin", "nope"); r.code == msg.ExitOK {
		t.Errorf("a malformed ID: %d %s", r.code, r.stderr)
	}
}

// TestPruneNeedsFullSlot: prune refuses an agent slot.
func TestPruneNeedsFullSlot(t *testing.T) {
	c, _ := pruneEnv(t)
	c.setKey("env:KA")
	if r := c.runFake("prune", "--dry-run"); r.code == msg.ExitOK {
		t.Errorf("prune with an agent slot: %d %s", r.code, r.stderr)
	}
}
