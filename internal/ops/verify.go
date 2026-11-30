// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// IDVerifyFailed is a verify run that found a snapshot does not restore
// as it should, and did not mark it verified.
const IDVerifyFailed msg.ID = "PTM-7005"

// Verify presets (PRD 7.11).
const (
	PresetQuick    = "quick"
	PresetStandard = "standard"
	PresetDeep     = "deep"
)

// Presets are the presets, lightest first.
var Presets = []string{PresetQuick, PresetStandard, PresetDeep}

// VerifyTimeLimit is how long a verify run may take unless told otherwise
// (SDD 6.5).
const VerifyTimeLimit = 6 * time.Hour

// Verify levels.
const (
	LevelRepository = "L0"
	LevelReassembly = "L1"
	LevelBoot       = "L2"
	LevelPoint      = "L3"
	LevelContents   = "L4"
	LevelRandom     = "L5"
)

// presetLevels are the levels each preset runs.
var presetLevels = map[string][]string{
	PresetQuick:    {LevelRepository, LevelReassembly},
	PresetStandard: {LevelRepository, LevelReassembly, LevelBoot, LevelPoint, LevelContents},
	PresetDeep:     {LevelRepository, LevelReassembly, LevelBoot, LevelPoint, LevelContents, LevelRandom},
}

// contentsSample is the share of tables or collections whose integrity
// L4 checks in standard; deep checks them all.
const contentsSample = 0.10

// Verify proves a target's snapshot restores (PRD 7.11, SDD 6.5): its
// repository objects are whole (L0); its streams reassemble into the
// archives the engine wrote (L1); a side instance restored from it with
// all the stored log after it starts and takes queries (L2), reaches the
// end of that log (L3), and holds what the inventory recorded at backup
// time, without corruption (L4); and a restore to a random time in the
// point-in-time window works (L5). The run is recorded in the repository,
// pass or fail; a passed run marks the snapshot verified.
type Verify struct {
	// Repo is open and unlocked with a full key slot.
	Repo   *repo.Repository
	Engine engine.Engine
	Target engine.Target
	Preset string
	// SnapshotID chooses the snapshot; empty means the target's latest.
	SnapshotID string
	// TimeLimit bounds the run; zero means VerifyTimeLimit.
	TimeLimit  time.Duration
	Identity   repo.Identity
	Credential secrets.Ref
	Telemetry  *telemetry.Telemetry
	// OnBytes, if set, is called as snapshot bytes are read, for progress.
	OnBytes func(n int64)
	// Instances start side instances (L2 to L5), in WorkDir.
	Instances Starter
	WorkDir   string
	// Rand picks the samples and L5's point; nil picks at random.
	Rand *rand.Rand
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Notifier reports the outcome; nil reports nothing.
	Notifier *notify.Notifier
}

// errVerifyFailed marks a run that found a problem, as opposed to one
// that could not run.
var errVerifyFailed = errors.New("verify failed")

