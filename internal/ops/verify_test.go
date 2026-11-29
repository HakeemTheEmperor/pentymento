// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
)

// checkingEngine checks streams as an engine does for L1: it reads each
// to its end and refuses the one named bad.
type checkingEngine struct {
	*fakeEngine
	bad     string
	checked []string
}

func (e *checkingEngine) CheckStream(name string, r io.Reader) error {
	e.checked = append(e.checked, name)
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	if name == e.bad {
		return errors.New("the archive ends inside a member")
	}
	return nil
}

func (f *fixture) verify(t *testing.T, e engine.Engine, preset string) *Verify {
	t.Helper()
	return &Verify{
		Repo: f.admin(t), Engine: e, Target: engine.Target{Name: "prod-pg"}, Preset: preset,
		Identity: repo.Identity{User: "ada", Host: "admin-1"}, Telemetry: telemetry.New(nil, telemetry.NewMetrics()),
		Rand: rand.New(rand.NewPCG(1, 2)), // #nosec G404 -- a test's sample
	}
}

func (f *fixture) backedUp(t *testing.T, e engine.Engine) *repo.Snapshot {
	t.Helper()
	res, err := f.backup(e).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res.Snapshot
}

func (f *fixture) verified(t *testing.T, tid string) map[string]repo.VerifyResult {
	t.Helper()
	v, err := f.admin(t).Verified(context.Background(), tid)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestVerifyQuick: L0 and L1 pass on a sound snapshot, which is marked
// verified, with the run journaled and counted; every stream is read back
// in full through the engine's check.
func TestVerifyQuick(t *testing.T) {
	f := newFixture(t)
	fe := &fakeEngine{baseSize: 3 << 20, seed: 7}
	s := f.backedUp(t, fe)
	e := &checkingEngine{fakeEngine: fe}
	o := f.verify(t, e, PresetQuick)
	var read int64
	o.OnBytes = func(n int64) { read += n }
	res, err := o.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed || res.Snapshot != s.ID || len(res.Levels) != 2 || res.Levels[0].Level != LevelRepository ||
		res.Levels[1].Level != LevelReassembly || !res.Levels[1].Passed || res.RunID == "" || res.End.Before(res.Start) {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.Levels[1].Summary, "3 streams") || !strings.Contains(res.Levels[0].Summary, "chunks verified") {
		t.Errorf("summaries = %q, %q", res.Levels[0].Summary, res.Levels[1].Summary)
	}
	if strings.Join(e.checked, " ") != "base.tar 16384.tar backup_manifest" || read != s.TotalSize() {
		t.Errorf("checked %v, read %d of %d bytes", e.checked, read, s.TotalSize())
	}
	if v := f.verified(t, s.Target); v[s.ID].Preset != PresetQuick {
		t.Errorf("verified = %+v", v)
	}
	if j := f.lastJournal(t); j.Operation != "verify" || j.Result != repo.ResultOK {
		t.Errorf("journal = %+v", j)
	}
	f.noLocks(t)
}

// TestVerifyFailures: a stream the engine refuses, corrupt packs and a
// run past its time limit each fail verify with exit code 7, are recorded
// as failed, and leave the snapshot unverified.
func TestVerifyFailures(t *testing.T) {
	failed := func(t *testing.T, f *fixture, o *Verify, level, want string) {
		t.Helper()
		res, err := o.Run(context.Background())
		var me *msg.Error
		if !errors.As(err, &me) || me.Code != msg.ExitIntegrity || me.Message.ID != IDVerifyFailed || !strings.Contains(me.Message.Fact, want) {
			t.Fatalf("Run = %+v, %v; want a failure at %s with %q", res, err, level, want)
		}
		if res == nil || res.Passed || res.Levels[len(res.Levels)-1].Level != level {
			t.Fatalf("result = %+v", res)
		}
		tid, _ := o.Repo.TargetID("prod-pg")
		if v := f.verified(t, tid); len(v) != 0 {
			t.Errorf("a failed run marked %v verified", v)
		}
		last, err := o.Repo.LastVerify(context.Background(), tid)
		if err != nil || last == nil || last.Passed || last.RunID != res.RunID {
			t.Errorf("recorded = %+v, %v", last, err)
		}
		if j := f.lastJournal(t); j.Operation != "verify" || j.Result != repo.ResultFailed {
			t.Errorf("journal = %+v", j)
		}
		f.noLocks(t)
	}

	t.Run("a stream the engine refuses", func(t *testing.T) {
		f := newFixture(t)
		fe := &fakeEngine{baseSize: 1 << 20, seed: 1}
		f.backedUp(t, fe)
		failed(t, f, f.verify(t, &checkingEngine{fakeEngine: fe, bad: "16384.tar"}, PresetQuick), LevelReassembly, "16384.tar: the archive ends inside a member")
	})

	t.Run("corrupt packs", func(t *testing.T) {
		f := newFixture(t)
		fe := &fakeEngine{baseSize: 2 << 20, seed: 2}
		f.backedUp(t, fe)
		packs := 0
		err := filepath.WalkDir(filepath.Join(f.dir, "data"), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p) // #nosec G304 G122 -- a file in the test repository
			if err != nil {
				return err
			}
			for i := len(b) / 3; i < len(b)/3+64 && i < len(b); i++ {
				b[i] ^= 0xFF
			}
			packs++
			return os.WriteFile(p, b, 0o600) // #nosec G703 G122 -- a file in the test repository
		})
		if err != nil || packs == 0 {
			t.Fatalf("corrupted %d packs: %v", packs, err)
		}
		o := f.verify(t, &checkingEngine{fakeEngine: fe}, PresetQuick)
		failed(t, f, o, LevelRepository, "verify failed at L0")
	})

	t.Run("past its time limit", func(t *testing.T) {
		f := newFixture(t)
		fe := &fakeEngine{baseSize: 1 << 20, seed: 3}
		f.backedUp(t, fe)
		o := f.verify(t, fe, PresetQuick)
		o.TimeLimit = time.Second
		o.OnBytes = func(int64) { time.Sleep(1500 * time.Millisecond) }
		failed(t, f, o, LevelReassembly, "longer than its time limit of 1s")
	})
}

// TestVerifyRefusals: what cannot be verified is refused before anything
// is recorded.
func TestVerifyRefusals(t *testing.T) {
	f := newFixture(t)
	fe := &fakeEngine{baseSize: 1 << 20, seed: 4}
	tid, _ := f.admin(t).TargetID("prod-pg")
	var me *msg.Error
	if _, err := f.verify(t, fe, PresetQuick).Run(context.Background()); !errors.As(err, &me) || me.Code != msg.ExitNotFound {
		t.Errorf("no snapshots: %v", err)
	}
	f.backedUp(t, fe)
	for _, p := range []string{PresetStandard, PresetDeep} {
		if _, err := f.verify(t, fe, p).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "has no instance provider") {
			t.Errorf("%s without instances: %v", p, err)
		}
	}
	if _, err := f.verify(t, fe, "thorough").Run(context.Background()); err == nil || !strings.Contains(err.Error(), "not a verify level") {
		t.Errorf("an unknown preset: %v", err)
	}
	o := f.verify(t, fe, PresetQuick)
	o.SnapshotID = "0123456789abcdef0123456789abcdef"
	if _, err := o.Run(context.Background()); !errors.As(err, &me) || me.Code != msg.ExitNotFound {
		t.Errorf("an unknown snapshot: %v", err)
	}
	if all, err := f.admin(t).VerifyResults(context.Background(), tid); err != nil || len(all) != 0 {
		t.Errorf("recorded %+v, %v", all, err)
	}
}
