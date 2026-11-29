// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// sideEngine is a MongoDB fake for verify's side-instance levels: its
// snapshot ends now, its Restore starts an instance and says where it
// stopped, and its contents check and log end are set by the test.
type sideEngine struct {
	*restoreEngine
	base     time.Time // the snapshot's end, as an oplog second
	mu       sync.Mutex
	points   []engine.Point
	opts     []engine.ContentsOptions
	invs     []string
	logEnd   *engine.Reached
	reached  func(p engine.Point) *engine.Reached
	findings []engine.Finding
	contErr  error
}

func (*sideEngine) Name() string { return "mongodb" }

func (e *sideEngine) pos(sec int64) string { return fmt.Sprintf("%d:1", e.base.Unix()+sec) }

func (e *sideEngine) BaseBackup(ctx context.Context, t engine.Target, sink engine.ArchiveSink) (*engine.BaseBackup, error) {
	bb, err := e.fakeEngine.BaseBackup(ctx, t, sink)
	if err != nil {
		return nil, err
	}
	bb.EngineVersion, bb.Method, bb.Timeline = "8.0.4", "mongodump", ""
	bb.Start, bb.End = engine.Position(e.pos(-1)), engine.Position(e.pos(0))
	return bb, nil
}

func (*sideEngine) Inventory(context.Context, engine.Target) (json.RawMessage, error) {
	return json.RawMessage(`{"databases":[{"name":"shop","collections":3}]}`), nil
}

func (e *sideEngine) Restore(ctx context.Context, req engine.RestoreRequest, start engine.StartFunc) (instance.Instance, *engine.Reached, error) {
	e.mu.Lock()
	e.points = append(e.points, req.Point)
	e.mu.Unlock()
	inst, r, err := e.restoreEngine.Restore(ctx, req, start)
	if err != nil {
		return nil, nil, err
	}
	if e.reached != nil {
		r = e.reached(req.Point)
	}
	return inst, r, nil
}

func (e *sideEngine) LogEnd(context.Context, engine.LogSource, engine.BaseBackup) (*engine.Reached, error) {
	return e.logEnd, nil
}

func (e *sideEngine) VerifyContents(_ context.Context, _ instance.Instance, inv json.RawMessage, opts engine.ContentsOptions) ([]engine.Finding, error) {
	e.opts, e.invs = append(e.opts, opts), append(e.invs, string(inv))
	return e.findings, e.contErr
}

// sideFixture backs up with the side engine and stores oplog batches
// after the snapshot, from its end to 60 seconds later.
func sideFixture(t *testing.T) (*fixture, *sideEngine, *fakeStarter, *repo.Snapshot) {
	t.Helper()
	f := newFixture(t)
	base := time.Now().Truncate(time.Second)
	e := &sideEngine{restoreEngine: &restoreEngine{fakeEngine: &fakeEngine{baseSize: 1 << 20, seed: 9}, be: f.be}, base: base}
	s := f.backedUp(t, e)
	r := f.admin(t)
	for _, b := range [][2]int64{{-1, 5}, {6, 60}} {
		first, last := repo.OplogTS{T: uint32(base.Unix() + b[0]), I: 1}, repo.OplogTS{T: uint32(base.Unix() + b[1]), I: 1} // #nosec G115 -- test times
		if err := r.PutOplogBatch(context.Background(), s.Target, first, last, []byte("entries")); err != nil {
			t.Fatal(err)
		}
	}
	end := &engine.Reached{Position: engine.Position(e.pos(60)), Time: base.Add(60 * time.Second).UTC()}
	e.logEnd = end
	e.reached = func(p engine.Point) *engine.Reached {
		switch {
		case p.End:
			r := *end
			return &r
		case !p.Time.IsZero():
			return &engine.Reached{Position: engine.Position(e.pos(1)), Time: p.Time.Add(-time.Millisecond)}
		}
		return &engine.Reached{Position: engine.Position(e.pos(0))}
	}
	return f, e, &fakeStarter{}, s
}

func (f *fixture) sideVerify(t *testing.T, e engine.Engine, st Starter, preset string, seed uint64) *Verify {
	t.Helper()
	o := f.verify(t, e, preset)
	o.Instances, o.WorkDir = st, t.TempDir()
	o.Rand = rand.New(rand.NewPCG(seed, seed+1)) // #nosec G404 -- a test's choices
	return o
}

