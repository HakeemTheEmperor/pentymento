// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// TestVerifyCommand: a quick verify passes and marks the snapshot
// verified, which status shows; after the repository is damaged it fails
// with exit code 7, and status says so.
func TestVerifyCommand(t *testing.T) {
	c := backupEnv(t, "env:K1")
	if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
		t.Fatalf("backup: exit %d\n%s", r.code, r.stderr)
	}
	r := c.runFake("verify", "prod-pg", "--level", "quick")
	if r.code != msg.ExitOK {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	for _, re := range []string{`(?m)^LEVEL +RESULT +TIME +CHECKED$`, `(?m)^L0 +✓ passed .*chunks verified`, `(?m)^L1 +✓ passed .*2 streams, \d+ bytes, reassembled$`} {
		if !regexp.MustCompile(re).MatchString(r.stdout) {
			t.Errorf("stdout lacks %s:\n%s", re, r.stdout)
		}
	}
	if !regexp.MustCompile(`✓ prod-pg: snapshot [0-9a-f]{32} verified \(quick: L0, L1\)`).MatchString(r.stderr) {
		t.Errorf("stderr: %s", r.stderr)
	}
	var rep verifyReport
	r = c.runFake("--json", "verify", "prod-pg", "--level", "quick")
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil || r.code != msg.ExitOK || !rep.Passed || len(rep.Levels) != 2 || rep.RunID == "" {
		t.Fatalf("--json: exit %d, %+v, %v\n%s", r.code, rep, err, r.stdout)
	}
	j := c.journal()
	if last := j[len(j)-1]; last.Operation != "verify" || last.Result != repo.ResultOK {
		t.Errorf("journal: %+v", last)
	}
	r = c.runFake("status")
	if !strings.Contains(r.stdout, "✓ quick · ") {
		t.Errorf("status:\n%s\n%s", r.stdout, r.stderr)
	}

	// Damage every pack.
	err := filepath.WalkDir(filepath.Join(c.repoDir, "data"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) // #nosec G304 G122 -- a file in the test repository
		if err != nil {
			return err
		}
		b[len(b)/2] ^= 0xFF
		return os.WriteFile(p, b, 0o600) // #nosec G703 G122 -- a file in the test repository
	})
	if err != nil {
		t.Fatal(err)
	}
	r = c.runFake("verify", "prod-pg", "--level", "quick")
	if r.code != msg.ExitIntegrity || !strings.Contains(r.stderr, "verify failed at L0") || !strings.Contains(r.stderr, "PTM-7005") ||
		!regexp.MustCompile(`(?m)^L0 +✗ failed`).MatchString(r.stdout) || strings.Contains(r.stdout, "L1") {
		t.Errorf("damaged: exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	r = c.runFake("--json", "verify", "prod-pg", "--level", "quick")
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil || r.code != msg.ExitIntegrity || rep.Passed || len(rep.Levels[0].Problems) == 0 {
		t.Errorf("damaged --json: exit %d, %+v, %v", r.code, rep, err)
	}
	r = c.runFake("status")
	if !strings.Contains(r.stdout, "✗ quick failed at L0") || !strings.Contains(r.stderr, "the last verify (quick, ") {
		t.Errorf("status after a failure:\n%s\n%s", r.stdout, r.stderr)
	}
	var st statusReport
	if err := json.Unmarshal([]byte(c.runFake("--json", "status").stdout), &st); err != nil {
		t.Fatal(err)
	}
	for _, ts := range st.Targets {
		if ts.Name == "prod-pg" && (ts.LastVerify == nil || ts.LastVerify.Passed || ts.LastVerify.Failed != "L0") {
			t.Errorf("status --json last_verify = %+v", ts.LastVerify)
		}
	}
}

func TestVerifyRefusals(t *testing.T) {
	c := backupEnv(t, "env:K1")
	c.runFake("backup", "prod-pg")
	for _, tt := range []struct {
		args []string
		code msg.ExitCode
		want string
	}{
		{[]string{"verify", "prod-pg", "--level", "thorough"}, msg.ExitUsage, `--level "thorough" is not a preset`},
		{[]string{"verify", "prod-pg", "--level", "quick", "--time-limit", "soon"}, msg.ExitUsage, "--time-limit"},
		// Standard needs a side instance, which this machine cannot start.
		{[]string{"verify", "prod-pg"}, msg.ExitFailure, "no instance provider could start postgres"},
		{[]string{"verify", "prod-pg", "--level", "quick", "--snapshot", "0123456789abcdef0123456789abcdef"}, msg.ExitNotFound, "no snapshot 0123456789abcdef0123456789abcdef"},
		{[]string{"verify", "nope", "--level", "quick"}, msg.ExitNotFound, "no target nope"},
	} {
		r := c.runFake(tt.args...)
		if r.code != tt.code || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("%v: exit %d\n%s", tt.args, r.code, r.stderr)
		}
	}
	// Nothing was recorded: a machine that cannot start a side instance
	// proves nothing about the snapshot.
	r, _, err := c.unlock(c.env["K1"], repo.UnlockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := r.TargetID("prod-pg")
	if v, err := r.LastVerify(context.Background(), tid); v != nil || err != nil {
		t.Errorf("recorded %+v, %v", v, err)
	}
	ag := backupEnv(t, "env:KA") // the agent slot cannot read backups
	ag.runFake("backup", "prod-pg")
	if r := ag.runFake("verify", "prod-pg", "--level", "quick"); r.code != msg.ExitAccess {
		t.Errorf("agent slot: exit %d\n%s", r.code, r.stderr)
	}
}
