// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package service

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kardianos/service"
)

func spec(goos string) Spec {
	switch goos {
	case "darwin":
		return Spec{OS: goos, Executable: "/usr/local/bin/pentym", ConfigPath: "/usr/local/etc/pentym/config.yaml"}
	case "windows":
		return Spec{OS: goos, Executable: `C:\Program Files\pentym\pentym.exe`, ConfigPath: `C:\ProgramData\pentym\config.yaml`}
	}
	return Spec{OS: goos, Executable: "/usr/local/bin/pentym", ConfigPath: "/etc/pentym/config.yaml"}
}

func TestSystemdUnit(t *testing.T) {
	u := SystemdUnit(spec("linux"))
	for _, want := range []string{
		"\nUser=pentym\n", "\nGroup=pentym\n", "\nRestart=on-failure\n", "\nTimeoutStopSec=45\n",
		"\nExecStart=/usr/local/bin/pentym agent --config /etc/pentym/config.yaml\n",
		"\nCacheDirectory=pentym\n", "\nEnvironment=XDG_CACHE_HOME=/var/cache\n", "\nRuntimeDirectory=pentym\n",
		"\nWantedBy=multi-user.target\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "{{") {
		t.Error("the unit holds template markers, which kardianos would expand")
	}
	// Paths with spaces and percent signs are quoted for systemd.
	u = SystemdUnit(Spec{OS: "linux", Executable: "/opt/my tools/pentym", ConfigPath: "/etc/pentym/100%.yaml"})
	if !strings.Contains(u, `ExecStart="/opt/my tools/pentym" agent --config "/etc/pentym/100%%.yaml"`) {
		t.Errorf("quoting:\n%s", u)
	}
}

func TestLaunchdPlist(t *testing.T) {
	p := LaunchdPlist(Spec{OS: "darwin", Executable: "/usr/local/bin/pentym", ConfigPath: "/usr/local/etc/pentym/a&b.yaml"})
	d := xml.NewDecoder(strings.NewReader(p))
	d.Strict = true
	for {
		_, err := d.Token()
		if err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("not well-formed XML: %v\n%s", err, p)
			}
			break
		}
	}
	for _, want := range []string{
		"<string>_pentym</string>", "<key>KeepAlive</key>\n\t<true/>", "<integer>45</integer>",
		"<string>/usr/local/etc/pentym/a&amp;b.yaml</string>", "<string>/usr/local/var/pentym</string>",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("plist lacks %q:\n%s", want, p)
		}
	}
}

