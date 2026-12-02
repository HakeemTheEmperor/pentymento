// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// Monitoring thresholds (PRD 9.1). They are fixed: no configuration
// keys set them yet.
const (
	// HealthInterval is how often capture checks what the server retains.
	HealthInterval = 30 * time.Second
	// Capture lag thresholds.
	LagWarning  = 5 * time.Minute
	LagCritical = 15 * time.Minute
	// Retained-WAL thresholds when max_slot_wal_keep_size is set, as
	// fractions of it, and when it is not.
	RetainedWarningShare  = 0.5
	RetainedCriticalShare = 0.8
	RetainedWarning       = 10 << 30
	RetainedCritical      = 50 << 30
	// Oplog window thresholds; the window is also critical when capture
	// lags more than half of it.
	WindowWarning  = 24 * time.Hour
	WindowCritical = 6 * time.Hour
)

// Alert levels.
const (
	levelOK = iota
	levelWarning
	levelCritical
)

// captureJob is what the metrics and journal call capture.
const captureJob = "capture"

// captureFor returns the engine-backed capture function (SDD 6.2): it
// resumes from the target's checkpoint, records and reports any gap and
// forces a base backup after it, stores what the engine captures, writes
// a checkpoint with the lease generation after each stored segment, and
// watches what the server retains.
func (a *Agent) captureFor(ctx context.Context, t Target) error {
	log := a.log.With("target", t.Name)
	eng, err := a.o.Engine(t)
	if err != nil {
		return err
	}
	et := engine.Target{Name: t.Name, ID: t.ID, Config: t.Config}
	cp, err := a.o.Repo.LatestCheckpoint(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("read the checkpoint: %w", err)
	}
	s := &segmentSink{a: a, t: t, log: log}
	var from engine.Position
	if cp != nil {
		from = engine.Position(cp.Position)
		if cp.Generation == t.Generation {
			s.seq = cp.Seq // this lease's capture resumes: keep counting
		}
	}
	for attempt := 0; ; attempt++ {
		gap, err := eng.DetectGap(ctx, et, from)
		if errors.Is(err, errors.ErrUnsupported) {
			return a.notCapturing(ctx, log, err)
		}
		if err != nil {
			return fmt.Errorf("check for a gap: %w", err)
		}
		// A forced base backup waits until capture has fixed where it
		// starts, so the captured log continues the snapshot: one taken
		// first could end before capture's start, with nothing to replay
		// from. If capture ends without starting, the backup runs anyway.
		started := s.armStart()
		if gap != nil {
			a.recordGap(ctx, t, gap, log)
			a.forceBackup(t, log, "a capture gap: "+gap.Reason, started)
			from = "" // capture starts again where the server stands
		} else if from == "" && a.firstStart(t.Name) {
			// Nothing captured can be replayed onto the snapshots taken
			// before now: a base backup starts recovery from here. Once per
			// target and process, so a capture that keeps failing before
			// its first checkpoint does not take backup after backup.
			a.forceBackup(t, log, "capture is starting without a checkpoint to continue from", started)
		}
		mctx, stop := context.WithCancel(ctx)
		monitorDone, canaryDone := make(chan struct{}), make(chan struct{})
		go func() { defer close(monitorDone); a.monitor(mctx, eng, et, s, log) }()
		go func() { defer close(canaryDone); a.canary(mctx, eng, et, log) }()
		err = eng.Capture(ctx, et, from, s)
		s.releaseStart()
		stop()
		<-monitorDone
		<-canaryDone
		switch {
		case errors.Is(err, errors.ErrUnsupported):
			return a.notCapturing(ctx, log, err)
		case errors.Is(err, engine.ErrGap) && attempt == 0:
			// The log moved on while capture was starting: detect the gap
			// again and record it.
			continue
		case err != nil && ctx.Err() == nil:
			a.o.Telemetry.Metrics.JobFailures.WithLabelValues(t.Name, captureJob).Inc()
		}
		return err
	}
}

