// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/agent"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/service"
)

// serviceSpec is the service for this machine: this executable, with the
// config file pentym would read (--config, PENTYM_CONFIG or the
// platform's default).
func (a *app) serviceSpec() (service.Spec, error) {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		return service.Spec{}, &msg.Error{Code: msg.ExitConfig, Message: msg.Message{
			Level: msg.LevelFailed, Fact: "pentym installs as a service on Linux (systemd), macOS (launchd) and Windows, not " + runtime.GOOS,
			Next: "run pentym agent under your system's service manager yourself",
		}}
	}
	exe, err := os.Executable()
	if err != nil {
		return service.Spec{}, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	cfg, err := filepath.Abs(a.configPath())
	if err != nil {
		return service.Spec{}, err
	}
	spec := service.Spec{OS: runtime.GOOS, Executable: exe, ConfigPath: cfg}
	// The secret files the config names, such as the agent key init
	// saved, must be readable by the service's account too. A config that
	// does not load is reported when the agent starts.
	if c, err := config.Load(cfg, nil); err == nil {
		spec.SecretFiles = c.SecretFiles()
	}
	return spec, nil
}

// serviceManager returns the manager for this machine's service manager.
// Tests never get one: commands that walk every subcommand would
// otherwise install or stop real services on the machine running them.
func (a *app) serviceManager() (*service.Manager, error) {
	if testing.Testing() {
		return nil, &msg.Error{Code: msg.ExitFailure, Message: msg.Message{
			Level: msg.LevelFailed, Fact: "the system's services are not changed from tests",
			Next: "internal/service tests install, start, stop and uninstall with fakes",
		}}
	}
	spec, err := a.serviceSpec()
	if err != nil {
		return nil, err
	}
	m, err := service.NewManager(spec, service.RealSystem{})
	if err != nil {
		return nil, &msg.Error{Code: msg.ExitConfig, Err: err, Message: msg.Message{
			Level: msg.LevelFailed, Fact: err.Error(), Next: "pentym agent install --print",
		}}
	}
	return m, nil
}

// serviceError explains a service manager error, most often missing
// privileges.
func serviceError(verb string, err error) error {
	if errors.Is(err, service.ErrNotElevated) {
		next := "sudo pentym agent " + verb
		if runtime.GOOS == "windows" {
			next = "run pentym agent " + verb + " in a PowerShell opened with Run as administrator"
		}
		return &msg.Error{Code: msg.ExitAccess, Err: err, Message: msg.Message{
			Level: msg.LevelFailed, Fact: "pentym agent " + verb + " changes the system's services, which needs root or an administrator",
			Next: next,
		}}
	}
	var me *msg.Error
	if errors.As(err, &me) {
		return err
	}
	return &msg.Error{Code: msg.ExitFailure, Err: err, Message: msg.Message{
		Level: msg.LevelFailed, Fact: "pentym agent " + verb + " failed", Cause: err.Error(),
		Next: "pentym agent install --print shows the service files, to check or install by hand",
	}}
}

