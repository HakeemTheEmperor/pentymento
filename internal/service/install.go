// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kardianos/service"
)

// System is what installing touches outside the service manager, so tests
// can see it without changing the machine.
type System interface {
	// Run runs a command and returns its combined output.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// Elevated reports whether this process runs as root or, on Windows,
	// as an elevated administrator.
	Elevated() bool
	UserExists(name string) bool
	Exists(path string) bool
	// Own makes path, created as a directory when it does not exist,
	// belong to user with mode.
	Own(path, user string, mode os.FileMode, dir bool) error
}

// ErrNotElevated means the command needs root or an administrator.
var ErrNotElevated = errors.New("managing the service needs root, or an elevated administrator on Windows")

// Manager installs and controls the agent service.
type Manager struct {
	Spec Spec
	Sys  System
	svc  controller
}

// controller is the part of a kardianos service the manager uses.
type controller interface {
	Install() error
	Uninstall() error
	Start() error
	Stop() error
	Status() (service.Status, error)
}

// noProgram is the program kardianos needs to manage, not run, a service.
type noProgram struct{}

func (noProgram) Start(service.Service) error { return nil }
func (noProgram) Stop(service.Service) error  { return nil }

// kardianosConfig is the service's kardianos configuration: our own unit and plist
// text, so what install writes is exactly what --print shows.
func kardianosConfig(s Spec) *service.Config {
	c := &service.Config{
		Name: Name, DisplayName: displayName, Description: Description,
		Executable: s.Executable, Arguments: s.Args(), Option: service.KeyValue{},
	}
	switch s.OS {
	case "linux":
		c.Option["SystemdScript"] = SystemdUnit(s)
	case "darwin":
		c.Option["LaunchdConfig"] = LaunchdPlist(s)
		c.Option["KeepAlive"] = true
		c.Option["RunAtLoad"] = true
	case "windows":
		c.UserName = windowsUser
		c.Option["StartType"] = "automatic"
		c.Option["OnFailure"] = "restart"
		c.Option["OnFailureDelayDuration"] = "5s"
		c.Option["OnFailureResetPeriod"] = 86400
	}
	return c
}

// NewManager returns a manager for this machine's service manager. On
// Linux only systemd is supported.
func NewManager(spec Spec, sys System) (*Manager, error) {
	svc, err := service.New(noProgram{}, kardianosConfig(spec))
	if err != nil {
		return nil, err
	}
	if spec.OS == "linux" && service.ChosenSystem() != nil && service.ChosenSystem().String() != "linux-systemd" {
		return nil, fmt.Errorf("this system's service manager is %s; pentym installs only as a systemd unit (pentym agent install --print shows it)",
			service.ChosenSystem().String())
	}
	return &Manager{Spec: spec, Sys: sys, svc: svc}, nil
}

// Report says what install did.
type Report struct {
	User        string   `json:"user"`
	UserCreated bool     `json:"user_created"`
	Config      string   `json:"config"`
	ConfigFound bool     `json:"config_found"`
	Files       []string `json:"files"`
	Steps       []string `json:"steps"`
}

// Install prepares the account, the config's ownership and the directories
// the agent needs, and registers the service. It does not start it.
func (m *Manager) Install(ctx context.Context) (*Report, error) {
	if !m.Sys.Elevated() {
		return nil, ErrNotElevated
	}
	s := m.Spec
	rep := &Report{User: s.User(), Config: s.ConfigPath, ConfigFound: m.Sys.Exists(s.ConfigPath)}
	created, err := m.ensureUser(ctx)
	if err != nil {
		return rep, err
	}
	rep.UserCreated = created
	if created {
		rep.Steps = append(rep.Steps, "created the "+s.User()+" user")
	}
	// Windows' virtual account NT SERVICE\pentym exists only once the
	// service does, so there the service is registered before the account
	// is given access, and removed again if that fails.
	registerFirst := s.OS == "windows"
	if registerFirst {
		if err := m.svc.Install(); err != nil {
			return rep, fmt.Errorf("register the service: %w", err)
		}
	}
	if err := m.prepare(ctx, rep); err != nil {
		if registerFirst {
			_ = m.svc.Uninstall()
		}
		return rep, err
	}
	if !registerFirst {
		if err := m.svc.Install(); err != nil {
			return rep, fmt.Errorf("register the service: %w", err)
		}
	}
	for _, f := range Files(s) {
		if f.Path != "" {
			rep.Files = append(rep.Files, f.Path)
		}
	}
	rep.Steps = append(rep.Steps, "registered the "+Name+" service")
	return rep, nil
}

