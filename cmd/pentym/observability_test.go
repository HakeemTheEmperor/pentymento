// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/control"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

func TestHistory(t *testing.T) {
	c := backupEnv(t, "env:K1")
	for range 2 {
		if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
			t.Fatalf("backup: %d %s", r.code, r.stderr)
		}
	}
	r := c.pentym("history", "prod-pg")
	if r.code != msg.ExitOK || strings.Count(r.stdout, "backup") != 2 || !strings.Contains(r.stdout, "✓ ok") ||
		!strings.Contains(r.stdout, "TIME") {
		t.Fatalf("history: %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	var rep historyReport
	r = c.pentym("--json", "history", "prod-pg", "--since", "1h")
	if r.code != msg.ExitOK || json.Unmarshal([]byte(r.stdout), &rep) != nil || len(rep.Entries) != 2 || rep.Entries[0].Operation != "backup" {
		t.Fatalf("--json: %d %s", r.code, r.stdout)
	}
	// prod-mg has no operations of its own.
	if r := c.pentym("history", "prod-mg"); r.code != msg.ExitOK || !strings.Contains(r.stderr, "no operations in the last 30d 0h") {
		t.Errorf("an idle target: %d %s", r.code, r.stderr)
	}
	if r := c.pentym("history", "nope"); r.code != msg.ExitNotFound {
		t.Errorf("an unknown target: %d %s", r.code, r.stderr)
	}
	if r := c.pentym("history", "prod-pg", "--since", "soon"); r.code != msg.ExitUsage {
		t.Errorf("a bad --since: %d %s", r.code, r.stderr)
	}

	// Months that prune summarised show as totals.
	ctx := context.Background()
	repoh, _, err := c.unlock(c.env["K1"], repo.UnlockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := repoh.TargetID("prod-pg")
	old := time.Now().AddDate(0, -14, 0)
	repoh.Now = func() time.Time { return old }
	for _, fail := range []bool{false, true} {
		var ferr error
		if fail {
			ferr = errors.New("refused")
		}
		if err := repoh.BeginOperation(repo.Identity{User: "u", Host: "h"}, "backup", tid, "", secrets.Ref{}).Finish(ctx, repo.ResultOK, ferr); err != nil {
			t.Fatal(err)
		}
	}
	months, err := repoh.PlanJournalSummaries(ctx, time.Now().AddDate(-1, 0, 0))
	if err != nil || len(months) != 1 {
		t.Fatalf("plan: %v %v", months, err)
	}
	if err := repoh.SummariseJournal(ctx, months); err != nil {
		t.Fatal(err)
	}
	r = c.pentym("history", "prod-pg", "--since", "500d")
	if r.code != msg.ExitOK || !strings.Contains(r.stderr, old.UTC().Format("2006-01")+" (summarised): backup failed ×1, backup ok ×1") {
		t.Errorf("summarised month: %d\n%s", r.code, r.stderr)
	}
}

// TestDebugBundle: the archive holds what support needs, and no secret,
// even one that slipped into the log file.
func TestDebugBundle(t *testing.T) {
	c := backupEnv(t, "env:K1")
	const pgPassword, hookToken = "pg-s3cret-value-77", "hook-s3cret-token-88"
	c.env["PG_PW"] = pgPassword
	c.env["HOOK"] = "https://hooks.example.com/" + hookToken
	logFile := filepath.Join(t.TempDir(), "logs", "agent.log")
	if err := os.MkdirAll(filepath.Dir(logFile), 0o700); err != nil {
		t.Fatal(err)
	}
	leak := `{"level":"ERROR","msg":"connect failed","dsn":"postgres://pentym_backup:` + pgPassword + `@db1/app"}` + "\n"
	if err := os.WriteFile(logFile, []byte(`{"level":"INFO","msg":"agent started"}`+"\n"+leak), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := os.ReadFile(c.config)
	cfg = []byte(strings.Replace(string(cfg), "        user: pentym_backup\n", "        user: pentym_backup\n        password: env:PG_PW\n", 1))
	// Its own work_dir: notifications keep state there.
	cfg = append(cfg, []byte("work_dir: '"+filepath.Join(t.TempDir(), "work")+"'\nlog:\n  file: '"+logFile+"'\n"+
		"notify:\n  channels:\n    hook:\n      type: slack\n      url: env:HOOK\n")...)
	if err := os.WriteFile(c.config, cfg, 0o600); err != nil { // #nosec G703 -- the test's own config
		t.Fatal(err)
	}
	if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
		t.Fatalf("backup: %d %s", r.code, r.stderr)
	}
	out := filepath.Join(t.TempDir(), "bundle.zip")
	r := c.pentym("--json", "debug", "bundle", "--output", out)
	if r.code != msg.ExitOK {
		t.Fatalf("bundle: %d %s %s", r.code, r.stdout, r.stderr)
	}
	z, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = z.Close() }()
	contents := map[string]string{}
	for _, f := range z.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		contents[f.Name] = string(b)
	}
	for _, name := range []string{"version.json", "config.yaml", "doctor.json", "agent.log", "journal.json", "README.txt"} {
		if _, ok := contents[name]; !ok {
			t.Errorf("the bundle has no %s (it has %v)", name, keys(contents))
		}
	}
	if !strings.Contains(contents["README.txt"], "agent-status.json: left out: no agent answered") {
		t.Errorf("README:\n%s", contents["README.txt"])
	}
	if !strings.Contains(contents["config.yaml"], "prod-pg") || !strings.Contains(contents["journal.json"], `"operation": "backup"`) ||
		!strings.Contains(contents["agent.log"], "agent started") {
		t.Errorf("contents:\n%v", contents)
	}
	passphrase := c.env["K1"]
	for name, body := range contents {
		for _, secret := range []string{pgPassword, hookToken, passphrase} {
			if strings.Contains(body, secret) {
				t.Errorf("%s holds a secret", name)
			}
		}
	}
	// It never overwrites a file.
	if r := c.pentym("debug", "bundle", "--output", out); r.code == msg.ExitOK {
		t.Error("an existing archive was overwritten")
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// metricLine returns the value of the first sample whose line starts with
// prefix (a name, and labels in exposition order), or false.
func metricLine(text, prefix string) (string, bool) {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			f := strings.Fields(l)
			return f[len(f)-1], true
		}
	}
	return "", false
}

