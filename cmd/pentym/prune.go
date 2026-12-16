// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/cliout"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/retention"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
)

type pruneFlags struct {
	dryRun, yes bool
	slot        string
}

func (a *app) pruneCommand() *cobra.Command {
	f := &pruneFlags{}
	c := &cobra.Command{
		Use:   "prune",
		Short: "Apply the retention policy",
		Long: "Apply the retention policy (retention: in the config) to every target in the repository, in two phases. " +
			"First it forgets: it deletes the records of snapshots no rule keeps, log segments older than each target's " +
			"anchor (the newest snapshot that ended before the PITR window starts), old metadata, events past retention.events, " +
			"and journal months past retention.journal, which it summarises first. This takes no lock, so capture never waits. " +
			"Then it collects garbage under the exclusive lock: it deletes the packs no remaining snapshot uses, never one " +
			"stored within the safety margin (the larger of 24 hours and twice the longest backup run).\n\n" +
			"Pinned snapshots, each target's anchor, its newest snapshot and its newest verified one are always kept. If a " +
			"target's last 3 backups failed, none of its snapshots is deleted.\n\n" +
			"It shows what it will delete first; in a terminal it asks before deleting anything (--yes skips the question), " +
			"and --dry-run stops there. It needs a full key slot and storage credentials that can delete. While a backup " +
			"runs, the first phase still runs and garbage collection waits for the next prune.",
		Example: example(
			"Show what would be deleted, then confirm", "pentym prune",
			"Only show what would be deleted", "pentym prune --dry-run",
			"Prune without asking, from cron", "pentym prune --yes"),
		Args: args(),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runPrune(cmd.Context(), f) },
	}
	c.Flags().BoolVar(&f.dryRun, "dry-run", false, "show what would be deleted, and delete nothing")
	c.Flags().BoolVarP(&f.yes, "yes", "y", false, "delete without asking for confirmation")
	addSlotFlag(c, &f.slot)
	return c
}

// pruneReport is prune in --json.
type pruneReport struct {
	DryRun        bool                `json:"dry_run"`
	MarginSeconds float64             `json:"safety_margin_seconds"`
	Targets       []pruneTargetReport `json:"targets"`
	Logs          deletionCount       `json:"logs"`
	Metadata      map[string]int      `json:"metadata"`
	JournalMonths []string            `json:"journal_months_summarised"`
	// Garbage is the estimate before the run; Collected what ran.
	Garbage    *repo.GCStats `json:"garbage_estimate,omitempty"`
	Collected  *repo.GCStats `json:"garbage_collected,omitempty"`
	StaleLocks int           `json:"stale_locks_removed,omitempty"`
	TempFiles  int           `json:"temporary_files_removed,omitempty"`
	RunID      string        `json:"run_id,omitempty"`
}

type pruneTargetReport struct {
	Name      string                `json:"name"`
	ID        string                `json:"id"`
	Anchor    string                `json:"anchor,omitempty"`
	Refused   bool                  `json:"refused,omitempty"`
	Failed    int                   `json:"failed_backups,omitempty"`
	Snapshots []pruneSnapshotReport `json:"snapshots"`
}

type pruneSnapshotReport struct {
	ID      string    `json:"id"`
	End     time.Time `json:"end"`
	Keep    bool      `json:"keep"`
	Reasons []string  `json:"reasons"`
}

type deletionCount struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

func pruneReportOf(pl *retention.Plan, dryRun bool) pruneReport {
	rep := pruneReport{DryRun: dryRun, MarginSeconds: pl.Margin.Seconds(), Targets: []pruneTargetReport{},
		Metadata: map[string]int{}, JournalMonths: []string{}, Garbage: pl.GC}
	for _, tp := range pl.Targets {
		tr := pruneTargetReport{Name: tp.Name, ID: tp.ID, Refused: tp.Refused, Failed: tp.FailedBackups, Snapshots: []pruneSnapshotReport{}}
		if tp.Anchor != nil {
			tr.Anchor = tp.Anchor.ID
		}
		for _, d := range tp.Decisions {
			reasons := d.Reasons
			if reasons == nil {
				reasons = []string{}
			}
			tr.Snapshots = append(tr.Snapshots, pruneSnapshotReport{ID: d.Snapshot.ID, End: d.Snapshot.End.UTC(), Keep: d.Keep(), Reasons: reasons})
		}
		rep.Targets = append(rep.Targets, tr)
	}
	for _, d := range pl.Logs {
		rep.Logs.Count++
		rep.Logs.Bytes += d.Size
	}
	for _, d := range pl.Meta {
		rep.Metadata[d.Kind]++
	}
	for _, m := range pl.Journal {
		rep.JournalMonths = append(rep.JournalMonths, m.Summary.Month)
	}
	return rep
}

