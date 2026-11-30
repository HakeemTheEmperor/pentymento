// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/cliout"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// defaultHistory is how far back history looks without --since.
const defaultHistory = "30d"

func (a *app) historyCommand() *cobra.Command {
	var since, slot string
	c := &cobra.Command{
		Use:   "history <target>",
		Short: "Show the operations journal",
		Long: "Show a target's operations from the repository's journal, oldest first: backups, captures, verify runs, " +
			"restores, scheduled runs and skips, notification attempts, pins and failovers, with who ran each, from " +
			"where, how it ended and why. Months older than retention.journal were summarised by prune; their totals are " +
			"shown instead. It unlocks the repository with any key slot.",
		Example: example(
			"Show the last 30 days of operations on prod-mg", "pentym history prod-mg",
			"Show the last day, as JSON", "pentym history prod-pg --since 1d --json"),
		Args: args("<target>"),
		RunE: func(cmd *cobra.Command, argv []string) error {
			d, err := config.ParseDuration(since)
			if err != nil {
				return newUsageError(cmd, "--since: "+err.Error())
			}
			return a.runHistory(cmd.Context(), argv[0], d, slot)
		},
	}
	c.Flags().StringVar(&since, "since", defaultHistory, "show operations from this long ago, such as 30d or 12h")
	addSlotFlag(c, &slot)
	return c
}

// historyReport is history in --json.
type historyReport struct {
	Target    string                `json:"target"`
	Since     time.Time             `json:"since"`
	Entries   []repo.JournalEntry   `json:"entries"`
	Summaries []historySummaryMonth `json:"summaries"`
}

// historySummaryMonth is a summarised month's totals for the target.
type historySummaryMonth struct {
	Month  string              `json:"month"`
	Counts []repo.JournalCount `json:"counts"`
}

func (a *app) runHistory(ctx context.Context, name string, since time.Duration, slot string) error {
	cfg, r, err := a.openRepo(ctx)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx, cfg, r, repo.UnlockOptions{SlotID: slot}); err != nil {
		return err
	}
	tid, err := r.TargetID(name)
	if err != nil {
		return err
	}
	targets, err := r.Targets(ctx)
	if err != nil {
		return err
	}
	if _, ok := targets[tid]; !ok {
		if _, configured := cfg.Targets[name]; !configured {
			return &msg.Error{Code: msg.ExitNotFound, Message: msg.Message{
				Level: msg.LevelFailed, Target: name, Fact: "the repository holds nothing for this target",
				Next: "pentym list",
			}}
		}
	}
	from := a.now().Add(-since)
	entries, err := r.Journal(ctx, from, tid)
	if err != nil {
		return err
	}
	rep := historyReport{Target: name, Since: from.UTC(), Entries: entries, Summaries: []historySummaryMonth{}}
	if rep.Entries == nil {
		rep.Entries = []repo.JournalEntry{}
	}
	sums, err := r.JournalSummaries(ctx)
	if err != nil {
		return err
	}
	firstMonth := from.UTC().Format("2006-01")
	for _, s := range sums {
		if s.Month < firstMonth {
			continue
		}
		var counts []repo.JournalCount
		for _, c := range s.Counts {
			if c.Target == tid {
				counts = append(counts, c)
			}
		}
		if len(counts) > 0 {
			rep.Summaries = append(rep.Summaries, historySummaryMonth{Month: s.Month, Counts: counts})
		}
	}
	if a.opts.json {
		return a.printer.WriteJSON(rep)
	}
	return a.printHistory(rep, since)
}

func (a *app) printHistory(rep historyReport, since time.Duration) error {
	for _, s := range rep.Summaries {
		var parts []string
		for _, c := range s.Counts {
			parts = append(parts, fmt.Sprintf("%s %s ×%d", c.Operation, c.Result, c.Count))
		}
		a.printer.Message(msg.Message{Level: msg.LevelOK, Target: rep.Target,
			Fact: s.Month + " (summarised): " + strings.Join(parts, ", ")})
	}
	if len(rep.Entries) == 0 {
		a.printer.Message(msg.Message{Level: msg.LevelOK, Target: rep.Target,
			Fact: "no operations in the last " + cliout.Duration(since), Next: "pentym history " + rep.Target + " --since 365d"})
		return nil
	}
	t := cliout.Table{Columns: []cliout.Column{
		{Header: "TIME", Priority: 5}, {Header: "OPERATION", Priority: 5}, {Header: "RESULT", Priority: 5},
		{Header: "DURATION", Priority: 2}, {Header: "BY", Priority: 1}, {Header: "DETAIL", Priority: 3},
	}}
	levels := map[string]msg.Level{repo.ResultOK: msg.LevelOK, repo.ResultFailed: msg.LevelFailed, repo.ResultSkipped: msg.LevelWarning}
	for _, e := range rep.Entries {
		t.Rows = append(t.Rows, []cliout.Cell{
			{Text: a.printer.Time(e.Start)}, {Text: e.Operation}, a.printer.Status(levels[e.Result], e.Result),
			{Text: cliout.Duration(e.End.Sub(e.Start))}, {Text: e.Who + "@" + e.Host, Style: cliout.Dim}, {Text: e.Detail},
		})
	}
	return a.printer.Table(t)
}
