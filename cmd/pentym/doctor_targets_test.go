// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// TestDoctorTLS: doctor flags each kind of connection to a remote server
// by how much TLS protects it (PRD 4.3).
func TestDoctorTLS(t *testing.T) {
	for _, tt := range []struct {
		target config.Target
		status string
	}{
		{config.Target{Engine: "postgres", Host: "/var/run/postgresql"}, "ok"},
		{config.Target{Engine: "postgres", Host: "db.internal"}, "failed"},
		{config.Target{Engine: "postgres", Host: "db.internal", SSLMode: "require"}, "warning"},
		{config.Target{Engine: "postgres", Host: "db.internal", SSLMode: "verify-full"}, "ok"},
		{config.Target{Engine: "mongodb", URI: "mongodb://db1:27017/?replicaSet=rs0"}, "failed"},
		{config.Target{Engine: "mongodb", URI: "mongodb://db1:27017/?tls=true&tlsAllowInvalidCertificates=true"}, "warning"},
		{config.Target{Engine: "mongodb", URI: "mongodb://db1:27017/?tls=true"}, "ok"},
		{config.Target{Engine: "mongodb", URI: "mongodb://localhost:27017"}, "ok"},
	} {
		c := doctorTLS("t", tt.target)
		if c.Status != tt.status || c.Result == "" || (c.Status != "ok") != (c.Next != "") {
			t.Errorf("%+v: %+v", tt.target, c)
		}
	}
}

func TestDoctorVersions(t *testing.T) {
	v := func(major, minor int) toolrun.Version { return toolrun.Version{Major: major, Minor: minor} }
	env := doctorEnv{
		tools:   map[string]toolrun.Version{"pg_dump": v(17, 4), "pg_restore": v(16, 8)},
		servers: map[string][]instance.Found{"postgres": {{Dir: "/usr/lib/postgresql/16/bin", Version: v(16, 8)}}, "mongodb": {{Dir: "/opt/mongo/bin", Version: v(8, 0)}}},
	}
	c := doctorVersions("pg", "postgres", "16.8", env)
	if c.Status != "ok" || !strings.Contains(c.Result, "pg_dump 17.4; pg_restore 16.8; side instances: local 16 in /usr/lib/postgresql/16/bin") {
		t.Errorf("16: %+v", c)
	}
	c = doctorVersions("pg", "postgres", "17.2", env)
	if c.Status != "failed" || !strings.Contains(c.Result, "pg_restore 16.8 is older than the server") || !strings.Contains(c.Next, "Postgres 17 client tools") {
		t.Errorf("17: %+v", c)
	}
	env.tools["pg_restore"] = v(17, 4)
	c = doctorVersions("pg", "postgres", "17.2", env)
	if c.Status != "warning" || !strings.Contains(c.Result, "no side instance of postgres 17") {
		t.Errorf("17 without a side instance: %+v", c)
	}
	env.docker = true
	if c = doctorVersions("pg", "postgres", "17.2", env); c.Status != "ok" || !strings.HasSuffix(c.Result, "side instances: docker") {
		t.Errorf("17 with docker: %+v", c)
	}
	env.docker = false
	if c = doctorVersions("mg", "mongodb", "8.0.4", env); c.Status != "ok" || !strings.Contains(c.Result, "local 8.0") {
		t.Errorf("mongodb 8.0: %+v", c)
	}
	if c = doctorVersions("mg", "mongodb", "7.0.12", env); c.Status != "warning" {
		t.Errorf("mongodb 7.0: %+v", c)
	}
}

func TestDoctorSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	text := "allow_plaintext_secrets: true\ntargets:\n  db:\n    engine: postgres\n    credentials:\n      backup:\n        user: u\n        password: hunter2\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := doctorSecrets(cfg)
	if c.Status != "warning" || !strings.Contains(c.Result, "1 secret written in the config in plaintext: targets.db.credentials.backup.password") ||
		strings.Contains(c.Result, "hunter2") {
		t.Errorf("secrets = %+v", c)
	}
}

// roleFake checks roles as told.
type roleFake struct {
	cliFakeEngine
	checks []engine.RoleCheck
}

func (f roleFake) CheckRoles(context.Context, engine.Target) ([]engine.RoleCheck, error) {
	return f.checks, nil
}

func TestDoctorRoles(t *testing.T) {
	tg := config.Target{Engine: "postgres"}
	cs := doctorRoles(context.Background(), roleFake{checks: []engine.RoleCheck{
		{Purpose: "replication", Role: "pentym_repl", Findings: []engine.Finding{
			{Level: msg.LevelWarning, Fact: "pentym_repl has SUPERUSER", Next: "use a role with only REPLICATION"},
		}},
		{Purpose: "restore", Role: "pentym_restore", Findings: []engine.Finding{
			{Level: msg.LevelWarning, Fact: "too much", Next: "w"},
			{Level: msg.LevelFailed, Fact: "cannot create tables", Next: "GRANT"},
		}},
	}}, "db", tg)
	if len(cs) != 2 || cs[0].Check != "replication role db" || cs[0].Status != "warning" || cs[0].Next != "use a role with only REPLICATION" {
		t.Errorf("replication = %+v", cs)
	}
	if cs[1].Status != "failed" || cs[1].Result != "too much; cannot create tables" || cs[1].Next != "GRANT" {
		t.Errorf("restore = %+v", cs[1])
	}
	// No restore role configured: said, not failed.
	cs = doctorRoles(context.Background(), roleFake{}, "db", tg)
	if len(cs) != 1 || cs[0].Check != "restore role db" || cs[0].Status != "ok" || !strings.Contains(cs[0].Result, "--print-sql") {
		t.Errorf("no restore role = %+v", cs)
	}
	// Engines that cannot check roles get no role checks.
	if cs := doctorRoles(context.Background(), cliFakeEngine{}, "db", tg); cs != nil {
		t.Errorf("without RoleChecker = %+v", cs)
	}
}