// prepare gives the service account what it needs: its config, and on
// macOS a home and a log directory.
func (m *Manager) prepare(ctx context.Context, rep *Report) error {
	s := m.Spec
	switch s.OS {
	case "windows":
		dir := configDir(s)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		if out, err := m.Sys.Run(ctx, "icacls", dir, "/grant", windowsUser+":(OI)(CI)RX"); err != nil {
			return fmt.Errorf("let %s read %s: %w: %s", windowsUser, dir, err, strings.TrimSpace(string(out)))
		}
		rep.Steps = append(rep.Steps, "let "+windowsUser+" read "+dir)
		for _, f := range s.SecretFiles {
			if !m.Sys.Exists(f) {
				continue
			}
			if out, err := m.Sys.Run(ctx, "icacls", f, "/grant", windowsUser+":R"); err != nil {
				return fmt.Errorf("let %s read %s: %w: %s", windowsUser, f, err, strings.TrimSpace(string(out)))
			}
			rep.Steps = append(rep.Steps, "let "+windowsUser+" read "+f)
		}
		return nil
	case "darwin":
		for _, d := range []string{darwinHome, darwinLogDir} {
			if err := m.Sys.Own(d, s.User(), 0o750, true); err != nil {
				return fmt.Errorf("create %s: %w", d, err)
			}
		}
		rep.Steps = append(rep.Steps, "created "+darwinHome+" and "+darwinLogDir+" for "+s.User())
	}
	if rep.ConfigFound {
		if err := m.Sys.Own(s.ConfigPath, s.User(), 0o600, false); err != nil {
			return fmt.Errorf("give %s to %s: %w", s.ConfigPath, s.User(), err)
		}
		rep.Steps = append(rep.Steps, "made "+s.ConfigPath+" readable by "+s.User()+" only")
	}
	for _, f := range s.SecretFiles {
		if !m.Sys.Exists(f) {
			continue
		}
		if err := m.Sys.Own(f, s.User(), 0o600, false); err != nil {
			return fmt.Errorf("give %s to %s: %w", f, s.User(), err)
		}
		rep.Steps = append(rep.Steps, "made "+f+" readable by "+s.User()+" only")
	}
	return nil
}