func (o *Verify) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Run verifies the snapshot and returns the recorded result. A failed
// verification is returned as the result and an error with exit code 7
// (PTM-7005); an error that kept it from running has no result.
func (o *Verify) Run(ctx context.Context) (res *repo.VerifyResult, err error) {
	levels, ok := presetLevels[o.Preset]
	if !ok {
		return nil, fmt.Errorf("%q is not a verify level; use quick, standard or deep", o.Preset)
	}
	if slices.Contains(levels, LevelBoot) && o.Instances == nil {
		return nil, errors.New("verify " + o.Preset + " starts side instances, but has no instance provider")
	}
	defer func() { notifyVerify(ctx, o.Notifier, o.Target.Name, res) }()
	ctx, job := o.Telemetry.StartJob(ctx, "verify", o.Target.Name, "verify")
	defer func() { job.End(scrubbed(err)) }()
	tid, err := o.Repo.TargetID(o.Target.Name)
	if err != nil {
		return nil, err
	}
	o.Target.ID = tid
	op := o.Repo.BeginOperation(o.Identity, "verify", tid, job.RunID, o.Credential)
	defer func() {
		if jerr := op.Finish(context.WithoutCancel(ctx), repo.ResultOK, scrubbed(err)); err == nil {
			err = jerr
		}
	}()
	limit := o.TimeLimit
	if limit <= 0 {
		limit = VerifyTimeLimit
	}
	vctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	err = WithLock(vctx, o.Repo, false, func() error {
		pick := &Restore{Repo: o.Repo, Engine: o.Engine, Target: o.Target, SnapshotID: o.SnapshotID}
		s, err := pick.pick(vctx, tid)
		if err != nil {
			return err
		}
		res = &repo.VerifyResult{Target: tid, Snapshot: s.ID, Preset: o.Preset, RunID: job.RunID, Start: o.now().UTC()}
		st := &verifyState{s: s, res: res}
		defer st.close(ctx) // the side instance goes, however the run ends
		passed := true
		for _, l := range levels {
			lv := o.level(vctx, l, st)
			if st.abort != nil {
				return st.abort // about this machine, not the snapshot: nothing to record
			}
			if vctx.Err() != nil && ctx.Err() == nil {
				lv.Passed = false
				lv.Problems = append(lv.Problems, "the run took longer than its time limit of "+limit.String())
			}
			res.Levels = append(res.Levels, lv)
			if !lv.Passed {
				passed = false
				break // later levels build on this one
			}
		}
		if ctx.Err() != nil {
			return ctx.Err() // cancelled: nothing to record
		}
		res.Passed, res.End = passed, o.now().UTC()
		if err := o.Repo.PutVerifyResult(context.WithoutCancel(ctx), *res); err != nil {
			return fmt.Errorf("record the verify result: %w", err)
		}
		if m := o.Telemetry.Metrics; m != nil {
			v := 0.0
			if passed {
				v = 1
			}
			m.VerifyLastResult.WithLabelValues(o.Target.Name, o.Preset).Set(v)
		}
		if !passed {
			last := res.Levels[len(res.Levels)-1]
			return &msg.Error{Code: msg.ExitIntegrity, Err: errVerifyFailed, Message: msg.Message{
				Level: msg.LevelFailed, ID: IDVerifyFailed, Target: o.Target.Name,
				Fact:   "verify failed at " + last.Level + " on snapshot " + s.ID + ": " + strings.Join(last.Problems, "; "),
				Impact: "the snapshot is not marked verified; it may not restore",
				Next:   "see docs/errors/PTM-7005, then pentym check " + o.Target.Name + " --full",
			}}
		}
		return nil
	})
	if err != nil && (res == nil || res.End.IsZero()) {
		return nil, err
	}
	return res, err
}

// verifyState is what a run's levels share: the snapshot, the result,
// and the side instance L2 starts for L3 and L4.
type verifyState struct {
	s   *repo.Snapshot
	res *repo.VerifyResult
	// side is L2's restore; noLog means no log was stored after the
	// snapshot, so it was restored alone.
	side  *RestoreResult
	noLog bool
	// abort is a problem with this machine, not the snapshot (see
	// environmental), that ends the run unrecorded.
	abort error
}

// environmental reports whether err is about the machine verify runs on
// rather than the snapshot: no provider could start a side instance, or
// a client tool is missing, too old or misconfigured. Such a run proves
// nothing either way, so it is not recorded as failed.
func environmental(err error) bool {
	var me *msg.Error
	if errors.As(err, &me) && (me.Message.ID == instance.IDNoProvider || me.Code == msg.ExitConfig) {
		return true
	}
	var nf *toolrun.NotFoundError
	return errors.As(err, &nf)
}

// close stops and removes the side instance, if one runs.
func (st *verifyState) close(ctx context.Context) {
	if st.side != nil && st.side.Instance != nil {
		_ = st.side.Close(context.WithoutCancel(ctx))
		st.side = nil
	}
}

// level runs one level.
func (o *Verify) level(ctx context.Context, l string, st *verifyState) repo.VerifyLevel {
	start := time.Now()
	lv := repo.VerifyLevel{Level: l}
	s := st.s
	switch l {
	case LevelRepository:
		o.repository(ctx, s, &lv)
	case LevelReassembly:
		o.reassembly(ctx, s, &lv)
	case LevelBoot:
		o.boot(ctx, st, &lv)
	case LevelPoint:
		o.point(ctx, st, &lv)
		if !st.noLog {
			st.close(ctx) // L4 needs the snapshot alone
		}
	case LevelContents:
		o.contents(ctx, st, &lv)
		st.close(ctx)
	case LevelRandom:
		o.random(ctx, st, &lv)
	}
	lv.Passed = len(lv.Problems) == 0
	lv.DurationSeconds = time.Since(start).Seconds()
	return lv
}

