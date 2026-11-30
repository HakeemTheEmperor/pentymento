// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// TestAgentInstallPrint: --print shows this platform's service files,
// with this executable and the config pentym would read, and changes
// nothing.
func TestAgentInstallPrint(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	r := pentym(t, "--config", cfg, "agent", "install", "--print")
	if r.code != msg.ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	want := map[string][]string{
		"linux":   {"# /etc/systemd/system/pentym.service\n", "User=pentym", "TimeoutStopSec=45"},
		"darwin":  {"# /Library/LaunchDaemons/pentym.plist\n", "<string>_pentym</string>"},
		"windows": {"New-Service -Name pentym", `NT SERVICE\pentym`},
	}[runtime.GOOS]
	for _, w := range append(want, cfg) {
		if !strings.Contains(r.stdout, w) {
			t.Errorf("--print lacks %q:\n%s", w, r.stdout)
		}
	}
	var doc struct {
		Files []struct{ Path, Content string }
	}
	r = pentym(t, "--json", "--config", cfg, "agent", "install", "--print")
	if r.code != msg.ExitOK || json.Unmarshal([]byte(r.stdout), &doc) != nil || len(doc.Files) != 1 || doc.Files[0].Content == "" {
		t.Errorf("--json: %d %s", r.code, r.stdout)
	}
}

// TestServiceCommandsNotFromTests: under go test, the commands that change
// the system's services refuse, so a test walking every command cannot
// install or stop a real service.
func TestServiceCommandsNotFromTests(t *testing.T) {
	for _, verb := range []string{"install", "uninstall", "start", "stop"} {
		r := pentym(t, "--config", filepath.Join(t.TempDir(), "c.yaml"), "agent", verb)
		if r.code != msg.ExitFailure || !strings.Contains(r.stderr, "not changed from tests") {
			t.Errorf("%s: %d %s", verb, r.code, r.stderr)
		}
	}
}