func TestWindowsScript(t *testing.T) {
	s := WindowsScript(spec("windows"))
	for _, want := range []string{
		`New-Service -Name pentym -BinaryPathName '"C:\Program Files\pentym\pentym.exe" agent --config "C:\ProgramData\pentym\config.yaml"'`,
		`-StartupType Automatic`, `sc.exe config pentym obj= "NT SERVICE\pentym"`,
		`sc.exe failure pentym reset= 86400 actions= restart/5000`,
		`icacls 'C:\ProgramData\pentym' /grant "NT SERVICE\pentym:(OI)(CI)RX"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
}

func TestConfig(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		c := kardianosConfig(spec(goos))
		if c.Name != "pentym" || !slices.Equal(c.Arguments, []string{"agent", "--config", spec(goos).ConfigPath}) {
			t.Errorf("%s: %+v", goos, c)
		}
	}
	if c := kardianosConfig(spec("windows")); c.UserName != `NT SERVICE\pentym` || c.Option["OnFailure"] != "restart" || c.Option["StartType"] != "automatic" {
		t.Errorf("windows: %+v", c)
	}
	if got := Files(spec("darwin")); len(got) != 1 || got[0].Path != "/Library/LaunchDaemons/pentym.plist" {
		t.Errorf("darwin files: %+v", got)
	}
}

// fakeSystem records what install does.
type fakeSystem struct {
	elevated bool
	users    map[string]bool
	paths    map[string]bool
	ran      [][]string
	owned    []string
	dsclIDs  string
	// svc, when set, has registered records whether the service was
	// installed when each command ran.
	svc        *fakeSvc
	registered []bool
	// fail is a command that fails.
	fail string
}

func (f *fakeSystem) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.ran = append(f.ran, append([]string{name}, args...))
	if f.svc != nil {
		f.registered = append(f.registered, f.svc.installed)
	}
	if name == f.fail {
		return []byte("No mapping between account names and security IDs was done."), errors.New("exit status 1332")
	}
	if name == "dscl" && slices.Contains(args, "-list") {
		return []byte(f.dsclIDs), nil
	}
	return nil, nil
}
func (f *fakeSystem) Elevated() bool              { return f.elevated }
func (f *fakeSystem) UserExists(name string) bool { return f.users[name] }
func (f *fakeSystem) Exists(path string) bool     { return f.paths[path] }
func (f *fakeSystem) Own(path, user string, mode os.FileMode, _ bool) error {
	f.owned = append(f.owned, path+" "+user+" "+mode.String())
	return nil
}

type fakeSvc struct{ installed, started bool }

func (s *fakeSvc) Install() error   { s.installed = true; return nil }
func (s *fakeSvc) Uninstall() error { s.installed = false; return nil }
func (s *fakeSvc) Start() error     { s.started = true; return nil }
func (s *fakeSvc) Stop() error      { s.started = false; return nil }
func (s *fakeSvc) Status() (service.Status, error) {
	if !s.installed {
		return service.StatusUnknown, service.ErrNotInstalled
	}
	if s.started {
		return service.StatusRunning, nil
	}
	return service.StatusStopped, nil
}

func TestInstallLinux(t *testing.T) {
	sys := &fakeSystem{elevated: true, users: map[string]bool{}, paths: map[string]bool{"/etc/pentym/config.yaml": true, "/usr/sbin/nologin": true,
		"/etc/pentym/agent.key": true}}
	svc := &fakeSvc{}
	sp := spec("linux")
	sp.SecretFiles = []string{"/etc/pentym/agent.key", "/etc/pentym/secrets/missing"}
	m := &Manager{Spec: sp, Sys: sys, svc: svc}
	rep, err := m.Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.UserCreated || !rep.ConfigFound || !svc.installed || rep.Files[0] != "/etc/systemd/system/pentym.service" {
		t.Errorf("report = %+v", rep)
	}
	want := []string{"useradd", "--system", "--user-group", "--no-create-home", "--home-dir", "/var/lib/pentym",
		"--shell", "/usr/sbin/nologin", "--comment", "Pentymento agent", "pentym"}
	if len(sys.ran) != 1 || !slices.Equal(sys.ran[0], want) {
		t.Errorf("ran %v", sys.ran)
	}
	if !slices.Equal(sys.owned, []string{"/etc/pentym/config.yaml pentym -rw-------", "/etc/pentym/agent.key pentym -rw-------"}) {
		t.Errorf("owned %v", sys.owned)
	}
	// Installed again with the user present: no user is created.
	sys.users["pentym"], sys.ran = true, nil
	if rep, err := m.Install(context.Background()); err != nil || rep.UserCreated || len(sys.ran) != 0 {
		t.Errorf("second install: %+v, %v, ran %v", rep, err, sys.ran)
	}
	if m.Status() != "stopped" {
		t.Errorf("status = %s", m.Status())
	}
	if err := m.Start(); err != nil || m.Status() != "running" {
		t.Errorf("start: %v, %s", err, m.Status())
	}
	if err := m.Uninstall(); err != nil || m.Status() != "not installed" {
		t.Errorf("uninstall: %v, %s", err, m.Status())
	}
}

func TestInstallDarwin(t *testing.T) {
	sys := &fakeSystem{elevated: true, users: map[string]bool{}, paths: map[string]bool{},
		dsclIDs: "root 0\n_www 70\n_x 300\n_y 301\n"}
	m := &Manager{Spec: spec("darwin"), Sys: sys, svc: &fakeSvc{}}
	rep, err := m.Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.UserCreated || rep.ConfigFound {
		t.Errorf("report = %+v", rep)
	}
	if got := strings.Join(sys.ran[2], " "); got != "dscl . -create /Groups/_pentym" {
		t.Errorf("third command = %s (all: %v)", got, sys.ran)
	}
	if !slices.ContainsFunc(sys.ran, func(c []string) bool { return strings.Join(c, " ") == "dscl . -create /Users/_pentym UniqueID 302" }) {
		t.Errorf("no user with the first free ID, 302: %v", sys.ran)
	}
	if !slices.Equal(sys.owned, []string{"/usr/local/var/pentym _pentym -rwxr-x---", "/usr/local/var/log/pentym _pentym -rwxr-x---"}) {
		t.Errorf("owned %v", sys.owned)
	}
}

func TestInstallWindows(t *testing.T) {
	dir := t.TempDir()
	svc := &fakeSvc{}
	sys := &fakeSystem{elevated: true, paths: map[string]bool{}, svc: svc}
	s := Spec{OS: "windows", Executable: `C:\pentym.exe`, ConfigPath: dir + `\config.yaml`}
	m := &Manager{Spec: s, Sys: sys, svc: svc}
	if _, err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sys.ran) != 1 || strings.Join(sys.ran[0], " ") != "icacls "+dir+` /grant NT SERVICE\pentym:(OI)(CI)RX` {
		t.Errorf("ran %v", sys.ran)
	}
	// NT SERVICE\pentym exists only once the service does.
	if !slices.Equal(sys.registered, []bool{true}) {
		t.Errorf("icacls ran before the service was registered")
	}
	if !svc.installed {
		t.Errorf("service not registered")
	}
}

// A failed grant removes the service install registered.
func TestInstallWindowsGrantFails(t *testing.T) {
	svc := &fakeSvc{}
	sys := &fakeSystem{elevated: true, paths: map[string]bool{}, svc: svc, fail: "icacls"}
	s := Spec{OS: "windows", Executable: `C:\pentym.exe`, ConfigPath: t.TempDir() + `\config.yaml`}
	m := &Manager{Spec: s, Sys: sys, svc: svc}
	_, err := m.Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), "No mapping") {
		t.Fatalf("err = %v", err)
	}
	if svc.installed {
		t.Errorf("the service is left registered")
	}
}

func TestNeedsElevation(t *testing.T) {
	m := &Manager{Spec: spec("linux"), Sys: &fakeSystem{}, svc: &fakeSvc{}}
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrNotElevated) {
		t.Errorf("install = %v", err)
	}
	for name, fn := range map[string]func() error{"uninstall": m.Uninstall, "start": m.Start, "stop": m.Stop} {
		if err := fn(); !errors.Is(err, ErrNotElevated) {
			t.Errorf("%s = %v", name, err)
		}
	}
}