// repository is L0: the target's objects exist, its index entries are
// consistent, and a sample of its packs and log segments (all of them in
// deep) decrypt and match their IDs. A key slot unlocked to get here.
func (o *Verify) repository(ctx context.Context, s *repo.Snapshot, lv *repo.VerifyLevel) {
	opts := repo.CheckOptions{Target: s.Target, Sample: repo.DefaultCheckSample, Full: o.Preset == PresetDeep, Rand: o.Rand}
	rep, err := o.Repo.Check(ctx, opts)
	if err != nil {
		lv.Problems = append(lv.Problems, "the repository check did not run: "+secrets.Scrub(err.Error()))
		return
	}
	for _, p := range rep.Problems {
		if p.Severity == repo.SeverityError {
			lv.Problems = append(lv.Problems, p.Object+": "+p.Detail)
		}
	}
	how := fmt.Sprintf("%d of %d packs read", rep.PacksRead, rep.PacksChecked)
	if opts.Full {
		how = fmt.Sprintf("all %d packs read", rep.PacksRead)
	}
	lv.Summary = fmt.Sprintf("%d %s, %s, %d chunks verified, %d of %d log segments read",
		rep.Snapshots, plural(rep.Snapshots, "snapshot", "snapshots"), how, rep.ChunksVerified, rep.SegmentsRead, rep.Segments)
}

// reassembly is L1: every stream of the snapshot is read back in full,
// each chunk checked against its ID, is as long as recorded, and is the
// archive the engine wrote (when the engine can check its streams).
func (o *Verify) reassembly(ctx context.Context, s *repo.Snapshot, lv *repo.VerifyLevel) {
	idx, err := o.Repo.LoadIndex(ctx)
	if err != nil {
		lv.Problems = append(lv.Problems, "the index does not load: "+secrets.Scrub(err.Error()))
		return
	}
	checker, _ := o.Engine.(engine.StreamChecker)
	type stream struct {
		name string
		size int64
	}
	streams := []stream{{s.Name, s.Size}}
	for _, p := range s.Parts {
		streams = append(streams, stream{p.Name, p.Size})
	}
	var total int64
	for _, st := range streams {
		n, err := o.readStream(ctx, idx, s, st.name, checker)
		total += n
		label := st.name
		if label == "" {
			label = "the snapshot's stream"
		}
		switch {
		case err != nil:
			lv.Problems = append(lv.Problems, label+": "+secrets.Scrub(err.Error()))
		case n != st.size:
			lv.Problems = append(lv.Problems, fmt.Sprintf("%s: %d bytes read back, %d recorded", label, n, st.size))
		}
		if ctx.Err() != nil {
			return
		}
	}
	lv.Summary = fmt.Sprintf("%d %s, %d bytes, reassembled", len(streams), plural(len(streams), "stream", "streams"), total)
	if checker != nil {
		lv.Summary += " and checked"
	}
}

// readStream reads one stream back through the engine's check, and
// returns how many bytes it had.
func (o *Verify) readStream(ctx context.Context, idx *repo.Index, s *repo.Snapshot, name string, checker engine.StreamChecker) (int64, error) {
	pr, pw := io.Pipe()
	counted := &tallyWriter{w: pw, onBytes: o.OnBytes}
	go func() {
		var err error
		if name == "" {
			err = o.Repo.ReadSnapshot(ctx, idx, s, counted)
		} else {
			err = o.Repo.ReadPart(ctx, idx, s, name, counted)
		}
		pw.CloseWithError(err)
	}()
	var cerr error
	if checker != nil {
		cerr = checker.CheckStream(name, pr)
	}
	// Read what the check left, so the stream is read to its end and a
	// read error is seen.
	_, rerr := io.Copy(io.Discard, pr)
	_ = pr.Close()
	if rerr != nil {
		return counted.n, rerr
	}
	return counted.n, cerr
}

// tallyWriter counts what passes through it.
type tallyWriter struct {
	w       io.Writer
	n       int64
	onBytes func(int64)
}

func (c *tallyWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if c.onBytes != nil && n > 0 {
		c.onBytes(int64(n))
	}
	return n, err
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
