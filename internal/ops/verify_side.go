// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// sideRestore is a restore into a side instance that verify runs and
// journals itself.
func (o *Verify) sideRestore(p engine.Point, snapshot string) *Restore {
	return &Restore{
		Repo: o.Repo, Engine: o.Engine, Target: o.Target, SnapshotID: snapshot, Point: p,
		Instances: o.Instances, WorkDir: o.WorkDir, Identity: o.Identity, Telemetry: o.Telemetry,
		OnBytes: o.OnBytes, nested: true,
	}
}

// boot is L2: the snapshot is restored into a side instance with all the
// log stored after it replayed, and the instance starts and takes
// queries (the engine connects and works in it to finish the restore).
// With no log stored after the snapshot, it is restored alone.
func (o *Verify) boot(ctx context.Context, st *verifyState, lv *repo.VerifyLevel) {
	res, err := o.sideRestore(engine.Point{End: true}, st.s.ID).Run(ctx)
	var me *msg.Error
	if errors.As(err, &me) && me.Message.ID == IDUnreachable {
		st.noLog = true
		res, err = o.sideRestore(engine.Point{}, st.s.ID).Run(ctx)
	}
	if environmental(err) {
		st.abort = err
		return
	}
	if err != nil {
		lv.Problems = append(lv.Problems, "the side instance did not restore: "+secrets.Scrub(err.Error()))
		return
	}
	st.side = res
	if r := res.Reached; r != nil {
		st.res.ReachedPosition, st.res.ReachedTime = string(r.Position), r.Time.UTC()
	}
	if st.noLog {
		lv.Summary = "restored into a side instance, alone: no log is stored after the snapshot"
		return
	}
	lv.Summary = "restored into a side instance, with all the log stored after the snapshot replayed"
}

// canarySlack is how much older than its interval the restored canary
// may be: an update and its commit take a moment, and the agent may be
// slow to start one.
const canarySlack = 30 * time.Second

// canary checks the canary restored into a side instance that stopped
// replaying at stopped (PRD 7.11): it is not from after then, and, when it
// was on as the snapshot s was taken and has had an interval to be
// updated since, it is there and at most its interval and canarySlack
// older. It returns what it found, for the summary.
func (o *Verify) canary(ctx context.Context, inst instance.Instance, s *repo.Snapshot, stopped time.Time) (string, []string) {
	c, ok := o.Engine.(engine.Canarist)
	if !ok {
		return "", nil
	}
	v, err := c.ReadCanary(ctx, inst, o.Target)
	if err != nil {
		return "", []string{"the canary could not be read: " + secrets.Scrub(err.Error())}
	}
	every := time.Duration(s.CanaryInterval) * time.Second
	due := every > 0 && !stopped.Before(s.End.Add(every+canarySlack))
	switch {
	case v == nil && due:
		return "", []string{fmt.Sprintf("the canary was on when snapshot %s was taken (every %s), but the restored instance has none", s.ID, every)}
	case v == nil:
		return "", nil
	case v.Time.After(stopped.Add(time.Second)):
		return "", []string{fmt.Sprintf("the restored canary is from %s, after where replay stopped, %s",
			v.Time.Format(time.RFC3339Nano), stopped.UTC().Format(time.RFC3339Nano))}
	case due && stopped.Sub(v.Time) > every+canarySlack:
		return "", []string{fmt.Sprintf("the restored canary is from %s, %s before where replay stopped; it is updated every %s, so writes made since are missing, or the agent stopped updating it",
			v.Time.Format(time.RFC3339Nano), stopped.Sub(v.Time).Round(time.Second), every)}
	}
	return fmt.Sprintf("; canary %d from %s", v.Seq, v.Time.Format(time.RFC3339)), nil
}

// point is L3: the side instance reached the end of the stored log, by
// position and by the time of the last transaction replayed, as the
// engine reads them from the log itself. With no log after the snapshot,
// it reached the snapshot's own end.
func (o *Verify) point(ctx context.Context, st *verifyState, lv *repo.VerifyLevel) {
	r := st.side.Reached
	if r == nil {
		lv.Problems = append(lv.Problems, "the side instance did not say where it stopped replaying")
		return
	}
	if st.noLog {
		if string(r.Position) != st.s.EndPosition {
			lv.Problems = append(lv.Problems, fmt.Sprintf("the side instance reached %s, not the snapshot's end, %s", r.Position, st.s.EndPosition))
			return
		}
		lv.Summary = "reached the snapshot's end, " + st.s.EndPosition + "; no log is stored after it"
		return
	}
	want := st.side.LogEnd
	if want == nil {
		lv.Problems = append(lv.Problems, "the "+o.Engine.Name()+" engine cannot tell where the stored log ends")
		return
	}
	if r.Position != want.Position {
		lv.Problems = append(lv.Problems, fmt.Sprintf("replay stopped at %s, but the stored log ends at %s", r.Position, want.Position))
	}
	if !want.Time.IsZero() && !r.Time.Equal(want.Time) {
		lv.Problems = append(lv.Problems, fmt.Sprintf("the last transaction replayed is from %s, but the stored log's last is from %s",
			r.Time.UTC().Format(time.RFC3339Nano), want.Time.UTC().Format(time.RFC3339Nano)))
	}
	lv.Summary = "reached the end of the stored log, " + string(want.Position)
	if !want.Time.IsZero() {
		lv.Summary += ", last transaction at " + want.Time.UTC().Format(time.RFC3339Nano)
	}
	note, problems := o.canary(ctx, st.side.Instance, st.s, r.Time)
	lv.Summary += note
	lv.Problems = append(lv.Problems, problems...)
}