// notCapturing holds the lease without capturing, for an engine that
// does not capture yet, and says so once.
func (a *Agent) notCapturing(ctx context.Context, log *slog.Logger, err error) error {
	log.Info("not capturing the log; holding the lease only", "reason", err.Error())
	<-ctx.Done()
	return nil
}

// recordGap records a gap in the repository and the journal (PRD 7.3);
// the caller forces a base backup, or recommends one.
func (a *Agent) recordGap(ctx context.Context, t Target, gap *engine.Gap, log *slog.Logger) {
	log.Error("capture gap: the log since the checkpoint cannot be captured; point-in-time recovery cannot reach inside it",
		"from", gap.From, "to", gap.To, "reason", gap.Reason)
	a.o.Telemetry.Metrics.JobFailures.WithLabelValues(t.Name, captureJob).Inc()
	g := repo.Gap{Target: t.ID, From: string(gap.From), To: string(gap.To), Reason: gap.Reason, Time: time.Now(), Generation: t.Generation}
	if err := a.o.Repo.PutGap(ctx, g); err != nil {
		log.Error("could not record the gap", "error", err)
	}
	a.notifyGap(ctx, t, gap, g.Time)
	op := a.o.Repo.BeginOperation(repo.CurrentIdentity(), captureJob, t.ID, "", t.Config.Credentials.CaptureCredential().Password)
	_ = op.Finish(context.WithoutCancel(ctx), repo.ResultOK, errors.New("capture gap: "+gap.Reason))
}

// firstStart reports whether capture of a target starts without a
// checkpoint for the first time in this process.
func (a *Agent) firstStart(target string) bool {
	a.forcedMu.Lock()
	defer a.forcedMu.Unlock()
	if a.started0[target] {
		return false
	}
	a.started0[target] = true
	return true
}

// forceBackup takes a base backup of the target in the background, once
// after is closed, unless one it forced is still running.
func (a *Agent) forceBackup(t Target, log *slog.Logger, why string, after <-chan struct{}) {
	if a.o.Backup == nil {
		log.Warn("a base backup is needed, but this agent cannot take one", "why", why)
		return
	}
	a.forcedMu.Lock()
	if a.forced[t.Name] {
		a.forcedMu.Unlock()
		return
	}
	a.forced[t.Name] = true
	a.forcedMu.Unlock()
	log.Warn("taking a base backup", "why", why)
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		defer func() {
			a.forcedMu.Lock()
			delete(a.forced, t.Name)
			a.forcedMu.Unlock()
		}()
		select {
		case <-after:
		case <-a.bgCtx.Done():
			return // stopping
		}
		release, err := a.heavyJob(a.bgCtx)
		if err != nil {
			return // stopping
		}
		defer release()
		if _, err := a.o.Backup(a.bgCtx, t); err != nil && a.bgCtx.Err() == nil {
			log.Error("the forced base backup failed", "error", err)
		}
	}()
}

// segmentSink stores what capture produces and checkpoints it.
type segmentSink struct {
	a   *Agent
	t   Target
	log *slog.Logger

	// checkpointed, if set, is told each position checkpointed.
	checkpointed func(engine.Position)

	// started, while armed, is closed when capture has fixed its start.
	startMu sync.Mutex
	started chan struct{}

	mu        sync.Mutex
	seq       uint64
	position  engine.Position
	lastStore time.Time
	stored    atomic.Int64
	segments  atomic.Int64
}