func (a *app) runPrune(ctx context.Context, f *pruneFlags) error {
	cfg, r, err := a.openRepo(ctx)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx, cfg, r, repo.UnlockOptions{SlotID: f.slot, NeedFull: true}); err != nil {
		return err
	}
	p := a.pruner(cfg, r, a.tel)
	defer p.Notifier.Flush(ctx, notifyFlush)
	pl, err := p.Plan(ctx)
	if err != nil {
		return err
	}
	rep := pruneReportOf(pl, f.dryRun)
	if !a.opts.json {
		if err := a.printPrunePlan(pl); err != nil {
			return err
		}
	}
	for _, tp := range pl.Refused() {
		a.printer.Message(refusedMessage(tp))
	}
	if f.dryRun || pl.Empty() {
		if a.opts.json {
			return a.printer.WriteJSON(rep)
		}
		if pl.Empty() {
			a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: "nothing to prune"})
		} else {
			a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: "dry run: nothing was deleted", Next: "pentym prune"})
		}
		return nil
	}
	if a.printer.Interactive && !f.yes {
		ok, err := a.printer.Confirm("delete these?")
		if err != nil {
			return err
		}
		if !ok {
			return &msg.Error{Code: msg.ExitDeclined, Message: msg.Message{
				Level: msg.LevelFailed, Fact: "prune declined; nothing was deleted", Next: "pentym prune",
			}}
		}
	}
	res, err := p.Run(ctx, pl)
	rep.Collected, rep.StaleLocks, rep.TempFiles, rep.RunID = res.GCDone, res.StaleLocks, res.TempFiles, res.RunID
	if a.opts.json {
		if werr := a.printer.WriteJSON(rep); werr != nil {
			return werr
		}
		var me *msg.Error
		if errors.As(err, &me) {
			return silentExit(me.Code)
		}
		return err
	}
	if err != nil {
		return err
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: "pruned: " + res.Summary()})
	return nil
}

// pruner builds a prune for the configured repository.
func (a *app) pruner(cfg *config.Config, r *repo.Repository, tel *telemetry.Telemetry) *retention.Prune {
	return &retention.Prune{Repo: r, Config: cfg, Identity: repo.CurrentIdentity(), Credential: cfg.Repository.Key,
		Telemetry: tel, Now: a.clock, Notifier: a.notifier(cfg, r, tel)}
}

func refusedMessage(tp retention.TargetPlan) msg.Message {
	return msg.Message{Level: msg.LevelFailed, ID: retention.IDBackupsFailing, Target: tp.Name,
		Fact:   fmt.Sprintf("the last %d backups failed, so prune keeps all %d snapshots", tp.FailedBackups, len(tp.Decisions)),
		Impact: "older snapshots are kept until a backup succeeds again, so the repository grows",
		Next:   "pentym backup " + tp.Name + ", and see why the last ones failed"}
}

// printPrunePlan shows, per target, how many snapshots stay and go, then
// the rest of what phase 1 and garbage collection delete.
func (a *app) printPrunePlan(pl *retention.Plan) error {
	t := cliout.Table{Columns: []cliout.Column{
		{Header: "TARGET", Priority: 5}, {Header: "KEEP", Priority: 5}, {Header: "FORGET", Priority: 5}, {Header: "ANCHOR", Priority: 2},
	}}
	logs := map[string]int{}
	for _, d := range pl.Logs {
		logs[d.Target]++
	}
	for _, tp := range pl.Targets {
		forget := len(tp.Forgotten())
		anchor := cliout.Cell{Text: "—", Style: cliout.Dim}
		if tp.Anchor != nil {
			anchor = cliout.Cell{Text: a.printer.Time(tp.Anchor.End)}
		}
		name := tp.Name
		if name == "" {
			name = tp.ID
		}
		forgetCell := cliout.Cell{Text: fmt.Sprintf("%d", forget)}
		if n := logs[tp.ID]; n > 0 {
			forgetCell.Text += fmt.Sprintf(" + %d log %s", n, plural(n, "segment", "segments"))
		}
		t.Rows = append(t.Rows, []cliout.Cell{{Text: name, Style: cliout.Bold}, {Text: fmt.Sprintf("%d", len(tp.Decisions)-forget)}, forgetCell, anchor})
	}
	if len(t.Rows) > 0 {
		if err := a.printer.Table(t); err != nil {
			return err
		}
	}
	if a.opts.verbose {
		for _, tp := range pl.Targets {
			for _, s := range tp.Forgotten() {
				a.printer.Message(msg.Message{Level: msg.LevelWarning, Target: tp.Name, Fact: "forget snapshot " + s.ID + " (" + a.printer.Time(s.End) + ")"})
			}
		}
	}
	var lines []string
	var logBytes int64
	for _, d := range pl.Logs {
		logBytes += d.Size
	}
	if len(pl.Logs) > 0 {
		lines = append(lines, fmt.Sprintf("%d log %s (%s)", len(pl.Logs), plural(len(pl.Logs), "segment", "segments"), retention.Bytes(logBytes)))
	}
	if len(pl.Meta) > 0 {
		lines = append(lines, fmt.Sprintf("%d metadata %s", len(pl.Meta), plural(len(pl.Meta), "record", "records")))
	}
	if len(pl.Journal) > 0 {
		var months []string
		for _, m := range pl.Journal {
			months = append(months, m.Summary.Month)
		}
		lines = append(lines, "journal months "+strings.Join(months, ", ")+" (summarised)")
	}
	if g := pl.GC; g != nil && g.Deleted > 0 {
		lines = append(lines, fmt.Sprintf("about %d %s (%s) by garbage collection", g.Deleted, plural(g.Deleted, "pack", "packs"), retention.Bytes(g.DeletedBytes)))
	}
	if len(lines) > 0 {
		a.printer.Message(msg.Message{Level: msg.LevelWarning, Fact: "also deletes: " + strings.Join(lines, "; ")})
	}
	return nil
}

