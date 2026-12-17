// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package retention

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend/local"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/crypto"
	"github.com/HakeemTheEmperor/pentymento/internal/lock"
	"github.com/HakeemTheEmperor/pentymento/internal/ops"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
)

var fastKDF = crypto.KDFParams{Name: "argon2id", MemoryKiB: 8 << 10, Time: 1, Threads: 1}

// newRepo creates an encrypted repository on local storage, unlocked with
// a full slot, and one opened with an agent slot.
func newRepo(t *testing.T) (full, agentRepo *repo.Repository) {
	t.Helper()
	ctx := context.Background()
	be, err := local.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := crypto.Generate()
	if err != nil {
		t.Fatal(err)
	}
	fs, err := crypto.NewPassphraseSlot("admin", m.Unlocked(), secrets.New([]byte("admin")), fastKDF)
	if err != nil {
		t.Fatal(err)
	}
	as, err := crypto.NewPassphraseSlot("agent", m.Unlocked().Agent(), secrets.New([]byte("agent")), fastKDF)
	if err != nil {
		t.Fatal(err)
	}
	r, err := repo.Create(ctx, be, repo.NewConfig(false, true, time.Now()), m, []*crypto.Slot{fs, as})
	if err != nil {
		t.Fatal(err)
	}
	a, err := repo.Open(ctx, be)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.UnlockWith(ctx, secrets.New([]byte("agent")), repo.UnlockOptions{}); err != nil {
		t.Fatal(err)
	}
	return r, a
}

func data(seed uint64, n int) []byte {
	rng := rand.New(rand.NewPCG(seed, seed)) // #nosec G404 -- test data
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rng.Uint32()) // #nosec G115 -- truncation intended
	}
	return b
}

// pgFixture is a Postgres target with a snapshot a day for ten days, each
// starting in its own WAL segment (snapshot i in segment i+1), WAL from
// segment 1 to 11, a pinned snapshot, and a second target whose last three
// backups failed.
type pgFixture struct {
	r     *repo.Repository
	now   time.Time
	tid   string
	snaps []*repo.Snapshot // oldest first
	other string
	cfg   *config.Config
}

const segSize = 16 << 20

func newPGFixture(t *testing.T) *pgFixture {
	t.Helper()
	ctx := context.Background()
	r, _ := newRepo(t)
	// Every pack is written now; prune runs 26 hours later, past the
	// safety margin.
	f := &pgFixture{r: r, now: time.Now().Add(26 * time.Hour).UTC()}
	var err error
	if f.tid, err = r.PutTargetInfo(ctx, repo.TargetInfo{Name: "prod-pg", Engine: "postgres"}); err != nil {
		t.Fatal(err)
	}
	if f.other, err = r.PutTargetInfo(ctx, repo.TargetInfo{Name: "prod-mg", Engine: "mongodb"}); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		end := f.now.Add(time.Duration(i-10) * 24 * time.Hour)
		r.Now = func() time.Time { return end }
		idx, err := r.LoadIndex(ctx)
		if err != nil {
			t.Fatal(err)
		}
		start := fmt.Sprintf("0/%X", (i+1)*segSize+0x28)
		s, _, err := r.WriteSnapshot(ctx, idx, bytes.NewReader(data(uint64(i), 256<<10)), repo.Snapshot{
			Target: f.tid, Engine: "postgres", StartPosition: start, EndPosition: start, WALSegmentSize: segSize,
		}, repo.WriteOptions{Workers: 2})
		if err != nil {
			t.Fatal(err)
		}
		f.snaps = append(f.snaps, s)
	}
	for n := 1; n <= 11; n++ {
		if err := r.PutWALSegment(ctx, f.tid, 1, fmt.Sprintf("00000001%08X%08X", 0, n), data(uint64(100+n), 4096)); err != nil {
			t.Fatal(err)
		}
	}
	r.Now = func() time.Time { return f.now.Add(-20 * 24 * time.Hour) }
	if err := r.SetPin(ctx, repo.Identity{User: "u", Host: "h"}, f.snaps[1].ID, true, "pre-migration"); err != nil {
		t.Fatal(err)
	}
	// prod-mg: one snapshot, then three failed backups.
	r.Now = func() time.Time { return f.now.Add(-5 * 24 * time.Hour) }
	idx, _ := r.LoadIndex(ctx)
	for i := range 2 {
		if _, _, err := r.WriteSnapshot(ctx, idx, bytes.NewReader(data(uint64(50+i), 64<<10)), repo.Snapshot{Target: f.other, Engine: "mongodb"}, repo.WriteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		at := f.now.Add(time.Duration(-4+i) * 24 * time.Hour)
		r.Now = func() time.Time { return at }
		if err := r.BeginOperation(repo.Identity{User: "u", Host: "h"}, "backup", f.other, "", secrets.Ref{}).Finish(ctx, repo.ResultOK, errors.New("refused")); err != nil {
			t.Fatal(err)
		}
	}
	r.Now = nil
	off := 0
	f.cfg = &config.Config{
		Targets: map[string]config.Target{"prod-pg": {Engine: "postgres"}, "prod-mg": {Engine: "mongodb"}},
		Retention: config.Retention{PITRWindow: config.Duration(3 * 24 * time.Hour), Snapshots: config.SnapshotRules{
			KeepLast: new(1), KeepDaily: &off, KeepWeekly: &off, KeepMonthly: &off,
		}},
	}
	return f
}

