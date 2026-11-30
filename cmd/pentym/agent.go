// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/agent"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/control"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/ops"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/retention"
	"github.com/HakeemTheEmperor/pentymento/internal/scheduler"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

func (a *app) agentCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "agent",
		Short: "Run continuous capture and the scheduler",
		Long: "Run the agent in the foreground until it is stopped (Ctrl-C or SIGTERM). For every configured target it holds " +
			"the capture lease, so exactly one agent captures each target, and it writes a heartbeat to the repository every 30 s. " +
			"On a graceful stop it finishes within 30 s: it stops capture, writes a final heartbeat and releases its leases, " +
			"so a standby agent takes over at once.\n\n" +
			"While it holds a target's lease it also runs the target's schedule (schedule: backup, verify, prune, check, " +
			"in the target's timezone): runs never overlap, at most one heavy job runs at a time, and every run and skip " +
			"is journaled. A target with no successful backup within its schedule's allowance is reported as overdue.\n\n" +
			"It unlocks the repository with repository.key, which should be an agent slot: with agent.write_only on (the " +
			"default) it refuses a slot that can read backups. On Linux and macOS, SIGHUP reloads the configuration without " +
			"disturbing targets whose settings did not change.",
		Example: example(
			"Run the agent in the foreground", "pentym agent",
			"Install and start the agent as a service", "pentym agent install"),
		Args: args(),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runAgent(cmd.Context()) },
	}
	install := stub("install", "Install the agent as an operating-system service", args(),
		"Install the agent service", "pentym agent install",
		"Print the service files instead of installing", "pentym agent install --print")
	install.Flags().Bool("print", false, "print the service files instead of installing them")
	c.AddCommand(
		install,
		stub("uninstall", "Remove the agent service", args(), "Remove the agent service", "pentym agent uninstall"),
		stub("start", "Start the agent service", args(), "Start the agent service", "pentym agent start"),
		stub("stop", "Stop the agent service", args(), "Stop the agent service", "pentym agent stop"),
		a.agentReloadCommand(),
	)
	return c
}

// runAgent runs the agent until a signal stops it (SDD 9.4, 9.5).
func (a *app) runAgent(ctx context.Context) error {
	// Storage requests are timed from the first one (SDD 10.2).
	metrics := telemetry.NewMetrics()
	a.observe = func(op string, d time.Duration, err error) {
		metrics.BackendRequestDuration.WithLabelValues(op).Observe(d.Seconds())
		if err != nil {
			metrics.BackendRequestErrors.WithLabelValues(op).Inc()
		}
	}
	cfg, r, err := a.openRepo(ctx)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx, cfg, r, repo.UnlockOptions{}); err != nil {
		return err
	}
	level := slog.LevelInfo
	if a.opts.debug {
		level = slog.LevelDebug
	}
	logger, closeLogs, err := a.agentLogger(cfg, level)
	if err != nil {
		return err
	}
	defer closeLogs()
	tel := telemetry.New(logger, metrics)
	work, err := cfg.WorkDirPath()
	if err != nil {
		return err
	}
	set := instance.NewSet(instance.NewEnv(work, cfg.Tools, &toolrun.Runner{Logger: tel.Component("toolrun")}), cfg.Providers())
	var ag *agent.Agent
	n := a.notifier(cfg, r, tel)
	backupNow := func(ctx context.Context, t agent.Target) (any, error) {
		eng, err := a.newEngine(ag.Config(), t.Config)
		if err != nil {
			return nil, err
		}
		b := &ops.Backup{
			Repo: r, Engine: eng, Target: engine.Target{Name: t.Name, Config: t.Config},
			Identity: repo.CurrentIdentity(), Credential: t.Config.Credentials.Backup.Password, Telemetry: tel, Notifier: n,
		}
		res, err := b.Run(ctx)
		if err != nil {
			return nil, err
		}
		return a.backupReport(t.Name, res), nil
	}
	engineFor := func(t agent.Target) (engine.Engine, error) { return a.newEngine(ag.Config(), t.Config) }
	jobs := a.scheduledJobs(r, tel, n, work, func() *config.Config { return ag.Config() }, backupNow)
	ag, err = agent.New(agent.Options{Config: cfg, Repo: r, Telemetry: tel, Cleanup: set.CleanLeftovers, Backup: backupNow, Engine: engineFor,
		Jobs: jobs, Notifier: n})
	if err != nil {
		return err
	}
	reload := func(ctx context.Context) (*agent.ReloadResult, error) {
		next, err := a.repoConfig()
		if err != nil {
			return nil, err
		}
		return ag.Reload(ctx, next)
	}

	// The control socket, and the TCP health port when configured.
	sock, err := cfg.AgentSocket()
	if err != nil {
		return err
	}
	l, err := control.Listen(sock)
	if err != nil {
		return err
	}
	cs := &control.Server{Agent: ag, Reload: reload, Backup: ag.BackupNow, Metrics: tel.Metrics.Handler(),
		PProf: cfg.Agent.Debug.PProf, Logger: tel.Component("control")}
	servers := []*http.Server{{Handler: cs.Handler(), ReadHeaderTimeout: 10 * time.Second}}
	listeners := []net.Listener{l}
	if addr := cfg.Agent.HealthListen; addr != "" {
		hl, err := net.Listen("tcp", addr)
		if err != nil {
			_ = l.Close()
			return fmt.Errorf("open the health port %s: %w", addr, err)
		}
		servers = append(servers, &http.Server{Handler: control.HealthHandler(ag, tel.Metrics.Handler()), ReadHeaderTimeout: 10 * time.Second})
		listeners = append(listeners, hl)
	}
	for i, s := range servers {
		go func() { _ = s.Serve(listeners[i]) }()
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for _, s := range servers {
			_ = s.Shutdown(sctx)
		}
	}()
	logger.Info("control socket open", "socket", sock, "health_listen", cfg.Agent.HealthListen)

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopReload := onReloadSignal(func() {
		if _, err := reload(ctx); err != nil {
			logger.Error("the configuration did not reload", "error", err)
		}
	})
	defer stopReload()
	return ag.Run(ctx)
}