func (a *app) pinCommand() *cobra.Command {
	var reason, slot string
	c := &cobra.Command{
		Use:   "pin <snapshot>",
		Short: "Keep a snapshot until it is unpinned",
		Long: "Pin a snapshot: prune keeps it whatever the retention rules say, until pentym unpin. The snapshot ID is the " +
			"full ID pentym list shows. Pins are recorded in the repository and journaled.",
		Example: example(
			"Pin a snapshot before a migration", `pentym pin 3f9c2a7d0b1e4c5a8d6f2e1b0a9c8d7e --reason "pre-migration"`),
		Args: args("<snapshot>"),
		RunE: func(cmd *cobra.Command, argv []string) error {
			return a.runPin(cmd.Context(), argv[0], true, reason, slot)
		},
	}
	c.Flags().StringVar(&reason, "reason", "", "why the snapshot is pinned")
	addSlotFlag(c, &slot)
	return c
}

func (a *app) unpinCommand() *cobra.Command {
	var slot string
	c := &cobra.Command{
		Use:   "unpin <snapshot>",
		Short: "Let the retention policy decide a pinned snapshot again",
		Long:  "Unpin a snapshot: from the next prune on, it is kept only if a retention rule keeps it. It is journaled.",
		Example: example(
			"Unpin a snapshot after a migration", "pentym unpin 3f9c2a7d0b1e4c5a8d6f2e1b0a9c8d7e"),
		Args: args("<snapshot>"),
		RunE: func(cmd *cobra.Command, argv []string) error {
			return a.runPin(cmd.Context(), argv[0], false, "", slot)
		},
	}
	addSlotFlag(c, &slot)
	return c
}

// pinReport is pin and unpin in --json.
type pinReport struct {
	Snapshot string `json:"snapshot"`
	Target   string `json:"target"`
	Pinned   bool   `json:"pinned"`
	Reason   string `json:"reason,omitempty"`
}

func (a *app) runPin(ctx context.Context, id string, pinned bool, reason, slot string) error {
	cfg, r, err := a.openRepo(ctx)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx, cfg, r, repo.UnlockOptions{SlotID: slot}); err != nil {
		return err
	}
	s, err := r.LoadSnapshot(ctx, id)
	if err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			return &msg.Error{Code: msg.ExitNotFound, Err: err, Message: msg.Message{
				Level: msg.LevelFailed, Fact: "no snapshot " + id, Next: "pentym list",
			}}
		}
		return err
	}
	operation := "unpin"
	if pinned {
		operation = "pin"
	}
	op := beginTargetOp(r, operation, s.Target, cfg.Repository.Key)
	if err := finishOp(ctx, op, r.SetPin(ctx, repo.CurrentIdentity(), id, pinned, reason)); err != nil {
		return err
	}
	target := s.Target
	if targets, err := r.Targets(ctx); err == nil && targets[s.Target].Name != "" {
		target = targets[s.Target].Name
	}
	if a.opts.json {
		return a.printer.WriteJSON(pinReport{Snapshot: id, Target: target, Pinned: pinned, Reason: reason})
	}
	fact := "snapshot " + id + " pinned"
	if reason != "" {
		fact += " (" + reason + ")"
	}
	if !pinned {
		fact = "snapshot " + id + " unpinned"
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Target: target, Fact: fact})
	return nil
}