// TestAgentMetrics (Build Order C30): a running agent exports the metrics
// of PRD 7.13 with real values: storage requests, the repository's bytes,
// the PITR window, the lease, the upload queue and the backup's job
// metrics.
func TestAgentMetrics(t *testing.T) {
	c := agentEnv(t, "env:KA")
	runningAgent(t, c)
	if r := c.runFake("backup", "prod-pg", "--now"); r.code != msg.ExitOK {
		t.Fatalf("backup --now: %d %s", r.code, r.stderr)
	}
	cfg, err := config.Load(c.config, nil)
	if err != nil {
		t.Fatal(err)
	}
	sock, _ := cfg.AgentSocket()
	want := []string{
		`pentym_backend_request_duration_seconds_count{op="put"}`,
		`pentym_backend_request_duration_seconds_count{op="list"}`,
		`pentym_repo_bytes{kind="metadata"}`,
		`pentym_pitr_window_seconds{target="prod-pg"}`,
		`pentym_lease_held{target="prod-pg"} 1`,
		`pentym_upload_queue_depth`,
		`pentym_job_duration_seconds_count{job="backup"} 1`,
		`pentym_last_success_timestamp_seconds{job="backup",target="prod-pg"}`,
		`pentym_dedup_ratio`,
	}
	var text string
	deadline := time.Now().Add(15 * time.Second)
	for {
		text, err = control.NewClient(sock).Metrics(context.Background())
		missing := []string{}
		for _, w := range want {
			if _, ok := metricLine(text, w); !ok {
				missing = append(missing, w)
			}
		}
		if err == nil && len(missing) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metrics missing %v (err %v):\n%s", missing, err, text)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if v, _ := metricLine(text, `pentym_repo_bytes{kind="metadata"}`); v == "0" {
		t.Error("the repository's metadata bytes are 0")
	}
	if v, _ := metricLine(text, `pentym_backend_request_duration_seconds_count{op="put"}`); v == "0" {
		t.Error("no storage puts were timed")
	}
}

// TestAgentLogFile: with log.file set, the agent's log also goes to the
// file, as JSON lines carrying the base fields.
func TestAgentLogFile(t *testing.T) {
	c := agentEnv(t, "env:KA")
	logFile := filepath.Join(t.TempDir(), "logs", "agent.log")
	cfg, _ := os.ReadFile(c.config)
	if err := os.WriteFile(c.config, append(cfg, []byte("log:\n  file: '"+logFile+"'\n")...), 0o600); err != nil { // #nosec G703 -- the test's own config
		t.Fatal(err)
	}
	runningAgent(t, c)
	b, err := os.ReadFile(logFile) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	var first map[string]any
	line, _, _ := strings.Cut(string(b), "\n")
	if json.Unmarshal([]byte(line), &first) != nil || first["component"] == nil || first["run_id"] == nil {
		t.Errorf("first line is not a JSON log line with the base fields: %q", line)
	}
	if !strings.Contains(string(b), `"msg":"agent started"`) {
		t.Errorf("log file:\n%s", b)
	}
}
