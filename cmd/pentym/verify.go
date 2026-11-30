// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/cliout"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/ops"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// maxVerifyProblems bounds the problems printed per level; --json lists
// all.
const maxVerifyProblems = 10

type verifyFlags struct {
	level, snapshot, timeLimit, slot string
}

func (a *app) verifyCommand() *cobra.Command {
	f := &verifyFlags{}
	c := &cobra.Command{
		Use:   "verify <target>",
		Short: "Prove that a target's backups restore",
		Long: "Prove that a target's latest snapshot (or --snapshot) restores, at the levels of a preset:\n\n" +
			"  quick     L0 repository integrity, on a sample of the target's packs and log segments, and\n" +
			"            L1 reassembly: every stream read back in full and checked as the archive it is\n" +
			"  standard  L0 to L3, plus L4 on a sample\n" +
			"  deep      every level, L0 reading every pack, and L5\n\n" +
			"A passed run marks the snapshot verified, which retention relies on; every run, passed or failed, is " +
			"recorded in the repository and journaled, and pentym status shows the last. It reads only the repository, " +
			"never production, needs a full key slot, and exits with code 7 when verification fails.",
		Example: example(
			"Run the standard verification on prod-mg", "pentym verify prod-mg --level standard",
			"Check a snapshot reassembles", "pentym verify prod-pg --level quick --snapshot 3f9c2a7d0b1e4c5a8d6f2e1b0a9c8d7e"),
		Args: args("<target>"),
		RunE: func(cmd *cobra.Command, argv []string) error { return a.runVerify(cmd, argv[0], f) },
	}
	c.Flags().StringVar(&f.level, "level", ops.PresetStandard, "the preset: quick, standard or deep")
	c.Flags().StringVar(&f.snapshot, "snapshot", "", "the snapshot to verify; the target's latest when left out")
	c.Flags().StringVar(&f.timeLimit, "time-limit", "6h", "fail the run if it takes longer than this, such as 6h or 1d")
	addSlotFlag(c, &f.slot)
	return c
}

// verifyReport is what verify reports in --json.
type verifyReport struct {
	Target          string             `json:"target"`
	Snapshot        string             `json:"snapshot"`
	Preset          string             `json:"preset"`
	Passed          bool               `json:"passed"`
	Levels          []repo.VerifyLevel `json:"levels"`
	ReachedPosition string             `json:"reached_position,omitempty"`
	ReachedTime     time.Time          `json:"reached_time,omitzero"`
	DurationSeconds float64            `json:"duration_seconds"`
	RunID           string             `json:"run_id"`
}

func (a *app) runVerify(cmd *cobra.Command, name string, f *verifyFlags) error {
	ctx := cmd.Context()
	if !slices.Contains(ops.Presets, f.level) {
		return newUsageError(cmd, fmt.Sprintf("--level %q is not a preset; use quick, standard or deep", f.level))
	}
	limit, err := config.ParseDuration(f.timeLimit)
	if err != nil {
		return newUsageError(cmd, "--time-limit: "+err.Error())
	}
	cfg, r, err := a.openRepo(ctx)
	if err != nil {
		return err
	}
	t, err := configTarget(cfg, name)
	if err != nil {
		return err
	}
	eng, err := a.newEngine(cfg, t)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx, cfg, r, repo.UnlockOptions{SlotID: f.slot, NeedFull: true}); err != nil {
		return err
	}
	work, err := cfg.WorkDirPath()
	if err != nil {
		return err
	}
	progress, err := a.progress("verify "+name, 0)
	if err != nil {
		return err
	}
	progress.Start()
	n := a.notifier(cfg, r, a.tel)
	defer n.Flush(ctx, notifyFlush)
	o := &ops.Verify{
		Notifier: n,
		Repo:     r, Engine: eng, Target: engine.Target{Name: name, Config: t}, Preset: f.level,
		SnapshotID: f.snapshot, TimeLimit: limit, Identity: repo.CurrentIdentity(), Credential: cfg.Repository.Key,
		Telemetry: a.tel, OnBytes: progress.Add, Instances: a.starters(cfg, work), WorkDir: work,
	}
	res, err := o.Run(ctx)
	progress.Done()
	if res == nil {
		return err
	}
	rep := verifyReport{Target: name, Snapshot: res.Snapshot, Preset: res.Preset, Passed: res.Passed, Levels: res.Levels,
		ReachedPosition: res.ReachedPosition, ReachedTime: res.ReachedTime, DurationSeconds: res.End.Sub(res.Start).Seconds(), RunID: res.RunID}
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
	if perr := a.printVerify(rep); perr != nil {
		return perr
	}
	if err != nil {
		return err
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Target: name,
		Fact: "snapshot " + rep.Snapshot + " verified (" + rep.Preset + ": " + levelNames(rep.Levels) + ")"})
	return nil
}

func levelNames(ls []repo.VerifyLevel) string {
	names := make([]string, len(ls))
	for i, l := range ls {
		names[i] = l.Level
	}
	return strings.Join(names, ", ")
}

// printVerify prints each level run, then the problems of the one that
// failed.
func (a *app) printVerify(rep verifyReport) error {
	t := cliout.Table{Columns: []cliout.Column{
		{Header: "LEVEL", Priority: 5}, {Header: "RESULT", Priority: 5}, {Header: "TIME", Priority: 2}, {Header: "CHECKED", Priority: 3},
	}}
	for _, l := range rep.Levels {
		result := a.printer.Status(msg.LevelOK, "passed")
		if !l.Passed {
			result = a.printer.Status(msg.LevelFailed, "failed")
		}
		t.Rows = append(t.Rows, []cliout.Cell{{Text: l.Level, Style: cliout.Bold}, result,
			{Text: cliout.Duration(time.Duration(l.DurationSeconds * float64(time.Second)))}, {Text: l.Summary, Style: cliout.Dim}})
	}
	if err := a.printer.Table(t); err != nil {
		return err
	}
	for _, l := range rep.Levels {
		for i, p := range l.Problems {
			if i == maxVerifyProblems {
				a.printer.Message(msg.Message{Level: msg.LevelFailed, Target: rep.Target,
					Fact: fmt.Sprintf("%s: %d more problems", l.Level, len(l.Problems)-i), Next: "pentym verify " + rep.Target + " --json, for all of them"})
				break
			}
			a.printer.Message(msg.Message{Level: msg.LevelFailed, Target: rep.Target, Fact: l.Level + ": " + p})
		}
	}
	return nil
}
