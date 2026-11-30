// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// TestInitPrintRoles: --print-sql and --print-mongo print the minimal
// roles without a config or a repository, with the access rules of the
// setup as comments.
func TestInitPrintRoles(t *testing.T) {
	c := newCLIEnv(t, "")
	c.config = filepath.Join(t.TempDir(), "none.yaml") // no config at all

	r := c.pentym("init", "--print-sql", "--database", "app")
	if r.code != msg.ExitOK || !strings.Contains(r.stdout, "CREATE ROLE pentym_backup LOGIN REPLICATION;\n") ||
		!strings.Contains(r.stdout, `GRANT USAGE, CREATE ON SCHEMA "public" TO pentym_restore;`) ||
		!strings.Contains(r.stdout, `\password pentym_restore`) || strings.Contains(r.stdout, "Access rules") {
		t.Errorf("--print-sql: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	r = c.pentym("init", "--print-sql", "--setup", "same-host")
	if r.code != msg.ExitOK || strings.Contains(r.stdout, `\password`) || !strings.Contains(r.stdout, "-- local   all ") ||
		!strings.Contains(r.stdout, "peer map=pentym") {
		t.Errorf("--print-sql --setup same-host: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	r = c.pentym("init", "--print-sql", "--setup", "separate-host", "--allow-from", "10.0.0.5")
	if r.code != msg.ExitOK || !strings.Contains(r.stdout, "-- hostssl  replication  pentym_backup,pentym_repl") || !strings.Contains(r.stdout, "10.0.0.5/32") {
		t.Errorf("--print-sql --setup separate-host: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	r = c.pentym("init", "--print-mongo", "--setup", "separate-host", "--allow-from", "10.0.0.0/24")
	if r.code != msg.ExitOK || !strings.Contains(r.stdout, `authenticationRestrictions: [{clientSource: ["10.0.0.0/24"]}]`) ||
		!strings.Contains(r.stdout, "//     mode: requireTLS") || !strings.Contains(r.stdout, "passwordPrompt()") {
		t.Errorf("--print-mongo: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	r = c.pentym("--json", "init", "--print-mongo")
	var doc struct{ Engine, Script string }
	if r.code != msg.ExitOK || json.Unmarshal([]byte(r.stdout), &doc) != nil || doc.Engine != "mongodb" || !strings.Contains(doc.Script, "createUser") {
		t.Errorf("--json --print-mongo: exit %d\n%s", r.code, r.stdout)
	}
}

// wizardEnv is a cliEnv with no config yet, whose config path is in a
// directory init creates.
func wizardEnv(t *testing.T) *cliEnv {
	t.Helper()
	c := newCLIEnv(t, "")
	dir := t.TempDir()
	c.config = filepath.Join(dir, "etc", "config.yaml")
	c.repoDir = filepath.Join(dir, "repo")
	c.engines = fakeEngines
	return c
}

// passphrases answers init's passphrase prompts; test values.
const passphrases = "uno-secret\nuno-secret\ndos-secret\ndos-secret\nagent-secret\nagent-secret\n" // #nosec G101 -- test passphrases

// TestInitWizardSameHost (Build Order C32): with no config, init asks the
// setup questions, writes a config for pentym on the database host and
// creates the repository; the agent can then unlock it with the saved key.
func TestInitWizardSameHost(t *testing.T) {
	c := wizardEnv(t)
	// Setup 1 (same host), the repository, Postgres, the default name, the
	// database, seconds to minutes, save the agent key.
	answers := "1\n" + c.repoDir + "\n1\n\napp\n1\n1\n"
	r := c.run(answers+passphrases, true, "init")
	if r.code != msg.ExitOK {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	cfg, err := config.Load(c.config, nil)
	if err != nil {
		t.Fatalf("the written config: %v", err)
	}
	tg, ok := cfg.Targets["main-pg"]
	if !ok || tg.Engine != "postgres" || tg.Database != "app" || tg.MaxRate != "50MB/s" || tg.Schedule.Backup != "daily 02:00" ||
		tg.Credentials.Backup.User != "pentym_backup" || !tg.Credentials.Backup.Password.IsZero() || tg.Credentials.Restore.User != "pentym_restore" {
		t.Errorf("target = %+v", tg)
	}
	if !tg.Transport().Local || cfg.Repository.Path != c.repoDir {
		t.Errorf("host %q, repository %q", tg.Host, cfg.Repository.Path)
	}
	keyFile := filepath.Join(filepath.Dir(c.config), "agent.key")
	if cfg.Repository.Key.String() != "file:"+keyFile {
		t.Errorf("repository.key = %s", cfg.Repository.Key)
	}
	if b, err := os.ReadFile(keyFile); err != nil || string(b) != "agent-secret\n" { // #nosec G304 -- the test's file
		t.Errorf("agent.key = %q, %v", b, err)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{c.config, keyFile} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v, %v", p, fi.Mode(), err)
			}
		}
	}
	for _, want := range []string{
		"Setup: pentym runs on the database host (all on one host); backups by the agent, continuously.",
		"main-pg: storage needed: about 1.3 × the database's size, plus 7 days of WAL",
		"pentym init --print-sql --setup same-host",
		"agent install",
		"backup main-pg, for a first snapshot now",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	if !strings.Contains(r.stderr, "wrote the config "+c.config) || strings.Contains(r.stdout+r.stderr, "-secret") {
		t.Errorf("stderr:\n%s", r.stderr)
	}
	// The agent slot's saved passphrase unlocks the repository, and a
	// backup needs nothing else.
	if r := c.run("", false, "--json", "backup", "main-pg"); r.code != msg.ExitOK {
		t.Errorf("backup with the saved key: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	// A second init never replaces the config.
	before, _ := os.ReadFile(c.config)
	r = c.run(passphrases, true, "init")
	after, _ := os.ReadFile(c.config)
	if r.code == msg.ExitOK || string(before) != string(after) {
		t.Errorf("second init: exit %d, config changed %v", r.code, string(before) != string(after))
	}
}

// TestInitWizardSeparateHost: a MongoDB replica set on another host,
// with a day of acceptable loss: TLS in the uri, passwords as file
// references, no agent schedule, and cron as the next step.
func TestInitWizardSeparateHost(t *testing.T) {
	c := wizardEnv(t)
	// Setup 2, the repository, MongoDB, the default name, the members, the
	// default replica set, up to a day, do not save the key.
	answers := "2\n" + c.repoDir + "\n2\n\ndb1:27017,db2:27017\n\n2\n2\n"
	r := c.run(answers+passphrases, true, "init")
	if r.code != msg.ExitOK {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	cfg, err := config.Load(c.config, nil)
	if err != nil {
		t.Fatal(err)
	}
	tg := cfg.Targets["main-mg"]
	secrets := filepath.Join(filepath.Dir(c.config), "secrets")
	if tg.URI != "mongodb://db1:27017,db2:27017/?tls=true&replicaSet=rs0" || !tg.Transport().Verified || tg.MaxRate != "" || tg.Schedule.Backup != "" ||
		tg.Credentials.Backup.Password.String() != "file:"+filepath.Join(secrets, "pentym_backup") || tg.Credentials.Replication.User != "" {
		t.Errorf("target = %+v", tg)
	}
	if !cfg.Repository.Key.IsZero() {
		t.Errorf("repository.key = %s", cfg.Repository.Key)
	}
	want := "in crontab -e: 0 2 * * * pentym --config " + c.config + " backup main-mg"
	if runtime.GOOS == "windows" {
		want = `schtasks /Create /SC DAILY /ST 02:00 /TN "pentym backup main-mg"`
	}
	for _, w := range []string{"backups by a daily backup from cron", want, "pentym init --print-mongo --setup separate-host"} {
		if !strings.Contains(r.stdout, w) {
			t.Errorf("stdout lacks %q:\n%s", w, r.stdout)
		}
	}
}

// TestInitAdvice: with an existing config, --setup and --data-loss give
// the advice without questions, in --json too.
func TestInitAdvice(t *testing.T) {
	c := newCLIEnv(t, "")
	c.engines = fakeEngines
	cfg, _ := os.ReadFile(c.config)
	cfg = append(cfg, []byte("targets:\n  prod-pg:\n    engine: postgres\n    host: db.internal\n")...)
	if err := os.WriteFile(c.config, cfg, 0o600); err != nil { // #nosec G703 -- the test's own config
		t.Fatal(err)
	}
	r := c.pentym("--json", "init", "--key", "env:K1", "--key", "env:K2", "--agent-key", "env:KA",
		"--setup", "separate-host", "--data-loss", "minutes", "--allow-from", "10.0.0.5")
	var doc initResult
	if r.code != msg.ExitOK || json.Unmarshal([]byte(r.stdout), &doc) != nil || doc.Setup == nil {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	s := doc.Setup
	if s.Setup != "separate-host" || s.Mode != "agent" || len(s.Targets) != 1 || doc.Config != "" {
		t.Fatalf("setup = %+v", s)
	}
	notes := strings.Join(s.Targets[0].Notes, "\n")
	if !strings.Contains(notes, "require TLS and verify the server (sslmode: verify-full)") || !strings.Contains(notes, "schedule.backup: daily 02:00") {
		t.Errorf("notes = %s", notes)
	}
	if s.Roles[0] != "pentym init --print-sql --setup separate-host --allow-from 10.0.0.5" {
		t.Errorf("roles = %v", s.Roles)
	}
	// Without the flags and a terminal, no advice.
	c2 := newCLIEnv(t, "")
	r = c2.pentym("--json", "init", "--key", "env:K1", "--key", "env:K2", "--agent-key", "env:KA")
	var plain initResult
	if json.Unmarshal([]byte(r.stdout), &plain) != nil || plain.Setup != nil {
		t.Errorf("advice without flags: %s", r.stdout)
	}
}

// TestWizardRenderS3: a config for a bucket loads, with the default
// credential chain.
func TestWizardRenderS3(t *testing.T) {
	w := &wizard{setup: setupKubernetes, loss: lossMinutes, s3: config.S3{Bucket: "backups", Prefix: "pentym", Region: "auto", Endpoint: "https://x.r2.cloudflarestorage.com"},
		engine: "postgres", name: "db", host: "postgres.prod.svc", database: "app", keyRef: "env:PENTYM_AGENT_KEY"}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(w.render(time.Now())), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, w.render(time.Now()))
	}
	tg := cfg.Targets["db"]
	if cfg.Repository.Location() == "" || cfg.Repository.S3.Endpoint != w.s3.Endpoint || tg.SSLMode != "verify-full" ||
		tg.Credentials.Backup.Password.String() != "env:PENTYM_BACKUP_PASSWORD" || tg.Credentials.Replication.Password.String() != "env:PENTYM_REPL_PASSWORD" {
		t.Errorf("config = %+v %+v", cfg.Repository, tg)
	}
}
