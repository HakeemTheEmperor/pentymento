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

	"github.com/HakeemTheEmperor/pentymento/internal/config"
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
	base   time.Time // the snapshot's end, as an oplog second
	mu     sync.Mutex
	points []engine.Point
	opts   []engine.ContentsOptions
	invs   []string
	// contentsAt is the point of the restore whose instance L4 checked.
	contentsAt []engine.Point
	logEnd     *engine.Reached
	reached    func(p engine.Point) *engine.Reached
	findings   []engine.Finding
	contErr    error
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
	e.contentsAt = append(e.contentsAt, e.points[len(e.points)-1])
	return e.findings, e.contErr
}

// sideFixture backs up with the side engine and stores oplog batches
// after the snapshot, from its end to 60 seconds later.
func sideFixture(t *testing.T) (*fixture, *sideEngine, *fakeStarter, *repo.Snapshot) {
	t.Helper()
	return sideFixtureWith(t, false, 60)
}

// sideFixtureWith is sideFixture with the canary on as the snapshot is
// taken, or not, and the oplog stored to span seconds after it.
func sideFixtureWith(t *testing.T, canary bool, span int64) (*fixture, *sideEngine, *fakeStarter, *repo.Snapshot) {
	t.Helper()
	f := newFixture(t)
	base := time.Now().Truncate(time.Second)
	e := &sideEngine{restoreEngine: &restoreEngine{fakeEngine: &fakeEngine{baseSize: 1 << 20, seed: 9}, be: f.be}, base: base}
	b := f.backup(e)
	b.Target.Config.Canary = config.Canary{Enabled: canary}
	br, err := b.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s := br.Snapshot
	r := f.admin(t)
	for _, b := range [][2]int64{{-1, 5}, {6, span}} {
		first, last := repo.OplogTS{T: uint32(base.Unix() + b[0]), I: 1}, repo.OplogTS{T: uint32(base.Unix() + b[1]), I: 1} // #nosec G115 -- test times
		if err := r.PutOplogBatch(context.Background(), s.Target, first, last, []byte("entries")); err != nil {
			t.Fatal(err)
		}
	}
	end := &engine.Reached{Position: engine.Position(e.pos(span)), Time: base.Add(time.Duration(span) * time.Second).UTC()}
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
	// L2 replays all the log; L4 checks the snapshot restored alone, at
	// its own point, which the inventory describes.
	if len(e.points) != 2 || !e.points[0].End || e.points[1] != (engine.Point{}) || len(st.specs) != 2 || !st.allStopped() {
		t.Errorf("restores %+v, instances %d, all stopped %v", e.points, len(st.specs), st.allStopped())
	}
	if len(e.contentsAt) != 1 || e.contentsAt[0] != (engine.Point{}) || st.all[0].stopped.Load() == false {
		t.Errorf("L4 checked the restore to %+v", e.contentsAt)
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
		if len(e.points) != 3 || e.points[2].Time.IsZero() || len(st.specs) != 3 || !st.allStopped() {
			t.Fatalf("restores %+v, instances %d", e.points, len(st.specs))
		}
		at := e.points[2].Time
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

// canaryEngine is the side engine with a canary in its side instances:
// value says what a side instance stopped at stopped holds.
type canaryEngine struct {
	*sideEngine
	value func(stopped time.Time) *engine.CanaryValue
	reads int
}

func (*canaryEngine) WriteCanary(context.Context, engine.Target) (*engine.CanaryValue, error) {
	return nil, errors.New("not in this test")
}

func (e *canaryEngine) ReadCanary(context.Context, instance.Instance, engine.Target) (*engine.CanaryValue, error) {
	e.reads++
	stopped := e.logEnd.Time
	if n := len(e.points); n > 0 && !e.points[n-1].Time.IsZero() {
		stopped = e.points[n-1].Time
	}
	return e.value(stopped), nil
}

// TestVerifyCanary: the restored canary is checked at L3 and L5 (PRD
// 7.11). Once the canary has had an interval since a snapshot taken with
// it on, it must be there and recent; it may never be from after where
// replay stopped; with the canary off, its absence or age says nothing.
func TestVerifyCanary(t *testing.T) {
	ago := func(d time.Duration) func(time.Time) *engine.CanaryValue {
		return func(stopped time.Time) *engine.CanaryValue { return &engine.CanaryValue{Seq: 7, Time: stopped.Add(-d)} }
	}
	none := func(time.Time) *engine.CanaryValue { return nil }
	for _, tt := range []struct {
		name   string
		on     bool
		span   int64 // seconds of oplog after the snapshot
		preset string
		value  func(time.Time) *engine.CanaryValue
		level  string // the level that fails, or "" to pass
		want   string
	}{
		{"recent", true, 600, PresetStandard, ago(40 * time.Second), "", "canary 7 from"},
		{"stale", true, 600, PresetStandard, ago(5 * time.Minute), LevelPoint, "it is updated every 1m0s"},
		{"missing", true, 600, PresetStandard, none, LevelPoint, "but the restored instance has none"},
		{"from after the stop", true, 600, PresetStandard, ago(-5 * time.Second), LevelPoint, "after where replay stopped"},
		{"not due yet", true, 60, PresetStandard, none, "", "reached the end of the stored log"},
		{"not due, but stale is fine too", true, 60, PresetStandard, ago(time.Hour), "", "canary 7 from"},
		{"off: missing", false, 600, PresetStandard, none, "", "reached the end of the stored log"},
		{"off: stale", false, 600, PresetStandard, ago(time.Hour), "", "canary 7 from"},
		{"off: still never from after the stop", false, 600, PresetStandard, ago(-time.Minute), LevelPoint, "after where replay stopped"},
		{"L5: from after the random time", false, 60, PresetDeep, func(stopped time.Time) *engine.CanaryValue {
			return &engine.CanaryValue{Seq: 3, Time: stopped.Add(time.Minute)}
		}, LevelRandom, "after where replay stopped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, se, st, s := sideFixtureWith(t, tt.on, tt.span)
			if tt.on != (s.CanaryInterval == 60) {
				t.Fatalf("the snapshot records canary interval %d", s.CanaryInterval)
			}
			e := &canaryEngine{sideEngine: se, value: tt.value}
			if tt.level == LevelRandom {
				// Fine at the end of the log; wrong at the random time.
				e.value = func(stopped time.Time) *engine.CanaryValue {
					if stopped.Equal(se.logEnd.Time) {
						return &engine.CanaryValue{Seq: 9, Time: stopped}
					}
					return tt.value(stopped)
				}
			}
			res, err := f.sideVerify(t, e, st, tt.preset, 6).Run(context.Background())
			if tt.level == "" {
				if err != nil || !res.Passed || !strings.Contains(res.Levels[3].Summary, tt.want) {
					t.Fatalf("Run = %+v, %v; want a pass with %q", res, err, tt.want)
				}
				return
			}
			var me *msg.Error
			if !errors.As(err, &me) || res == nil || res.Levels[len(res.Levels)-1].Level != tt.level || !strings.Contains(me.Message.Fact, tt.want) {
				t.Fatalf("Run = %+v, %v; want a failure at %s with %q", res, err, tt.level, tt.want)
			}
			if v := f.verified(t, s.Target); len(v) != 0 {
				t.Errorf("marked verified: %+v", v)
			}
		})
	}
}
