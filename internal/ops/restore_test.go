// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeebo/blake3"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// restoreEngine is the fake engine with a Restore that reads every
// archive, hashing it, and starts an instance over the data directory.
type restoreEngine struct {
	*fakeEngine
	be     backend.Backend
	fail   error
	sums   map[string][32]byte
	sizes  map[string]int64
	locked bool
}

func (e *restoreEngine) Restore(ctx context.Context, req engine.RestoreRequest, start engine.StartFunc) (instance.Instance, *engine.Reached, error) {
	_ = e.be.List(ctx, "locks/", func(oi backend.ObjectInfo) error {
		if strings.Contains(oi.Key, "shared") {
			e.locked = true
		}
		return nil
	})
	e.sums, e.sizes = map[string][32]byte{}, map[string]int64{}
	for _, name := range req.Archives.Names() {
		h := blake3.New()
		n := int64(0)
		cw := &countingWriter{w: h, onBytes: func(k int64) { n += k }}
		if err := req.Archives.Archive(ctx, name, cw); err != nil {
			return nil, nil, err
		}
		var sum [32]byte
		h.Sum(sum[:0])
		e.sums[name], e.sizes[name] = sum, n
	}
	if err := os.WriteFile(filepath.Join(req.DataDir, "PG_VERSION"), []byte("17\n"), 0o600); err != nil {
		return nil, nil, err
	}
	if e.fail != nil {
		return nil, nil, e.fail
	}
	inst, err := start(ctx, "17", req.DataDir)
	if err != nil {
		return nil, nil, err
	}
	return inst, &engine.Reached{Position: req.Backup.End}, nil
}

// fakeStarter starts fake instances and remembers the specs.
type fakeStarter struct {
	specs []instance.Spec
	inst  *fakeInstance   // the last started
	all   []*fakeInstance // every one started
}

// allStopped reports whether every instance started was stopped.
func (s *fakeStarter) allStopped() bool {
	for _, i := range s.all {
		if !i.stopped.Load() {
			return false
		}
	}
	return true
}

type fakeInstance struct{ stopped atomic.Bool }

func (*fakeInstance) Conn() instance.Conn {
	return instance.Conn{Host: "127.0.0.1", Port: 1, User: "pentym_side"}
}
func (f *fakeInstance) Stop(context.Context) error { f.stopped.Store(true); return nil }

func (s *fakeStarter) Start(_ context.Context, spec instance.Spec) (instance.Instance, error) {
	s.specs = append(s.specs, spec)
	s.inst = &fakeInstance{}
	s.all = append(s.all, s.inst)
	return s.inst, nil
}

func (f *fixture) restore(t *testing.T, e engine.Engine, starter Starter, workDir string) *Restore {
	t.Helper()
	return &Restore{
		Repo: f.admin(t), Engine: e, Target: engine.Target{Name: "prod-pg"},
		Instances: starter, WorkDir: workDir,
		Identity: repo.Identity{User: "ada", Host: "admin-1"}, Telemetry: f.tel,
	}
}

func sumOf(r io.Reader) [32]byte {
	h := blake3.New()
	_, _ = io.Copy(h, r)
	var s [32]byte
	h.Sum(s[:0])
	return s
}