func (s *segmentSink) Segment(ctx context.Context, seg engine.Segment) error {
	r := s.a.o.Repo
	tl, err := strconv.ParseUint(seg.Timeline, 10, 32)
	if err != nil && seg.Kind != "oplog" {
		return fmt.Errorf("segment %s: timeline %q: %w", seg.Name, seg.Timeline, err)
	}
	timeline := repo.Timeline(tl) // #nosec G115 -- parsed as a 32-bit number
	put := func() error {
		switch seg.Kind {
		case "wal":
			return r.PutWALSegment(ctx, s.t.ID, timeline, seg.Name, seg.Data)
		case "wal-partial":
			end, err := parseLSN(string(seg.Last))
			if err != nil {
				return err
			}
			return r.PutWALPartial(ctx, s.t.ID, timeline, seg.Name, end, seg.Data)
		case "history":
			return r.PutTimelineHistory(ctx, s.t.ID, timeline, seg.Data)
		case "oplog":
			first, err := parseOplogTS(string(seg.First))
			if err != nil {
				return err
			}
			last, err := parseOplogTS(string(seg.Last))
			if err != nil {
				return err
			}
			return r.PutOplogBatch(ctx, s.t.ID, first, last, seg.Data)
		}
		return fmt.Errorf("segment kind %q is not stored by this build", seg.Kind)
	}
	if err := s.a.uploads.Do(ctx, put); err != nil {
		name := seg.Name
		if name == "" {
			name = "the " + seg.Kind + " batch " + string(seg.First) + " to " + string(seg.Last)
		}
		return fmt.Errorf("store %s: %w", name, err)
	}
	s.stored.Add(int64(len(seg.Data)))
	s.segments.Add(1)
	if seg.Checkpoint == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	if err := r.PutCheckpoint(ctx, repo.Checkpoint{
		Target: s.t.ID, Generation: s.t.Generation, Seq: s.seq, Position: string(seg.Checkpoint), Time: time.Now(),
	}); err != nil {
		return fmt.Errorf("checkpoint %s: %w", seg.Checkpoint, err)
	}
	s.position, s.lastStore = seg.Checkpoint, time.Now()
	if s.checkpointed != nil {
		s.checkpointed(seg.Checkpoint)
	}
	return nil
}

// armStart returns a channel closed when capture next fixes its start
// (engine.CaptureStarter), or when releaseStart is called.
func (s *segmentSink) armStart() <-chan struct{} {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.started != nil {
		close(s.started)
	}
	s.started = make(chan struct{})
	return s.started
}

// releaseStart closes the armed channel, if it is still open.
func (s *segmentSink) releaseStart() {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.started != nil {
		close(s.started)
		s.started = nil
	}
}

// CaptureStarted is told by the engine that capture has fixed its start.
func (s *segmentSink) CaptureStarted(engine.Position) { s.releaseStart() }

// Event records a destructive event the engine detected (SDD 6.3). The
// same event detected again, as when capture resumes from a segment's
// start, is recorded once.
func (s *segmentSink) Event(ctx context.Context, e engine.Event) error {
	re := repo.Event{
		Target: s.t.ID, Type: e.Type, Object: e.Object, Database: e.Database, XID: e.XID,
		Position: string(e.Position), Time: e.Time,
	}
	switch s.t.Config.Engine {
	case "postgres":
		re.LSN = string(e.Position)
	case "mongodb":
		re.OplogTS = string(e.Position)
	}
	created, err := s.a.o.Repo.PutEvent(ctx, re)
	if err != nil {
		return err
	}
	if created {
		s.a.o.Telemetry.Metrics.EventsDetected.WithLabelValues(e.Type).Inc()
		s.a.notifyEvent(ctx, s.t, re)
	}
	return nil
}

// The catalog timeline (engine.CatalogStore), kept in the repository.

func (s *segmentSink) PutCatalog(ctx context.Context, at time.Time, data json.RawMessage) error {
	return s.a.o.Repo.PutCatalog(ctx, s.t.ID, at, data)
}

func (s *segmentSink) CatalogTimes(ctx context.Context) ([]time.Time, error) {
	return s.a.o.Repo.CatalogTimes(ctx, s.t.ID)
}

func (s *segmentSink) Catalog(ctx context.Context, at time.Time) (json.RawMessage, error) {
	return s.a.o.Repo.Catalog(ctx, s.t.ID, at)
}

var _ engine.CatalogStore = (*segmentSink)(nil)

// stored reports the last checkpointed position and when it was stored.
func (s *segmentSink) last() (engine.Position, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.position, s.lastStore
}