// ensureUser creates the service account on Linux and macOS when it is
// missing, and reports whether it did. Windows' virtual account needs no
// creation.
func (m *Manager) ensureUser(ctx context.Context) (bool, error) {
	s := m.Spec
	if s.OS == "windows" || m.Sys.UserExists(s.User()) {
		return false, nil
	}
	var cmds [][]string
	if s.OS == "darwin" {
		id, err := m.freeDarwinID(ctx)
		if err != nil {
			return false, err
		}
		cmds = darwinUserCommands(id)
	} else {
		shell := "/bin/false"
		for _, sh := range []string{"/usr/sbin/nologin", "/sbin/nologin"} {
			if m.Sys.Exists(sh) {
				shell = sh
				break
			}
		}
		cmds = [][]string{{"useradd", "--system", "--user-group", "--no-create-home", "--home-dir", "/var/lib/pentym",
			"--shell", shell, "--comment", "Pentymento agent", linuxUser}}
	}
	for _, c := range cmds {
		if out, err := m.Sys.Run(ctx, c[0], c[1:]...); err != nil {
			return false, fmt.Errorf("create the %s user (%s): %w: %s", s.User(), strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return true, nil
}

// darwinUserCommands create a hidden system user and group _pentym with
// one ID, no login shell and no password, as macOS daemons have.
func darwinUserCommands(id int) [][]string {
	n := strconv.Itoa(id)
	g, u := "/Groups/"+darwinUser, "/Users/"+darwinUser
	return [][]string{
		{"dscl", ".", "-create", g},
		{"dscl", ".", "-create", g, "PrimaryGroupID", n},
		{"dscl", ".", "-create", g, "RealName", "Pentymento agent"},
		{"dscl", ".", "-create", g, "Password", "*"},
		{"dscl", ".", "-create", u},
		{"dscl", ".", "-create", u, "UniqueID", n},
		{"dscl", ".", "-create", u, "PrimaryGroupID", n},
		{"dscl", ".", "-create", u, "UserShell", "/usr/bin/false"},
		{"dscl", ".", "-create", u, "RealName", "Pentymento agent"},
		{"dscl", ".", "-create", u, "NFSHomeDirectory", darwinHome},
		{"dscl", ".", "-create", u, "Password", "*"},
		{"dscl", ".", "-create", u, "IsHidden", "1"},
	}
}

// freeDarwinID is the lowest ID from 300 to 499, the range macOS leaves to
// daemons, that no user and no group has.
func (m *Manager) freeDarwinID(ctx context.Context) (int, error) {
	used := map[int]bool{}
	for _, q := range [][]string{{"/Users", "UniqueID"}, {"/Groups", "PrimaryGroupID"}} {
		out, err := m.Sys.Run(ctx, "dscl", ".", "-list", q[0], q[1])
		if err != nil {
			return 0, fmt.Errorf("list the IDs in use: %w", err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 {
				if n, err := strconv.Atoi(f[1]); err == nil {
					used[n] = true
				}
			}
		}
	}
	for id := 300; id < 500; id++ {
		if !used[id] {
			return id, nil
		}
	}
	return 0, errors.New("no free user and group ID between 300 and 499")
}

// Uninstall stops the service and removes it. The account, the config and
// the agent's data are left in place.
func (m *Manager) Uninstall() error {
	if !m.Sys.Elevated() {
		return ErrNotElevated
	}
	_ = m.svc.Stop()
	return m.svc.Uninstall()
}

// Start starts the installed service.
func (m *Manager) Start() error {
	if !m.Sys.Elevated() {
		return ErrNotElevated
	}
	return m.svc.Start()
}

// Stop stops it, waiting for the agent's graceful stop.
func (m *Manager) Stop() error {
	if !m.Sys.Elevated() {
		return ErrNotElevated
	}
	return m.svc.Stop()
}

// Status is the service's state: running, stopped or not installed.
func (m *Manager) Status() string {
	st, err := m.svc.Status()
	switch {
	case errors.Is(err, service.ErrNotInstalled):
		return "not installed"
	case err != nil:
		return "unknown"
	case st == service.StatusRunning:
		return "running"
	case st == service.StatusStopped:
		return "stopped"
	}
	return "unknown"
}

// RealSystem is the machine itself.
type RealSystem struct{}

// Run runs a command.
func (RealSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return command(ctx, name, args...).CombinedOutput()
}

// Exists reports whether path exists.
func (RealSystem) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Own creates a directory when asked and it is missing, then gives path to
// user with mode.
func (RealSystem) Own(path, user string, mode os.FileMode, dir bool) error {
	if dir {
		// Parents it creates are open to all, as /usr/local/var/log
		// usually is: with mode, the user could not reach path.
		path = filepath.Clean(path)
		// #nosec G301 -- the service user must traverse the parents.
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	return chown(path, user)
}
