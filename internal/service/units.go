// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package service

import (
	"fmt"
	"html"
	"strings"
)

// Name is the service's name on every platform: the systemd unit
// pentym.service, the launchd label pentym, the Windows service pentym.
const Name = "pentym"

// Description describes the service to the service manager.
const Description = "Pentymento agent: continuous backups of PostgreSQL and MongoDB"

// displayName is the Windows service's display name.
const displayName = "Pentymento agent"

// StopTimeout is how long the service manager waits for a graceful stop
// before killing the agent (SDD 9.7): the agent itself finishes within
// 30 seconds.
const StopTimeout = 45

// Platform paths and accounts (PRD 7.14, SDD 9.7).
const (
	linuxUser    = "pentym"
	darwinUser   = "_pentym"
	windowsUser  = `NT SERVICE\pentym`
	unitPath     = "/etc/systemd/system/pentym.service"
	plistPath    = "/Library/LaunchDaemons/pentym.plist"
	darwinHome   = "/usr/local/var/pentym"
	darwinLogDir = "/usr/local/var/log/pentym"
)

// Spec is what the service runs: the pentym executable with a config
// file, on an operating system.
type Spec struct {
	// OS is linux, darwin or windows.
	OS         string
	Executable string
	ConfigPath string
	// SecretFiles are the files the config's file: references name, such
	// as the agent key's: install lets the service's account read them.
	SecretFiles []string
}

// User is the account the service runs as.
func (s Spec) User() string {
	switch s.OS {
	case "darwin":
		return darwinUser
	case "windows":
		return windowsUser
	}
	return linuxUser
}

// Args are the agent's arguments.
func (s Spec) Args() []string { return []string{"agent", "--config", s.ConfigPath} }

// File is a service file, as --print shows it.
type File struct {
	// Path is where install writes it; empty for a script to run by hand.
	Path    string
	Content string
}

// Files returns what installing the service writes, for --print: the
// systemd unit, the launchd plist, or on Windows a PowerShell script
// doing what install does.
func Files(s Spec) []File {
	switch s.OS {
	case "darwin":
		return []File{{Path: plistPath, Content: LaunchdPlist(s)}}
	case "windows":
		return []File{{Content: WindowsScript(s)}}
	}
	return []File{{Path: unitPath, Content: SystemdUnit(s)}}
}

// SystemdUnit is the systemd unit (SDD 9.7): restart on failure, 45 s to
// stop, the pentym user, a cache directory for work_dir and a runtime
// directory for the control socket.
func SystemdUnit(s Spec) string {
	var exec []string
	for _, a := range append([]string{s.Executable}, s.Args()...) {
		exec = append(exec, systemdQuote(a))
	}
	return fmt.Sprintf(`[Unit]
Description=%s
Documentation=https://pentymento.dev/docs
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
ExecStart=%s
Restart=on-failure
RestartSec=5
KillSignal=SIGTERM
TimeoutStopSec=%d
# work_dir defaults to <cache>/pentym/work: /var/cache/pentym/work.
CacheDirectory=pentym
Environment=XDG_CACHE_HOME=/var/cache
# For agent.socket: /run/pentym/agent.sock.
RuntimeDirectory=pentym
NoNewPrivileges=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
`, Description, linuxUser, linuxUser, strings.Join(exec, " "), StopTimeout)
}

// systemdQuote quotes an ExecStart word when it needs it.
func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%;") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`)
	return `"` + r.Replace(s) + `"`
}

// LaunchdPlist is the launchd daemon (SDD 9.7): kept alive, run as
// _pentym, 45 s to stop, its home for work_dir, and stdout and stderr in
// /usr/local/var/log/pentym.
func LaunchdPlist(s Spec) string {
	var args strings.Builder
	for _, a := range append([]string{s.Executable}, s.Args()...) {
		fmt.Fprintf(&args, "\n\t\t<string>%s</string>", html.EscapeString(a))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>%s
	</array>
	<key>UserName</key>
	<string>%s</string>
	<key>GroupName</key>
	<string>%s</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>HOME</key>
		<string>%s</string>
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ExitTimeOut</key>
	<integer>%d</integer>
	<key>StandardOutPath</key>
	<string>%s/agent.log</string>
	<key>StandardErrorPath</key>
	<string>%s/agent.log</string>
</dict>
</plist>
`, Name, args.String(), darwinUser, darwinUser, darwinHome, StopTimeout, darwinLogDir, darwinLogDir)
}

// WindowsScript is a PowerShell script doing what install does on
// Windows (SDD 9.7): an automatically started service, restarted on
// failure, running as the virtual account NT SERVICE\pentym, which may
// read the config directory.
func WindowsScript(s Spec) string {
	bin := `"` + s.Executable + `" ` + strings.Join([]string{"agent", "--config", `"` + s.ConfigPath + `"`}, " ")
	ps := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }
	return fmt.Sprintf(`# Run in an elevated PowerShell.
New-Service -Name %s -BinaryPathName %s -DisplayName %s -Description %s -StartupType Automatic
sc.exe config %s obj= "%s"
sc.exe failure %s reset= 86400 actions= restart/5000/restart/5000/restart/5000
New-Item -ItemType Directory -Force %s | Out-Null
icacls %s /grant "%s:(OI)(CI)RX"
Start-Service %s
`, Name, ps(bin), ps(displayName), ps(Description), Name, windowsUser, Name,
		ps(configDir(s)), ps(configDir(s)), windowsUser, Name)
}

// configDir is the directory holding the config file.
func configDir(s Spec) string {
	i := strings.LastIndexAny(s.ConfigPath, `/\`)
	if i <= 0 {
		return s.ConfigPath
	}
	return s.ConfigPath[:i]
}