// parseLSN reads a Postgres LSN written as X/Y in hex.
func parseLSN(s string) (repo.LSN, error) {
	hi, lo, ok := strings.Cut(s, "/")
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if !ok || err1 != nil || err2 != nil {
		return 0, fmt.Errorf("LSN %q is not understood", s)
	}
	return repo.LSN(h<<32 | l), nil
}

// parseOplogTS reads a MongoDB oplog position written as
// <seconds>:<increment>.
func parseOplogTS(s string) (repo.OplogTS, error) {
	t, i, ok := strings.Cut(s, ":")
	ts, err1 := strconv.ParseUint(t, 10, 32)
	inc, err2 := strconv.ParseUint(i, 10, 32)
	if !ok || err1 != nil || err2 != nil {
		return repo.OplogTS{}, fmt.Errorf("oplog position %q is not understood", s)
	}
	return repo.OplogTS{T: uint32(ts), I: uint32(inc)}, nil // #nosec G115 -- parsed as 32-bit numbers
}

// monitor checks what the server retains and how far capture lags, every
// HealthInterval, against the thresholds, logging when a condition starts,
// changes level or clears (alert delivery comes with notifications).
func (a *Agent) monitor(ctx context.Context, eng engine.Engine, et engine.Target, s *segmentSink, log *slog.Logger) {
	m := a.o.Telemetry.Metrics
	started := time.Now()
	var lagLevel, retainedLevel, windowLevel int
	tick := time.NewTicker(a.o.HealthInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		h, err := eng.LogHealth(ctx, et)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("could not check what the server retains", "error", err)
			}
			continue
		}
		pos, at := s.last()
		if at.IsZero() {
			at = started
		}
		// Caught up when the newest stored position is the server's head;
		// otherwise the lag is the time since capture last stored WAL.
		var lag time.Duration
		if pos != h.Head {
			lag = time.Since(at)
		}
		m.CaptureLag.WithLabelValues(et.Name).Set(lag.Seconds())
		lc := LiveCapture{Position: string(pos), Head: string(h.Head), LagSeconds: lag.Seconds(), Checked: time.Now().UTC()}
		if h.Oplog {
			lc.OplogWindowSeconds = h.Window.Seconds()
		} else {
			lc.RetainedBytes, lc.RetainedLimit = h.RetainedBytes, h.RetainedLimit
		}
		a.liveMu.Lock()
		a.live[et.Name] = lc
		a.liveMu.Unlock()
		lagText := lag.Round(time.Second).String()
		if lvl := lagAlert(lag); lvl != lagLevel {
			a.state(ctx, notify.EventCaptureLag, et.Name, lvl, "capture lags "+lagText+" behind the server",
				"changes from the last "+lagText+" are not protected yet", "pentym status "+et.Name+" --live", "capture has caught up")
		}
		lagLevel = report(log, lagLevel, lagAlert(lag), "capture lag", "lag", lagText)
		if h.Oplog {
			m.MongoOplogWindow.WithLabelValues(et.Name).Set(h.Window.Seconds())
			lvl, advice := windowAlert(h.Window, lag)
			if lvl != windowLevel {
				a.state(ctx, notify.EventOplogWindow, et.Name, lvl,
					fmt.Sprintf("the oplog window is %s, and capture lags %s", h.Window.Round(time.Minute), lagText),
					"if capture stops for longer than the window, oplog entries are lost and a gap is recorded", advice,
					"the oplog window is back above the warning threshold")
			}
			windowLevel = report(log, windowLevel, lvl, "the oplog window",
				"window", h.Window.Round(time.Second).String(), "lag", lagText, "advice", advice)
			continue
		}
		m.PGSlotRetainedWAL.WithLabelValues(et.Name).Set(float64(h.RetainedBytes))
		lvl, advice := retainedAlert(h)
		if lvl != retainedLevel {
			fact := fmt.Sprintf("the replication slot retains %s of WAL", sizeText(h.RetainedBytes))
			if h.RetainedLimit > 0 {
				fact += fmt.Sprintf(" (max_slot_wal_keep_size %s)", sizeText(h.RetainedLimit))
			}
			if h.Lost {
				fact = "the replication slot was invalidated"
			}
			a.state(ctx, notify.EventSlotRetention, et.Name, lvl, fact,
				"retained WAL fills the server's disk, and a slot past its limit is invalidated, which leaves a gap", advice,
				"the WAL the replication slot retains is back under the warning threshold")
		}
		retainedLevel = report(log, retainedLevel, lvl, "WAL retained by the replication slot",
			"retained_bytes", h.RetainedBytes, "limit_bytes", h.RetainedLimit, "advice", advice)
	}
}