func TestRestore(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	first, err := f.backup(&fakeEngine{baseSize: 3 << 20, seed: 1}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.backup(&fakeEngine{baseSize: 5 << 20, seed: 2}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "work")

	// The latest snapshot by default.
	e := &restoreEngine{fakeEngine: &fakeEngine{}, be: f.be}
	st := &fakeStarter{}
	var read int64
	o := f.restore(t, e, st, work)
	o.OnBytes = func(n int64) { read += n }
	res, err := o.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Snapshot.ID != second.Snapshot.ID || res.Reached.Position != "0/2000100" || !res.Reached.Time.Equal(res.Snapshot.End) {
		t.Errorf("restored %s, reached %+v; want the latest, %s", res.Snapshot.ID, res.Reached, second.Snapshot.ID)
	}
	if e.sums["base.tar"] != sumOf(stream(2, 5<<20)) || e.sizes["16384.tar"] != 10000 || e.sizes["backup_manifest"] == 0 {
		t.Errorf("archives read back wrong: sizes %v", e.sizes)
	}
	if read != res.Snapshot.TotalSize() {
		t.Errorf("progress counted %d bytes of %d", read, res.Snapshot.TotalSize())
	}
	if !e.locked {
		t.Error("the restore ran without a shared lock")
	}
	if len(st.specs) != 1 || st.specs[0].Engine != "postgres" || st.specs[0].Version != "17" ||
		st.specs[0].DataDir != res.DataDir || st.specs[0].RunID != res.RunID || filepath.Dir(res.DataDir) != work {
		t.Errorf("specs = %+v, data dir %s", st.specs, res.DataDir)
	}
	if j := f.lastJournal(t); j.Operation != "restore" || j.Result != repo.ResultOK || j.Target == "" {
		t.Errorf("journal = %+v", j)
	}
	f.noLocks(t)
	if err := res.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(res.DataDir); !errors.Is(err, os.ErrNotExist) || !st.inst.stopped.Load() {
		t.Errorf("Close left the data directory (%v) or the instance running", err)
	}

	// A chosen snapshot.
	o = f.restore(t, e, &fakeStarter{}, work)
	o.SnapshotID = first.Snapshot.ID
	res, err = o.Run(ctx)
	if err != nil || res.Snapshot.ID != first.Snapshot.ID || e.sums["base.tar"] != sumOf(stream(1, 3<<20)) {
		t.Fatalf("chosen snapshot: %v", err)
	}
	_ = res.Close(ctx)
}

func TestRestoreRefusals(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	work := filepath.Join(t.TempDir(), "work")
	e := &restoreEngine{fakeEngine: &fakeEngine{}, be: f.be}

	var me *msg.Error
	if _, err := f.restore(t, e, &fakeStarter{}, work).Run(ctx); !errors.As(err, &me) || me.Code != msg.ExitNotFound ||
		me.Message.Fact != "the repository has no snapshots of prod-pg" {
		t.Errorf("no snapshots: %v", err)
	}
	b, err := f.backup(&fakeEngine{baseSize: 1 << 20, seed: 3}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := f.restore(t, e, &fakeStarter{}, work)
	o.SnapshotID = strings.Repeat("ab", 16)
	if _, err := o.Run(ctx); !errors.As(err, &me) || me.Code != msg.ExitNotFound {
		t.Errorf("unknown snapshot: %v", err)
	}
	o = f.restore(t, e, &fakeStarter{}, work)
	o.Target.Name, o.SnapshotID = "other-pg", b.Snapshot.ID
	if _, err := o.Run(ctx); !errors.As(err, &me) || me.Code != msg.ExitUsage {
		t.Errorf("another target's snapshot: %v", err)
	}
	// A failing engine leaves no directory behind.
	e.fail = errors.New("the server would not start")
	if _, err := f.restore(t, e, &fakeStarter{}, work).Run(ctx); !errors.Is(err, e.fail) {
		t.Errorf("failing engine: %v", err)
	}
	if entries, _ := os.ReadDir(work); len(entries) != 0 {
		t.Errorf("a failed restore left %v", entries)
	}
	if j := f.lastJournal(t); j.Operation != "restore" || j.Result == repo.ResultOK {
		t.Errorf("journal = %+v", j)
	}
	f.noLocks(t)
}

// TestRestoreConstantMemory restores a snapshot far larger than the memory
// the read may use. PENTYM_TEST_LARGE_MIB sets the size.
func TestRestoreConstantMemory(t *testing.T) {
	size := int64(256)
	if v, err := strconv.ParseInt(os.Getenv("PENTYM_TEST_LARGE_MIB"), 10, 64); err == nil && v > 0 {
		size = v
	}
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.backup(&fakeEngine{baseSize: size << 20, seed: 9}).Run(ctx); err != nil {
		t.Fatal(err)
	}
	var peak atomic.Uint64
	done := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var ms runtime.MemStats
		for {
			runtime.GC()
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
			select {
			case <-done:
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()
	e := &restoreEngine{fakeEngine: &fakeEngine{}, be: f.be}
	res, err := f.restore(t, e, &fakeStarter{}, filepath.Join(t.TempDir(), "work")).Run(ctx)
	close(done)
	<-sampled
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Close(ctx)
	if e.sizes["base.tar"] != size<<20 {
		t.Fatalf("read %d bytes", e.sizes["base.tar"])
	}
	const limit = 200 << 20
	p := peak.Load()
	t.Logf("restored %d MiB with a peak live heap of %d MiB", size, p>>20)
	if p > limit {
		t.Errorf("peak live heap %d MiB exceeds %d MiB", p>>20, limit>>20)
	}
}

// extractEngine restores like restoreEngine, then records the extraction
// asked for, and rewinds by writing a file.
type extractEngine struct {
	*restoreEngine
	got     engine.ExtractRequest
	stopped bool
	rewound string
}

func (e *extractEngine) Extract(_ context.Context, from instance.Instance, _ engine.Target, req engine.ExtractRequest) (*engine.ExtractResult, error) {
	e.got = req
	e.stopped = from.(*fakeInstance).stopped.Load()
	return &engine.ExtractResult{Objects: []engine.Extracted{{Source: "public.orders", Name: "public.orders" + req.Suffix, Rows: 3}}}, nil
}

func (e *extractEngine) Rewind(ctx context.Context, _ engine.Target, req engine.RestoreRequest, start engine.StartFunc) (*engine.Reached, error) {
	inst, reached, err := e.Restore(ctx, req, start)
	if err != nil {
		return nil, err
	}
	e.rewound = req.DataDir
	return reached, inst.Stop(ctx)
}

// TestRestoreExtract: the side instance is up while tables are
// extracted, then stopped and removed; the safe name comes from the time
// restored to.
func TestRestoreExtract(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	b, err := f.backup(&fakeEngine{baseSize: 1 << 20, seed: 1}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "work")
	e := &extractEngine{restoreEngine: &restoreEngine{fakeEngine: &fakeEngine{}, be: f.be}}
	st := &fakeStarter{}
	o := f.restore(t, e, st, work)
	o.Extract = &engine.ExtractRequest{Objects: []string{"orders"}}
	o.Suffix = func(at time.Time) string { return "_recovered_" + at.UTC().Format("20060102") }
	res, err := o.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := "_recovered_" + b.Snapshot.End.UTC().Format("20060102")
	if e.got.Suffix != want || e.stopped || len(res.Extracted.Objects) != 1 || res.Extracted.Objects[0].Name != "public.orders"+want {
		t.Errorf("extract = %+v (stopped before: %v), result %+v", e.got, e.stopped, res.Extracted)
	}
	if !st.inst.stopped.Load() || res.Instance != nil {
		t.Error("the side instance was not stopped after the extraction")
	}
	if entries, _ := os.ReadDir(work); len(entries) != 0 {
		t.Errorf("the side instance's directory is left: %v", entries)
	}
	j, err := f.admin(t).Journal(ctx, time.Time{}, "")
	if err != nil || j[len(j)-1].Operation != "restore" || j[len(j)-1].Result != repo.ResultOK {
		t.Errorf("journal = %+v, %v", j, err)
	}
}

// TestRestoreRewind: a rewind writes into the directory given and keeps
// it; a directory that is not empty, or relative, is refused.
func TestRestoreRewind(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.backup(&fakeEngine{baseSize: 1 << 20, seed: 1}).Run(ctx); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "rewound")
	e := &extractEngine{restoreEngine: &restoreEngine{fakeEngine: &fakeEngine{}, be: f.be}}
	o := f.restore(t, e, &fakeStarter{}, filepath.Join(t.TempDir(), "work"))
	o.RewindDir = dir
	res, err := o.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e.rewound != dir || res.DataDir != dir {
		t.Errorf("rewound into %q, result %q", e.rewound, res.DataDir)
	}
	if err := res.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "PG_VERSION")); err != nil {
		t.Errorf("the rewound directory was not kept: %v", err)
	}
	for _, bad := range []string{dir, "relative/dir"} {
		o := f.restore(t, e, &fakeStarter{}, filepath.Join(t.TempDir(), "work"))
		o.RewindDir = bad
		var me *msg.Error
		if _, err := o.Run(ctx); !errors.As(err, &me) || me.Code != msg.ExitUsage {
			t.Errorf("rewind into %q = %v", bad, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "PG_VERSION")); err != nil {
		t.Error("a refused rewind touched the directory")
	}
}

// oplogEngine is a MongoDB fake: its snapshots end at an oplog position,
// and its Restore reads the oplog the plan gives it.
type oplogEngine struct {
	*restoreEngine
	req  engine.RestoreRequest
	read []string
}

func (*oplogEngine) Name() string { return "mongodb" }

func (e *oplogEngine) BaseBackup(ctx context.Context, t engine.Target, sink engine.ArchiveSink) (*engine.BaseBackup, error) {
	bb, err := e.fakeEngine.BaseBackup(ctx, t, sink)
	if err != nil {
		return nil, err
	}
	bb.EngineVersion, bb.Method, bb.Timeline = "8.0.4", "mongodump", ""
	bb.Start, bb.End = "4000000100:1", "4000000105:1"
	return bb, nil
}

func (e *oplogEngine) Restore(ctx context.Context, req engine.RestoreRequest, start engine.StartFunc) (instance.Instance, *engine.Reached, error) {
	e.req = req
	names, err := req.Logs.Names(ctx, req.Backup.End, "")
	if err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		data, err := req.Logs.Segment(ctx, n)
		if err != nil {
			return nil, nil, err
		}
		e.read = append(e.read, n+"="+string(data))
	}
	if _, err := req.Logs.Segment(ctx, "elsewhere"); err == nil {
		return nil, nil, errors.New("the log source served a batch outside the plan")
	}
	return e.restoreEngine.Restore(ctx, req, start)
}

// TestRestoreOplogPoint: a MongoDB restore to a time is planned from the
// stored oplog batches, which reach the engine with a work directory to
// stage them in; a time outside them is refused before anything starts.
func TestRestoreOplogPoint(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	e := &oplogEngine{restoreEngine: &restoreEngine{fakeEngine: &fakeEngine{baseSize: 1 << 20, seed: 1}, be: f.be}}
	b, err := f.backup(e).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := f.admin(t)
	tid := b.Snapshot.Target
	for _, bt := range [][2]uint32{{4000000100, 4000000110}, {4000000111, 4000000300}, {4000000400, 4000000500}} {
		data := fmt.Sprintf("entries %d-%d", bt[0], bt[1])
		if err := r.PutOplogBatch(ctx, tid, repo.OplogTS{T: bt[0], I: 1}, repo.OplogTS{T: bt[1], I: 1}, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	work := filepath.Join(t.TempDir(), "work")
	st := &fakeStarter{}
	o := f.restore(t, e, st, work)
	o.Point = engine.Point{Time: time.Unix(4000000200, 0)}
	res, err := o.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Close(ctx) }()
	// The batch after the time's second comes too: it may hold entries
	// written before the time.
	want := []string{"4000000100.0000000001-4000000110.0000000001=entries 4000000100-4000000110",
		"4000000111.0000000001-4000000300.0000000001=entries 4000000111-4000000300",
		"4000000400.0000000001-4000000500.0000000001=entries 4000000400-4000000500"}
	if strings.Join(e.read, "|") != strings.Join(want, "|") {
		t.Errorf("read %q", e.read)
	}
	if e.req.WorkDir != work || e.req.Point != o.Point || e.req.Backup.End != "4000000105:1" || res.Snapshot.ID != b.Snapshot.ID {
		t.Errorf("request %+v, snapshot %s", e.req, res.Snapshot.ID)
	}
	// A time past the newest stored entry is refused, naming what can be
	// reached, before any instance starts.
	o = f.restore(t, e, st, work)
	o.Point = engine.Point{Time: time.Unix(4000000600, 0)}
	o.When = func(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
	starts := len(st.specs)
	var me *msg.Error
	if _, err := o.Run(ctx); !errors.As(err, &me) || me.Message.ID != IDUnreachable || len(st.specs) != starts ||
		!strings.HasSuffix(me.Message.Next, " to 4000000500") {
		t.Errorf("a time past the oplog = %v (started %d)", err, len(st.specs)-starts)
	}
}
