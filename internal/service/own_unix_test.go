// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build !windows

package service

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"
)

// TestOwnCreatesOpenParents: a directory made for the service user can be
// reached by it, so parents Own creates are not given the directory's
// closed mode. macOS install made /usr/local/var/log 0750 root, and
// launchd could not open the agent's log as _pentym.
func TestOwnCreatesOpenParents(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	dir := filepath.Join(base, "var", "log", "pentym")
	if err := (RealSystem{}).Own(dir, u.Username, 0o750, true); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		filepath.Join(base, "var"):        0o755,
		filepath.Join(base, "var", "log"): 0o755,
		dir:                               0o750,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode %v, want %v", path, got, want)
		}
	}
	// Again, with the directory present.
	if err := (RealSystem{}).Own(dir, u.Username, 0o750, true); err != nil {
		t.Fatal(err)
	}
}
