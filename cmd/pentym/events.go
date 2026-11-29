// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/cliout"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

func (a *app) eventsCommand() *cobra.Command {
	var since, slot string
	c := &cobra.Command{
		Use:   "events <target>",
		Short: "List detected destructive events",
		Long: "List the destructive events the agent detected in a target's WAL or oplog (DROP TABLE, TRUNCATE, DROP DATABASE; " +
			"drop, dropDatabase, renameCollection, bulk delete), newest first, with the number to restore to just before one " +
			"with pentym restore --before-event.\n\n" +
			"Events are numbered from the target's oldest stored event, so a number stays the same as new events arrive, " +
			"until retention removes older ones; --json also gives each event's id, which never changes and which " +
			"--before-event also takes. It reads only the repository, never needs the agent, and unlocks the repository " +
			"with any key slot.",
		Example: example(
			"List events on prod-pg in the last 2 hours", "pentym events prod-pg --since 2h",
			"Restore to just before event 3", "pentym restore prod-pg --before-event 3"),
		Args: args("<target>"),
		RunE: func(cmd *cobra.Command, argv []string) error { return a.runEvents(cmd, argv[0], since, slot) },
	}
	c.Flags().StringVar(&since, "since", "", "show only events from this long ago, such as 2h or 7d; all of them when left out")
	addSlotFlag(c, &slot)
	return c
}

// eventReport is one event as pentym events reports it in --json.
type eventReport struct {
	Number   int       `json:"number"`
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Type     string    `json:"type"`
	Object   string    `json:"object"`
	Database string    `json:"database,omitempty"`
	XID      string    `json:"xid,omitempty"`
	LSN      string    `json:"lsn,omitempty"`
	OplogTS  string    `json:"oplog_ts,omitempty"`
	Position string    `json:"position"`
}

func (a *app) runEvents(cmd *cobra.Command, name, since, slot string) error {
	ctx := cmd.Context()
	var from time.Time
	if since != "" {
		d, err := config.ParseDuration(since)
		if err != nil {
			return newUsageError(cmd, "--since: "+err.Error())
		}
		from = a.now().Add(-d)
	}
	cfg, r, err := a.openRepo(ctx)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx, cfg, r, repo.UnlockOptions{SlotID: slot}); err != nil {
		return err
	}
	tid, err := knownTarget(ctx, cfg, r, name)
	if err != nil {
		return err
	}
	evs, err := r.Events(ctx, tid, from)
	if err != nil {
		return err
	}
	reps := make([]eventReport, 0, len(evs))
	for i := len(evs) - 1; i >= 0; i-- { // newest first
		reps = append(reps, *eventReportOf(&evs[i]))
	}
	if a.opts.json {
		return a.printer.WriteJSON(struct {
			Target string        `json:"target"`
			Events []eventReport `json:"events"`
		}{name, reps})
	}
	if len(reps) == 0 {
		fact := "no destructive events recorded for " + name
		if !from.IsZero() {
			fact += " since " + a.printer.Time(from)
		}
		a.printer.Message(msg.Message{Level: msg.LevelOK, Target: name, Fact: fact})
		return nil
	}
	t := cliout.Table{Columns: []cliout.Column{
		{Header: "#", Priority: 5}, {Header: "TIME", Priority: 5}, {Header: "AT", Priority: 3},
		{Header: "TYPE", Priority: 5}, {Header: "OBJECT", Priority: 5},
	}}
	for _, e := range reps {
		t.Rows = append(t.Rows, []cliout.Cell{
			{Text: "#" + strconv.Itoa(e.Number), Style: cliout.Bold}, {Text: a.printer.Time(e.Time)},
			{Text: eventAt(e), Style: cliout.Dim}, {Text: e.Type}, {Text: eventObject(e)},
		})
	}
	return a.printer.Table(t)
}

// eventAt is where an event is in the log, for people: its transaction,
// or its oplog timestamp.
func eventAt(e eventReport) string {
	switch {
	case e.XID != "":
		return "xid " + e.XID
	case e.OplogTS != "":
		return "ts " + e.OplogTS
	}
	return e.Position
}

// eventObject is what an event affected, with the Postgres database a
// table was in.
func eventObject(e eventReport) string {
	if e.Database != "" {
		return e.Object + " in " + e.Database
	}
	return e.Object
}

// knownTarget returns a target's ID, for a target in the config or one
// the repository knows.
func knownTarget(ctx context.Context, cfg *config.Config, r *repo.Repository, name string) (string, error) {
	tid, err := r.TargetID(name)
	if err != nil {
		return "", err
	}
	if _, ok := cfg.Targets[name]; ok {
		return tid, nil
	}
	targets, err := r.Targets(ctx)
	if err != nil {
		return "", err
	}
	if _, ok := targets[tid]; ok {
		return tid, nil
	}
	_, err = configTarget(cfg, name)
	return "", err
}
