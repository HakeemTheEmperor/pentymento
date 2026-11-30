// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
)

// notifyFlush bounds how long a one-shot command spends delivering its
// alerts before it exits; the rest wait in the outbox for the agent or
// the next command (PRD 7.12).
const notifyFlush = 10 * time.Second

// notifier builds the notifier for this process: the config's channels,
// the shared outbox under work_dir, and a journal entry per delivery
// attempt when the repository is open. It is nil without channels.
func (a *app) notifier(cfg *config.Config, r *repo.Repository, tel *telemetry.Telemetry) *notify.Notifier {
	work, err := cfg.WorkDirPath()
	if err != nil || len(cfg.Notify.Channels) == 0 {
		return nil
	}
	host, _ := os.Hostname()
	if tel == nil {
		tel = a.tel
	}
	var journal func(context.Context, notify.Attempt)
	if r != nil {
		journal = func(ctx context.Context, at notify.Attempt) { journalAttempt(ctx, r, cfg, at) }
	}
	return notify.New(notify.Options{
		Config: cfg.Notify, WorkDir: work, Host: host, Resolver: a.resolver(), Journal: journal,
		Log: tel.Component("notify"), Version: currentVersion().Version,
	})
}

// journalAttempt records one delivery attempt (PRD 7.12): the channel, what
// was sent and how it went, never the URL.
func journalAttempt(ctx context.Context, r *repo.Repository, cfg *config.Config, at notify.Attempt) {
	tid := ""
	if at.Alert.Target != "" {
		tid, _ = r.TargetID(at.Alert.Target)
	}
	op := r.BeginOperation(repo.CurrentIdentity(), "notify", tid, "", cfg.Notify.Channels[at.Channel].URL)
	what := fmt.Sprintf("%s: %s %s", at.Channel, at.Alert.Kind, at.Alert.Event)
	err := at.Err
	switch {
	case err == nil:
		op.Note(what + ": delivered")
	case at.GaveUp:
		err = fmt.Errorf("%s: gave up after %s: %w", what, notify.GiveUpAfter, err)
	default:
		err = fmt.Errorf("%s: %w; it will be retried", what, err)
	}
	_ = op.Finish(ctx, repo.ResultOK, err)
}

func (a *app) notifyCommand() *cobra.Command {
	c := group("notify", "Work with notifications",
		"Send a sample critical alert to a channel", "pentym notify test --channel <name> --severity critical")
	var channel, severity string
	test := &cobra.Command{
		Use:   "test",
		Short: "Send a sample notification",
		Long: "Send a sample alert to a configured channel now, through the same channel code as real alerts, and report " +
			"whether it arrived. A heartbeat channel gets a ping. The attempt is journaled when the repository can be " +
			"unlocked without a prompt. It exits with code 1 when delivery fails.",
		Example: example(
			"Send a sample critical alert to a channel", "pentym notify test --channel team-slack --severity critical",
			"Check a heartbeat URL", "pentym notify test --channel hc-backup"),
		Args: args(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if channel == "" {
				return newUsageError(cmd, "--channel is required: the name of a channel under notify.channels")
			}
			sev, err := notify.ParseSeverity(severity)
			if err != nil {
				return newUsageError(cmd, "--severity: "+err.Error())
			}
			return a.runNotifyTest(cmd.Context(), channel, sev)
		},
	}
	test.Flags().StringVar(&channel, "channel", "", "the configured channel to send to")
	test.Flags().StringVar(&severity, "severity", "warning", "severity of the sample: critical, warning or info")
	c.AddCommand(test)
	return c
}

func (a *app) runNotifyTest(ctx context.Context, channel string, sev notify.Severity) error {
	cfg, err := a.repoConfig()
	if err != nil {
		return err
	}
	if _, ok := cfg.Notify.Channels[channel]; !ok {
		return &msg.Error{Code: msg.ExitConfig, Message: msg.Message{
			Level: msg.LevelFailed, Fact: "no channel " + channel + " under notify.channels",
			Next: "add it to the config, or use one of the configured channels",
		}}
	}
	// Journal the attempt when the repository opens without a prompt.
	var r *repo.Repository
	if cfg.Repository.Configured() && !cfg.Repository.Key.IsZero() {
		if _, or, err := a.openRepo(ctx); err == nil {
			if _, err := a.unlock(ctx, cfg, or, repo.UnlockOptions{}); err == nil {
				r = or
			}
		}
	}
	err = a.notifier(cfg, r, nil).Test(ctx, channel, sev)
	if a.opts.json {
		rep := struct {
			Channel   string `json:"channel"`
			Severity  string `json:"severity"`
			Delivered bool   `json:"delivered"`
			Error     string `json:"error,omitempty"`
		}{Channel: channel, Severity: sev.String(), Delivered: err == nil}
		if err != nil {
			rep.Error = err.Error()
		}
		if werr := a.printer.WriteJSON(rep); werr != nil {
			return werr
		}
		if err != nil {
			return silentExit(msg.ExitFailure)
		}
		return nil
	}
	if err != nil {
		return &msg.Error{Code: msg.ExitFailure, Err: err, Message: msg.Message{
			Level: msg.LevelFailed, ID: notify.IDUndelivered, Fact: "the sample did not reach " + channel,
			Cause: err.Error(),
			Next:  "check the channel's URL reference and that this machine can reach it over https",
		}}
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: "a sample " + sev.String() + " alert reached " + channel})
	return nil
}