// TestVerifyStandard: L2 restores the snapshot with all the log after it,
// L3 finds it reached the log's end, L4 checks a sample of the contents
// against the inventory; the side instance is gone afterwards, and only
// the verify run is journaled.
func TestVerifyStandard(t *testing.T) {
	f, e, st, s := sideFixture(t)
	res, err := f.sideVerify(t, e, st, PresetStandard, 1).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var levels []string
	for _, l := range res.Levels {
		levels = append(levels, l.Level)
	}
	if !res.Passed || strings.Join(levels, " ") != "L0 L1 L2 L3 L4" || res.ReachedPosition != string(e.logEnd.Position) || !res.ReachedTime.Equal(e.logEnd.Time) {
		t.Fatalf("result = %+v", res)
	}
	if len(e.points) != 1 || !e.points[0].End || len(st.specs) != 1 || !st.inst.stopped.Load() {
		t.Errorf("restores %+v, instances %d, stopped %v", e.points, len(st.specs), st.inst.stopped.Load())
	}
	if len(e.opts) != 1 || e.opts[0].Sample != contentsSample || e.opts[0].Rand == nil || e.invs[0] != string(s.Inventory) {
		t.Errorf("contents checked with %+v, inventory %v", e.opts, e.invs)
	}
	if !strings.Contains(res.Levels[3].Summary, "reached the end of the stored log, "+string(e.logEnd.Position)) {
		t.Errorf("L3 summary = %q", res.Levels[3].Summary)
	}
	if v := f.verified(t, s.Target); v[s.ID].Preset != PresetStandard {
		t.Errorf("verified = %+v", v)
	}
	j, err := f.admin(t).Journal(context.Background(), time.Time{}, s.Target)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range j {
		if x.Operation == "restore" {
			t.Errorf("the side restore was journaled on its own: %+v", x)
		}
	}
	f.noLocks(t)
}

// TestVerifyDeep: deep checks all the contents and restores to a random
// time in the window, a different one for each seed, each inside the
// window.
func TestVerifyDeep(t *testing.T) {
	var picked []time.Time
	for _, seed := range []uint64{1, 2} {
		f, e, st, s := sideFixture(t)
		res, err := f.sideVerify(t, e, st, PresetDeep, seed).Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !res.Passed || len(res.Levels) != 6 || res.Levels[5].Level != LevelRandom || e.opts[0].Sample != 1 {
			t.Fatalf("result = %+v, contents %+v", res, e.opts)
		}
		if len(e.points) != 2 || e.points[1].Time.IsZero() || len(st.specs) != 2 || !st.inst.stopped.Load() {
			t.Fatalf("restores %+v, instances %d", e.points, len(st.specs))
		}
		at := e.points[1].Time
		if at.Before(s.End.Truncate(time.Second)) || at.After(e.logEnd.Time) || !strings.Contains(res.Levels[5].Summary, "a random time in the window") {
			t.Errorf("L5 restored to %s, outside the window from %s to %s: %s", at, s.End, e.logEnd.Time, res.Levels[5].Summary)
		}
		picked = append(picked, at)
	}
	if picked[0].Equal(picked[1]) {
		t.Errorf("two seeds picked the same point, %s", picked[0])
	}
}

