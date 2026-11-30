// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"strings"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

func TestRoleScript(t *testing.T) {
	e := &Engine{}
	s, err := e.RoleScript(engine.RoleOptions{Database: "app", Schema: "sales"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"CREATE ROLE pentym_backup LOGIN REPLICATION;\n", "GRANT pg_read_all_settings, pg_read_all_stats TO pentym_backup;\n",
		"CREATE ROLE pentym_repl LOGIN REPLICATION;\n", "CREATE ROLE pentym_restore LOGIN;\n",
		`GRANT CONNECT ON DATABASE "app" TO pentym_restore;` + "\n", `\connect 'app'` + "\n",
		`GRANT USAGE, CREATE ON SCHEMA "sales" TO pentym_restore;` + "\n",
		`\password pentym_backup` + "\n", `\password pentym_repl` + "\n", `\password pentym_restore` + "\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(strings.ToUpper(s), "SUPERUSER") && !strings.Contains(s, "not a superuser") {
		t.Errorf("script grants SUPERUSER:\n%s", s)
	}

	// Peer authentication: no passwords at all.
	s, _ = e.RoleScript(engine.RoleOptions{Peer: true})
	if strings.Contains(s, `\password`) || !strings.Contains(s, `\connect 'postgres'`) || !strings.Contains(s, `SCHEMA "public"`) {
		t.Errorf("peer script:\n%s", s)
	}
	// Given passwords (tests) are written and quoted.
	s, _ = e.RoleScript(engine.RoleOptions{Passwords: map[string]string{"pentym_backup": "it's"}})
	if !strings.Contains(s, "ALTER ROLE pentym_backup PASSWORD 'it''s';") || !strings.Contains(s, `\password pentym_repl`) {
		t.Errorf("passwords:\n%s", s)
	}
	// Names are quoted.
	s, _ = e.RoleScript(engine.RoleOptions{Database: `my "db"`, Schema: "it's"})
	if !strings.Contains(s, `DATABASE "my ""db"""`) || !strings.Contains(s, `\connect 'my "db"'`) || !strings.Contains(s, `SCHEMA "it's"`) {
		t.Errorf("quoting:\n%s", s)
	}
}

func TestAccessRules(t *testing.T) {
	e := &Engine{}
	r, err := e.AccessRules(engine.RoleOptions{AllowFrom: "10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hostssl  all          pentym_backup,pentym_restore", "10.0.0.5/32", "hostssl  replication  pentym_backup,pentym_repl", "scram-sha-256"} {
		if !strings.Contains(r, want) {
			t.Errorf("rules lack %q:\n%s", want, r)
		}
	}
	r, _ = e.AccessRules(engine.RoleOptions{Peer: true, SystemUsers: []string{"_pentym", "root"}})
	for _, want := range []string{"local   all ", "peer map=pentym", "pentym  _pentym    pentym_backup", "pentym  _pentym    pentym_repl", "pentym  root       pentym_restore"} {
		if !strings.Contains(r, want) {
			t.Errorf("peer rules lack %q:\n%s", want, r)
		}
	}
	if _, err := e.AccessRules(engine.RoleOptions{AllowFrom: "db host"}); err == nil {
		t.Error("a bad address passed")
	}
	if _, err := e.AccessRules(engine.RoleOptions{}); err == nil {
		t.Error("rules without an address or peer passed")
	}
}

func TestRoleAttrsExcess(t *testing.T) {
	a := roleAttrs{replication: true, createDB: true, writeAll: true}
	if got := strings.Join(a.excess(true), ","); got != "CREATEDB,pg_write_all_data" {
		t.Errorf("excess(true) = %s", got)
	}
	if got := strings.Join(a.excess(false), ","); got != "REPLICATION,CREATEDB,pg_write_all_data" {
		t.Errorf("excess(false) = %s", got)
	}
}