// scheduledJobs are the jobs the agent's scheduler runs (PRD 7.9): backup,
// verify (the standard preset), prune (the whole repository's retention
// policy, without asking) and check (a sample of the target's data), each
// journaled as the one-shot command is.
func (a *app) scheduledJobs(r *repo.Repository, tel *telemetry.Telemetry, n *notify.Notifier, work string, cfg func() *config.Config,
	backup func(context.Context, agent.Target) (any, error)) map[string]agent.JobFunc {
	return map[string]agent.JobFunc{
		scheduler.JobBackup: func(ctx context.Context, t agent.Target) error {
			_, err := backup(ctx, t)
			return err
		},
		scheduler.JobVerify: func(ctx context.Context, t agent.Target) error {
			c := cfg()
			eng, err := a.newEngine(c, t.Config)
			if err != nil {
				return err
			}
			o := &ops.Verify{
				Repo: r, Engine: eng, Target: engine.Target{Name: t.Name, Config: t.Config}, Preset: ops.PresetStandard,
				Identity: repo.CurrentIdentity(), Credential: c.Repository.Key, Telemetry: tel,
				Instances: a.starters(c, work), WorkDir: work, Notifier: n,
			}
			_, err = o.Run(ctx)
			return err
		},
		scheduler.JobPrune: func(ctx context.Context, _ agent.Target) error {
			p := a.pruner(cfg(), r, tel)
			p.Notifier = n
			pl, err := p.Plan(ctx)
			if err != nil {
				return err
			}
			for _, tp := range pl.Refused() {
				tel.Component("prune").Error(refusedMessage(tp).Fact, "id", string(retention.IDBackupsFailing), "target", tp.Name)
			}
			_, err = p.Run(ctx, pl)
			return err
		},
		scheduler.JobCheck: func(ctx context.Context, t agent.Target) error {
			_, integrity, err := checkJournaled(ctx, r, n, t.Name, t.ID,
				repo.CheckOptions{Target: t.ID, Sample: repo.DefaultCheckSample}, cfg().Repository.Key)
			return firstErr(err, integrity)
		},
	}
}

// agentLogger is the agent's logger (SDD 10.1): JSON on stdout for a
// service and text in a terminal; a copy, as JSON, in log.file when it is
// set, rotated by size; and warnings and errors in the Windows Event Log.
// The returned function closes the file and the Event Log.
func (a *app) agentLogger(cfg *config.Config, level slog.Level) (*slog.Logger, func(), error) {
	sinks := []telemetry.Sink{{W: a.stdout, Format: a.opts.logFormat, TTY: a.printer.OutTerminal}}
	var closers []func() error
	var extra []slog.Handler
	if p := cfg.Log.File; p != "" {
		f, err := telemetry.OpenRotatingFile(p, cfg.Log.MaxSize(), cfg.Log.Keep())
		if err != nil {
			return nil, nil, &msg.Error{Code: msg.ExitConfig, Err: err, Message: msg.Message{
				Level: msg.LevelFailed, Fact: "cannot open the log file " + p, Cause: err.Error(),
				Next: "check log.file in the config, and that the agent's user can write to its directory",
			}}
		}
		closers = append(closers, f.Close)
		sinks = append(sinks, telemetry.Sink{W: f, Format: telemetry.FormatJSON})
	}
	// Not from tests: they would write to the machine's real Event Log.
	if !testing.Testing() {
		events, closeEvents, err := telemetry.OpenEventLog(eventSource)
		if err == nil && events != nil {
			extra = append(extra, events)
			closers = append(closers, closeEvents)
		} // no Event Log: stdout and the file still have everything
	}
	logger, err := telemetry.NewTeeLogger(level, sinks, extra...)
	if err != nil {
		for _, c := range closers {
			_ = c()
		}
		return nil, nil, err
	}
	return logger, func() {
		for _, c := range closers {
			_ = c()
		}
	}, nil
}

// eventSource is the agent's Windows Event Log source.
const eventSource = "pentym"

func (a *app) agentReloadCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "reload",
		Short: "Reload the running agent's configuration without dropping connections",
		Long: "Ask the running agent, through its control socket, to reload its configuration: new targets start, removed " +
			"ones stop and release their leases, changed ones restart, and targets whose settings did not change keep " +
			"their connections. A reload cannot switch repositories.",
		Example: example("Reload the configuration", "pentym agent reload"),
		Args:    args(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			cfg, err := a.repoConfig()
			if err != nil {
				return err
			}
			sock, err := cfg.AgentSocket()
			if err != nil {
				return err
			}
			res, err := control.NewClient(sock).Reload(ctx)
			if errors.Is(err, control.ErrUnreachable) {
				return a.agentUnreachable(ctx, cfg, sock, err, "start the agent: pentym agent")
			}
			if err != nil {
				return err
			}
			if a.opts.json {
				return a.printer.WriteJSON(res)
			}
			a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: fmt.Sprintf(
				"agent reloaded: %d added, %d removed, %d restarted, %d rescheduled, %d unchanged",
				len(res.Added), len(res.Removed), len(res.Restarted), len(res.Rescheduled), len(res.Unchanged))})
			return nil
		},
	}
}