// TestVerifySideFailures: a restore that fails, a wrong recovery point,
// contents that do not match and a random point overshot each fail verify
// at their level, leave the snapshot unverified and stop the instance.
func TestVerifySideFailures(t *testing.T) {
	for _, tt := range []struct {
		name, preset, level, want string
		spoil                     func(e *sideEngine)
	}{
		{"restore fails", PresetStandard, LevelBoot, "did not restore: mongorestore exited with code 1", func(e *sideEngine) {
			e.fail = errors.New("mongorestore exited with code 1")
		}},
		{"stopped early", PresetStandard, LevelPoint, "but the stored log ends at", func(e *sideEngine) {
			e.reached = func(engine.Point) *engine.Reached {
				return &engine.Reached{Position: engine.Position(e.pos(30)), Time: e.logEnd.Time}
			}
		}},
		{"wrong last transaction", PresetStandard, LevelPoint, "the last transaction replayed is from", func(e *sideEngine) {
			e.reached = func(engine.Point) *engine.Reached {
				return &engine.Reached{Position: e.logEnd.Position, Time: e.logEnd.Time.Add(-time.Second)}
			}
		}},
		{"contents differ", PresetStandard, LevelContents, "database shop has 1 collections; 3 at backup time", func(e *sideEngine) {
			e.findings = []engine.Finding{{Level: msg.LevelWarning, Fact: "a note"}, {Level: msg.LevelFailed, Fact: "database shop has 1 collections; 3 at backup time"}}
		}},
		{"contents check errs", PresetStandard, LevelContents, "the contents check did not run: validate failed", func(e *sideEngine) {
			e.contErr = errors.New("validate failed")
		}},
		{"random point overshot", PresetDeep, LevelRandom, "replayed a transaction from after it", func(e *sideEngine) {
			end := e.reached
			e.reached = func(p engine.Point) *engine.Reached {
				if !p.Time.IsZero() {
					return &engine.Reached{Position: engine.Position(e.pos(2)), Time: p.Time.Add(time.Second)}
				}
				return end(p)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, e, st, s := sideFixture(t)
			tt.spoil(e)
			res, err := f.sideVerify(t, e, st, tt.preset, 3).Run(context.Background())
			var me *msg.Error
			if !errors.As(err, &me) || me.Code != msg.ExitIntegrity || !strings.Contains(me.Message.Fact, tt.want) {
				t.Fatalf("Run = %v; want a failure with %q", err, tt.want)
			}
			if res == nil || res.Passed || res.Levels[len(res.Levels)-1].Level != tt.level {
				t.Fatalf("result = %+v", res)
			}
			if v := f.verified(t, s.Target); len(v) != 0 {
				t.Errorf("marked verified: %+v", v)
			}
			if st.inst != nil && !st.inst.stopped.Load() {
				t.Error("the side instance was left running")
			}
			f.noLocks(t)
		})
	}
}

// failingStarter cannot start anything, like a machine without Docker or
// database binaries.
type failingStarter struct{}

func (failingStarter) Start(context.Context, instance.Spec) (instance.Instance, error) {
	return nil, &msg.Error{Code: msg.ExitFailure, Message: msg.Message{Level: msg.LevelFailed, ID: instance.IDNoProvider,
		Fact: "no instance provider could start mongodb 8.0"}}
}

// TestVerifyEnvironment: a machine that cannot start a side instance, or
// lacks a client tool, proves nothing about the snapshot: the run stops
// with the reason, and nothing is recorded.
func TestVerifyEnvironment(t *testing.T) {
	for _, tt := range []struct {
		name  string
		st    func(*fakeStarter) Starter
		setup func(*sideEngine)
		want  string
	}{
		{"no provider", func(*fakeStarter) Starter { return failingStarter{} }, func(*sideEngine) {}, "no instance provider could start mongodb 8.0"},
		{"no client tool", func(s *fakeStarter) Starter { return s }, func(e *sideEngine) {
			e.contErr = &toolrun.NotFoundError{Name: "pg_amcheck", Section: "postgres"}
		}, "pg_amcheck is not in tools.postgres or on PATH"},
		{"no instances at all", func(*fakeStarter) Starter { return nil }, func(*sideEngine) {}, "has no instance provider"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, e, st, s := sideFixture(t)
			tt.setup(e)
			o := f.sideVerify(t, e, st, PresetStandard, 4)
			o.Instances = tt.st(st)
			res, err := o.Run(context.Background())
			if res != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Run = %+v, %v; want %q", res, err, tt.want)
			}
			if all, err := f.admin(t).VerifyResults(context.Background(), s.Target); err != nil || len(all) != 0 {
				t.Errorf("recorded %+v, %v", all, err)
			}
			if st.inst != nil && !st.inst.stopped.Load() {
				t.Error("the side instance was left running")
			}
			f.noLocks(t)
		})
	}
}

// TestVerifyNoLog: a snapshot with no log stored after it is restored
// alone, reaches its own end, and has no window for L5 to test.
func TestVerifyNoLog(t *testing.T) {
	f := newFixture(t)
	e := &restoreEngine{fakeEngine: &fakeEngine{baseSize: 1 << 20, seed: 5}, be: f.be}
	s := f.backedUp(t, e)
	ce := &contentsEngine{restoreEngine: e}
	st := &fakeStarter{}
	res, err := f.sideVerify(t, ce, st, PresetDeep, 5).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed || len(res.Levels) != 6 || res.ReachedPosition != s.EndPosition || len(st.specs) != 1 || !st.inst.stopped.Load() {
		t.Fatalf("result = %+v, instances %d", res, len(st.specs))
	}
	for i, want := range map[int]string{2: "alone: no log is stored after the snapshot", 3: "reached the snapshot's end", 5: "nothing to test"} {
		if !strings.Contains(res.Levels[i].Summary, want) {
			t.Errorf("%s summary = %q, want %q", res.Levels[i].Level, res.Levels[i].Summary, want)
		}
	}
}

// contentsEngine is the Postgres restore fake with a contents check that
// finds nothing.
type contentsEngine struct{ *restoreEngine }

func (*contentsEngine) VerifyContents(context.Context, instance.Instance, json.RawMessage, engine.ContentsOptions) ([]engine.Finding, error) {
	return nil, nil
}