func (a *app) serviceCommands() []*cobra.Command {
	var printOnly bool
	install := &cobra.Command{
		Use:   "install",
		Short: "Install the agent as an operating-system service",
		Long: "Register pentym agent with the system's service manager (PRD 7.14), reading the config file --config names, " +
			"or PENTYM_CONFIG, or the platform's default. It needs root or an administrator, and does not start the agent.\n\n" +
			"  Linux    a systemd unit, restarted on failure, run as the pentym user (created when missing), work_dir\n" +
			"           under /var/cache/pentym, 45 s to stop\n" +
			"  macOS    a launchd daemon, kept alive, run as the _pentym user (created when missing), logging to\n" +
			"           /usr/local/var/log/pentym, 45 s to stop\n" +
			"  Windows  a service started automatically and restarted on failure, run as the virtual account\n" +
			"           NT SERVICE\\pentym, which is given read access to the config's directory\n\n" +
			"On Linux and macOS the config file is made readable by the service user only. --print shows the service " +
			"files instead of installing them (on Windows, a PowerShell script doing the same), for configuration management.",
		Example: example(
			"Install the agent service", "sudo pentym agent install",
			"Print the service files instead of installing", "pentym agent install --print"),
		Args: args(),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runInstall(cmd.Context(), printOnly) },
	}
	install.Flags().BoolVar(&printOnly, "print", false, "print the service files instead of installing them")

	uninstall := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the agent service",
		Long: "Stop the agent service and remove it from the service manager. The service user, the config file and the " +
			"agent's data are left in place; the repository is not touched.",
		Example: example("Remove the agent service", "pentym agent uninstall"),
		Args:    args(),
		RunE: func(*cobra.Command, []string) error {
			return a.runService("uninstall", func(m *service.Manager) error { return m.Uninstall() },
				"the agent service was removed; the service user, the config and the agent's data are left in place")
		},
	}
	start := &cobra.Command{
		Use:     "start",
		Short:   "Start the agent service",
		Long:    "Start the installed agent service. pentym status shows when it captures each target.",
		Example: example("Start the agent service", "pentym agent start"),
		Args:    args(),
		RunE: func(*cobra.Command, []string) error {
			return a.runService("start", func(m *service.Manager) error { return m.Start() }, "the agent service is starting; pentym status shows it")
		},
	}
	stop := &cobra.Command{
		Use:   "stop",
		Short: "Stop the agent service",
		Long: fmt.Sprintf("Stop the agent service. The agent stops gracefully: it uploads what it captured, writes a final "+
			"heartbeat and releases its leases, within 30 s; the service manager waits %d s.", service.StopTimeout),
		Example: example("Stop the agent service", "pentym agent stop"),
		Args:    args(),
		RunE: func(*cobra.Command, []string) error {
			return a.runService("stop", func(m *service.Manager) error { return m.Stop() }, "the agent service stopped")
		},
	}
	return []*cobra.Command{install, uninstall, start, stop}
}

func (a *app) runInstall(ctx context.Context, printOnly bool) error {
	spec, err := a.serviceSpec()
	if err != nil {
		return err
	}
	if printOnly {
		files := service.Files(spec)
		if a.opts.json {
			return a.printer.WriteJSON(struct {
				Files []service.File `json:"files"`
			}{files})
		}
		for _, f := range files {
			if f.Path != "" {
				_, _ = fmt.Fprintf(a.stdout, "# %s\n", f.Path)
			}
			_, _ = fmt.Fprint(a.stdout, f.Content)
		}
		return nil
	}
	m, err := a.serviceManager()
	if err != nil {
		return err
	}
	rep, err := m.Install(ctx)
	if err != nil {
		return serviceError("install", err)
	}
	if a.opts.json {
		return a.printer.WriteJSON(rep)
	}
	for _, s := range rep.Steps {
		a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: s})
	}
	if !rep.ConfigFound {
		a.printer.Message(msg.Message{Level: msg.LevelWarning, Fact: "there is no config at " + rep.Config + " yet; the agent will not start without one",
			Next: "create it (pentym init writes one), then pentym agent start"})
	}
	if runtime.GOOS == "linux" {
		a.printer.Message(msg.Message{Level: msg.LevelWarning,
			Fact: "the service's control socket is under its own work_dir, which other users' pentym does not look in",
			Next: "set agent.socket: /run/pentym/agent.sock in the config, so pentym status --live and backup --now reach it"})
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: "the agent service is installed as " + rep.User, Next: "pentym agent start"})
	return nil
}

func (a *app) runService(verb string, fn func(*service.Manager) error, done string) error {
	m, err := a.serviceManager()
	if err != nil {
		return err
	}
	if err := fn(m); err != nil {
		return serviceError(verb, err)
	}
	if a.opts.json {
		return a.printer.WriteJSON(struct {
			Status string `json:"status"`
		}{m.Status()})
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: done})
	return nil
}

// runAgentService runs the agent: under the Windows service manager when
// it started this process, otherwise in the foreground until a signal.
func (a *app) runAgentService(ctx context.Context) error {
	if !service.UnderWindowsSCM() {
		return a.runAgent(ctx)
	}
	spec, err := a.serviceSpec()
	if err != nil {
		return err
	}
	return service.RunUnderSCM(spec, a.runAgent, agent.ShutdownDeadline+5*time.Second, func(err error) {
		// The Event Log has the agent's own error lines; this is the last.
		_, _ = fmt.Fprintln(os.Stderr, "pentym agent stopped: "+strings.TrimSpace(err.Error()))
	})
}