func (f *pgFixture) prune() *Prune {
	return &Prune{Repo: f.r, Config: f.cfg, Identity: repo.Identity{User: "u", Host: "h"},
		Telemetry: telemetry.New(nil, telemetry.NewMetrics()), Now: func() time.Time { return f.now }}
}

func ids(ss []repo.Snapshot) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.ID)
	}
	slices.Sort(out)
	return out
}

func TestPrune(t *testing.T) {
	f := newPGFixture(t)
	ctx := context.Background()
	p := f.prune()
	pl, err := p.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pg, mg TargetPlan
	for _, tp := range pl.Targets {
		switch tp.ID {
		case f.tid:
			pg = tp
		case f.other:
			mg = tp
		}
	}
	// The window starts 3 days ago: snapshot 7, which ended just then, is
	// the anchor; 9 is the newest; 1 is pinned. The rest go.
	if pg.Anchor == nil || pg.Anchor.ID != f.snaps[7].ID {
		t.Fatalf("anchor = %+v", pg.Anchor)
	}
	wantKept := []string{f.snaps[1].ID, f.snaps[7].ID, f.snaps[9].ID}
	slices.Sort(wantKept)
	var keptIDs []string
	for _, d := range pg.Decisions {
		if d.Keep() {
			keptIDs = append(keptIDs, d.Snapshot.ID)
		}
	}
	slices.Sort(keptIDs)
	if !slices.Equal(keptIDs, wantKept) {
		t.Errorf("prod-pg keeps %v, want %v", keptIDs, wantKept)
	}
	if !mg.Refused || mg.FailedBackups != 3 || len(mg.Forgotten()) != 0 || len(pl.Refused()) != 1 {
		t.Errorf("prod-mg: %+v", mg)
	}
	// The anchor starts in segment 8: segments 1 to 7 go.
	if len(pl.Logs) != 7 {
		t.Errorf("%d log segments to delete, want 7: %+v", len(pl.Logs), pl.Logs)
	}
	if pl.GC == nil || pl.GC.Deleted == 0 {
		t.Errorf("garbage estimate: %+v", pl.GC)
	}
	// Planning changes nothing.
	if snaps, _ := f.r.Snapshots(ctx); len(snaps) != 12 {
		t.Fatalf("%d snapshots after planning", len(snaps))
	}

	// Two writes a crash interrupted: one long ago, one within the margin.
	root := f.r.Backend().(*local.Backend).Root()
	stale, fresh := filepath.Join(root, "data", ".tmp-stale"), filepath.Join(root, "data", ".tmp-fresh")
	for _, p := range []string{stale, fresh} {
		if err := os.WriteFile(p, []byte("half a pack"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(stale, time.Time{}, time.Now().Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}

	res, err := p.Run(ctx, pl)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) || res.TempFiles != 1 {
		t.Errorf("the old temporary file: %v; %d removed, want 1", err, res.TempFiles)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("the recent temporary file: %v", err)
	}
	if res.GCDone == nil || res.GCDone.Deleted != pl.GC.Deleted {
		t.Errorf("collected %+v, estimated %+v", res.GCDone, pl.GC)
	}
	snaps, err := f.r.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pgLeft []repo.Snapshot
	for _, s := range snaps {
		if s.Target == f.tid {
			pgLeft = append(pgLeft, s)
		}
	}
	if got := ids(pgLeft); !slices.Equal(got, wantKept) || len(snaps) != 5 {
		t.Errorf("snapshots left: %v (and %d in all)", got, len(snaps))
	}
	idx, err := f.r.LoadIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		if err := f.r.ReadSnapshot(ctx, idx, &s, io.Discard); err != nil {
			t.Errorf("snapshot %s after prune: %v", s.ID, err)
		}
	}
	segs, err := f.r.WALSegments(ctx, f.tid)
	if err != nil || len(segs) != 4 || segs[0].Name != "000000010000000000000008" {
		t.Errorf("WAL left: %+v, %v", segs, err)
	}
	// The window still reaches back past the configured 3 days.
	w := ops.PostgresWindow(pgLeft, segs, nil)
	if !w.PITR || w.Start.After(f.now.Add(-3*24*time.Hour)) {
		t.Errorf("window after prune: %+v", w)
	}
	if rep, err := f.r.Check(ctx, repo.CheckOptions{Full: true}); err != nil || rep.Errors() > 0 {
		t.Errorf("check after prune: %v, %+v", err, rep)
	}
	entries, err := f.r.Journal(ctx, time.Time{}, "")
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.Operation != "prune" || last.Result != repo.ResultOK || !strings.Contains(last.Detail, "forgot 7 snapshots") ||
		!strings.Contains(last.Detail, "deleted 7 log segments") {
		t.Errorf("journal entry: %+v", last)
	}
	// A second run finds nothing to do.
	pl2, err := p.Plan(ctx)
	if err != nil || !pl2.Empty() {
		t.Errorf("second plan: %+v, %v", pl2, err)
	}
}

// TestPruneDuringBackup: while a backup holds its shared lock, prune's
// phase 1 runs, garbage collection does not, and nothing the backup or
// the remaining snapshots use is lost; the next run collects.
func TestPruneDuringBackup(t *testing.T) {
	f := newPGFixture(t)
	ctx := context.Background()
	backup, err := lock.NewLocks(f.r.Backend(), lock.CurrentHolder("u", "db1", "")).AcquireShared(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := f.prune()
	pl, err := p.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(ctx, pl)
	if !errors.Is(err, lock.ErrBlocked) || res.GCDone != nil {
		t.Fatalf("prune during a backup = %+v, %v; want garbage collection blocked", res.GCDone, err)
	}
	if snaps, _ := f.r.Snapshots(ctx); len(snaps) != 5 {
		t.Errorf("phase 1 did not run: %d snapshots", len(snaps))
	}
	entries, _ := f.r.Journal(ctx, time.Time{}, "")
	if last := entries[len(entries)-1]; last.Operation != "prune" || last.Result != repo.ResultFailed {
		t.Errorf("journal entry: %+v", last)
	}
	// The backup, the newest, commits a snapshot that shares all its data
	// with a forgotten one, whose pack garbage collection has not deleted.
	f.r.Now = func() time.Time { return f.now }
	defer func() { f.r.Now = nil }()
	idx, err := f.r.LoadIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := f.r.WriteSnapshot(ctx, idx, bytes.NewReader(data(0, 256<<10)), repo.Snapshot{Target: f.tid, Engine: "postgres"}, repo.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.Release(ctx); err != nil {
		t.Fatal(err)
	}
	pl, err = p.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range pl.Targets {
		for _, sn := range tp.Forgotten() {
			if sn.ID == s.ID {
				t.Fatal("the backup's snapshot is forgotten")
			}
		}
	}
	if res, err = p.Run(ctx, pl); err != nil || res.GCDone == nil {
		t.Fatalf("after the backup: %+v, %v", res, err)
	}
	if idx, err = f.r.LoadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.r.ReadSnapshot(ctx, idx, s, io.Discard); err != nil {
		t.Errorf("the backup's snapshot after prune: %v", err)
	}
}

func TestPruneNeedsFullSlot(t *testing.T) {
	_, a := newRepo(t)
	p := &Prune{Repo: a, Config: &config.Config{}, Telemetry: telemetry.New(nil, nil)}
	if _, err := p.Plan(context.Background()); !errors.Is(err, repo.ErrNoPrivateKey) {
		t.Errorf("an agent slot = %v", err)
	}
}

func TestBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}