// contents is L4: the snapshot restored alone, with no log after it
// replayed, holds what the inventory recorded at backup time, within
// tolerance, and its integrity checks pass on a sample of its tables or
// collections (all of them in deep). It is compared at the snapshot's own
// point: the log replayed since holds every change made after the backup,
// which no tolerance could allow for. L2's instance is that already when
// no log follows the snapshot; otherwise L4 restores its own.
func (o *Verify) contents(ctx context.Context, st *verifyState, lv *repo.VerifyLevel) {
	share, how := contentsSample, fmt.Sprintf("a %.0f%% sample", contentsSample*100)
	if o.Preset == PresetDeep {
		share, how = 1, "all"
	}
	if st.side == nil {
		res, err := o.sideRestore(engine.Point{}, st.s.ID).Run(ctx)
		if environmental(err) {
			st.abort = err
			return
		}
		if err != nil {
			lv.Problems = append(lv.Problems, "the snapshot did not restore on its own: "+secrets.Scrub(err.Error()))
			return
		}
		st.side = res
	}
	found, err := o.Engine.VerifyContents(ctx, st.side.Instance, st.s.Inventory, engine.ContentsOptions{Sample: share, Rand: o.Rand})
	if environmental(err) {
		st.abort = err
		return
	}
	if err != nil {
		lv.Problems = append(lv.Problems, "the contents check did not run: "+secrets.Scrub(err.Error()))
		return
	}
	for _, f := range found {
		if f.Level == msg.LevelFailed {
			lv.Problems = append(lv.Problems, f.Fact)
		}
	}
	lv.Summary = fmt.Sprintf("the snapshot restored alone, compared with the inventory recorded at backup time (within %.0f%%); integrity checked on %s of the tables or collections",
		engine.ContentsTolerance*100, how)
	if len(st.s.Inventory) == 0 {
		lv.Summary = fmt.Sprintf("no inventory was recorded at backup time; integrity checked on %s of the tables or collections", how)
	}
}

// random is L5: a restore to a random time in the target's point-in-time
// window, which proves the log is continuous there. A target without a
// window has nothing to test.
func (o *Verify) random(ctx context.Context, st *verifyState, lv *repo.VerifyLevel) {
	w, err := o.window(ctx)
	if err != nil {
		lv.Problems = append(lv.Problems, "the point-in-time window could not be read: "+secrets.Scrub(err.Error()))
		return
	}
	if !w.PITR || !w.End.After(w.Start) {
		lv.Summary = "nothing to test: the target has no point-in-time window"
		return
	}
	span := int64(w.End.Sub(w.Start))
	var off int64
	if o.Rand != nil {
		off = o.Rand.Int64N(span + 1)
	} else {
		off = rand.Int64N(span + 1) // #nosec G404 -- a test point, not a secret
	}
	at := w.Start.Add(time.Duration(off)).UTC()
	res, err := o.sideRestore(engine.Point{Time: at}, "").Run(ctx)
	if environmental(err) {
		st.abort = err
		return
	}
	if err != nil {
		lv.Problems = append(lv.Problems, "a restore to "+at.Format(time.RFC3339Nano)+", in the window, failed: "+secrets.Scrub(err.Error()))
		return
	}
	defer func() { _ = res.Close(context.WithoutCancel(ctx)) }()
	r := res.Reached
	switch {
	case r == nil:
		lv.Problems = append(lv.Problems, "the restore to "+at.Format(time.RFC3339Nano)+" did not say where it stopped replaying")
	case r.Time.After(at):
		lv.Problems = append(lv.Problems, fmt.Sprintf("the restore to %s replayed a transaction from after it, %s",
			at.Format(time.RFC3339Nano), r.Time.UTC().Format(time.RFC3339Nano)))
	default:
		lv.Summary = fmt.Sprintf("restored to %s, a random time in the window %s to %s, from snapshot %s; stopped at %s",
			at.Format(time.RFC3339Nano), w.Start.UTC().Format(time.RFC3339), w.End.UTC().Format(time.RFC3339), res.Snapshot.ID, r.Position)
		// The canary as of the random time: what was written up to it.
		note, problems := o.canary(ctx, res.Instance, res.Snapshot, at)
		lv.Summary += note
		lv.Problems = append(lv.Problems, problems...)
	}
}

// window reads the target's point-in-time window, as status does.
func (o *Verify) window(ctx context.Context) (Window, error) {
	all, err := o.Repo.Snapshots(ctx)
	if err != nil {
		return Window{}, err
	}
	var mine []repo.Snapshot
	for _, s := range all {
		if s.Target == o.Target.ID {
			mine = append(mine, s)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].End.Before(mine[j].End) })
	gaps, err := o.Repo.Gaps(ctx, o.Target.ID)
	if err != nil {
		return Window{}, err
	}
	switch o.Engine.Name() {
	case "postgres":
		segs, err := o.Repo.WALSegments(ctx, o.Target.ID)
		if err != nil {
			return Window{}, err
		}
		return PostgresWindow(mine, segs, gaps), nil
	case "mongodb":
		batches, err := o.Repo.OplogBatches(ctx, o.Target.ID)
		if err != nil {
			return Window{}, err
		}
		return MongoWindow(mine, batches, gaps), nil
	}
	return Window{}, nil
}