// sizeText writes a size in binary units, such as 12.5 GiB.
func sizeText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// canary updates the target's canary every interval while capture runs,
// when it is enabled and the engine keeps one (PRD 7.11). A failed update
// is logged once, and once more when updates work again; it never stops
// capture.
func (a *Agent) canary(ctx context.Context, eng engine.Engine, et engine.Target, log *slog.Logger) {
	c, ok := eng.(engine.Canarist)
	if !ok || !et.Config.Canary.Enabled {
		return
	}
	every := et.Config.Canary.Every()
	if a.o.CanaryInterval > 0 {
		every = a.o.CanaryInterval
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	failing := false
	for {
		v, err := c.WriteCanary(ctx, et)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			failing = true
			log.Warn("could not update the canary; verify will find it stale", "error", secrets.Scrub(err.Error()))
		case err == nil && failing:
			failing = false
			log.Info("the canary is updated again", "seq", v.Seq)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// report logs a condition when its level changes and returns the new
// level.
func report(log *slog.Logger, was, now int, what string, args ...any) int {
	if now == was {
		return now
	}
	switch now {
	case levelCritical:
		log.Error(what+" is critical", args...)
	case levelWarning:
		log.Warn(what+" is above the warning threshold", args...)
	default:
		log.Info(what+" is back to normal", args...)
	}
	return now
}

// lagAlert classifies capture lag (PRD 9.1).
func lagAlert(lag time.Duration) int {
	switch {
	case lag >= LagCritical:
		return levelCritical
	case lag >= LagWarning:
		return levelWarning
	}
	return levelOK
}

// retainedAlert classifies the WAL a slot retains (PRD 9.1): against
// max_slot_wal_keep_size when it is set, and against fixed sizes with the
// advice to set it when it is not. A lost slot is critical.
func retainedAlert(h *engine.LogHealth) (int, string) {
	switch {
	case h.Lost:
		return levelCritical, "the slot was invalidated; capture will record the gap and take a new base backup"
	case h.RetainedLimit > 0:
		share := float64(h.RetainedBytes) / float64(h.RetainedLimit)
		switch {
		case share >= RetainedCriticalShare:
			return levelCritical, "the server invalidates the slot at max_slot_wal_keep_size; check that capture keeps up"
		case share >= RetainedWarningShare:
			return levelWarning, "check that capture keeps up before the slot reaches max_slot_wal_keep_size"
		}
	case h.RetainedBytes >= RetainedCritical:
		return levelCritical, "set max_slot_wal_keep_size so a stopped agent cannot fill the server's disk"
	case h.RetainedBytes >= RetainedWarning:
		return levelWarning, "set max_slot_wal_keep_size so a stopped agent cannot fill the server's disk"
	}
	return levelOK, ""
}

// windowAlert classifies the oplog window (PRD 9.1): how far back the
// oplog reaches bounds how long capture can stop before entries are lost.
func windowAlert(window, lag time.Duration) (int, string) {
	switch {
	case window < WindowCritical:
		return levelCritical, "enlarge the oplog (replSetResizeOplog) so a stopped agent can catch up before entries are overwritten"
	case lag > window/2:
		return levelCritical, "capture lags more than half the oplog window; check that the agent keeps up before the oplog rolls over"
	case window < WindowWarning:
		return levelWarning, "enlarge the oplog (replSetResizeOplog) so it holds at least a day"
	}
	return levelOK, ""
}
