// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// Message IDs for the replication and restore roles.
const (
	IDRestorePrivilege msg.ID = "PTM-2013"
)

func roleDefaults(o engine.RoleOptions) engine.RoleOptions {
	if o.Database == "" {
		o.Database = "postgres"
	}
	if o.Schema == "" {
		o.Schema = "public"
	}
	if len(o.SystemUsers) == 0 {
		o.SystemUsers = []string{"pentym"}
	}
	return o
}

// RoleScript is the SQL that creates the minimal roles (PRD 8.3, SDD 8.5),
// for psql as a superuser: pentym_backup and pentym_repl with REPLICATION
// and not superuser, pentym_backup reading statistics and settings, and
// pentym_restore able to create tables in one schema and nothing more.
// psql's \password asks for each password, so none is written down; with
// peer authentication there are none.
func (e *Engine) RoleScript(o engine.RoleOptions) (string, error) {
	o = roleDefaults(o)
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("-- pentym's minimal Postgres roles (PRD 8.3). Run them as a superuser with psql:")
	w("--   pentym init --print-sql > pentym-roles.sql")
	w("--   psql -d %s -v ON_ERROR_STOP=1 -f pentym-roles.sql", o.Database)
	switch {
	case o.Peer:
		w("-- The roles log in by peer authentication over the Unix socket, so they have")
		w("-- no password; pentym init prints the pg_hba.conf and pg_ident.conf lines.")
	case o.Passwords == nil:
		w("-- At the end psql asks for each role's password, so none is written here.")
	}
	w("")
	w("-- Base backups: a replication connection, statistics and settings; not a superuser.")
	w("CREATE ROLE %s LOGIN REPLICATION;", engine.BackupRole)
	w("GRANT pg_read_all_settings, pg_read_all_stats TO %s;", engine.BackupRole)
	w("")
	w("-- WAL capture over the replication slot.")
	w("CREATE ROLE %s LOGIN REPLICATION;", engine.ReplicationRole)
	w("")
	w("-- Restores load tables into schema %s of database %s, and nothing more.", o.Schema, o.Database)
	w("CREATE ROLE %s LOGIN;", engine.RestoreRole)
	w("GRANT CONNECT ON DATABASE %s TO %s;", quoteIdent(o.Database), engine.RestoreRole)
	w(`\connect %s`, psqlArg(o.Database))
	w("GRANT USAGE, CREATE ON SCHEMA %s TO %s;", quoteIdent(o.Schema), engine.RestoreRole)
	if o.Peer {
		return b.String(), nil
	}
	w("")
	for _, r := range []string{engine.BackupRole, engine.ReplicationRole, engine.RestoreRole} {
		if pw, ok := o.Passwords[r]; ok {
			w("ALTER ROLE %s PASSWORD %s;", r, quoteLiteral(pw))
		} else {
			w(`\password %s`, r)
		}
	}
	return b.String(), nil
}

// psqlArg quotes an argument of a psql meta-command.
func psqlArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `\'`) + "'"
}

// AccessRules are the pg_hba.conf lines (and, for peer authentication,
// pg_ident.conf lines) that let pentym's roles connect: over the Unix
// socket as the agent's system user on the same host, or with TLS from
// another host.
func (e *Engine) AccessRules(o engine.RoleOptions) (string, error) {
	o = roleDefaults(o)
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	backup := engine.BackupRole + "," + engine.RestoreRole
	repl := engine.BackupRole + "," + engine.ReplicationRole
	if o.Peer {
		w("# pg_hba.conf, above any line these roles would match first; then reload Postgres")
		w("# (SELECT pg_reload_conf()):")
		w("local   all          %-30s peer map=pentym", backup)
		w("local   replication  %-30s peer map=pentym", repl)
		w("")
		w("# pg_ident.conf: the system users that run pentym here may log in as its")
		w("# roles. Add a line for any other user that runs pentym.")
		for _, u := range o.SystemUsers {
			for _, r := range []string{engine.BackupRole, engine.ReplicationRole, engine.RestoreRole} {
				w("pentym  %-10s %s", u, r)
			}
		}
		return b.String(), nil
	}
	if o.AllowFrom == "" {
		return "", errors.New("the access rules need the address pentym connects from")
	}
	n, err := engine.AllowNetwork(o.AllowFrom)
	if err != nil {
		return "", err
	}
	w("# pg_hba.conf, above any line these roles would match first; then reload Postgres")
	w("# (SELECT pg_reload_conf()). hostssl accepts only TLS connections, so set")
	w("# ssl = on in postgresql.conf with a server certificate. Restores connect as")
	w("# pentym_restore from wherever they run: add their address the same way.")
	w("hostssl  all          %-30s %-18s scram-sha-256", backup, n)
	w("hostssl  replication  %-30s %-18s scram-sha-256", repl, n)
	return b.String(), nil
}

// roleAttrs are a role's attributes that matter for least privilege.
type roleAttrs struct {
	super, replication, createRole, createDB, bypassRLS, writeAll bool
}

const roleAttrsSQL = `SELECT r.rolsuper, r.rolreplication, r.rolcreaterole, r.rolcreatedb, r.rolbypassrls,
	EXISTS (SELECT 1 FROM pg_roles w WHERE w.rolname = 'pg_write_all_data' AND pg_has_role(r.oid, w.oid, 'MEMBER'))
	FROM pg_roles r WHERE r.rolname = current_user`

func readRoleAttrs(rows [][]string) (roleAttrs, error) {
	if len(rows) != 1 || len(rows[0]) != 6 {
		return roleAttrs{}, errors.New("the current role is not in pg_roles")
	}
	r := rows[0]
	return roleAttrs{r[0] == "t", r[1] == "t", r[2] == "t", r[3] == "t", r[4] == "t", r[5] == "t"}, nil
}

// excess lists the attributes beyond what a role needs: replication is
// excess unless the role needs it.
func (a roleAttrs) excess(needsReplication bool) []string {
	var out []string
	for _, x := range []struct {
		has  bool
		name string
	}{
		{a.super, "SUPERUSER"}, {a.replication && !needsReplication, "REPLICATION"}, {a.createRole, "CREATEROLE"},
		{a.createDB, "CREATEDB"}, {a.bypassRLS, "BYPASSRLS"}, {a.writeAll, "pg_write_all_data"},
	} {
		if x.has {
			out = append(out, x.name)
		}
	}
	return out
}

// CheckRoles checks the replication and restore roles, when configured
// (SDD 8.5): pentym_repl needs REPLICATION and nothing more;
// pentym_restore needs to create tables in a schema of the target's
// database and nothing more.
func (e *Engine) CheckRoles(ctx context.Context, t engine.Target) ([]engine.RoleCheck, error) {
	var out []engine.RoleCheck
	creds := t.Config.Credentials
	if c := creds.Replication; c.User != "" && c.User != creds.Backup.User {
		rc, err := e.checkRole(ctx, t, "replication", c)
		if err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	if c := creds.Restore; c.User != "" {
		rc, err := e.checkRole(ctx, t, "restore", c)
		if err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, nil
}

func (e *Engine) checkRole(ctx context.Context, t engine.Target, purpose string, cred config.Credential) (engine.RoleCheck, error) {
	rc := engine.RoleCheck{Purpose: purpose, Role: cred.User}
	add := func(level msg.Level, id msg.ID, fact, next string) {
		rc.Findings = append(rc.Findings, engine.Finding{Level: level, ID: id, Fact: fact, Next: next})
	}
	conn, err := e.connectAs(ctx, t, cred, false)
	if err != nil {
		var me *msg.Error
		if errors.As(err, &me) {
			add(msg.LevelFailed, me.Message.ID, me.Message.Fact+": "+me.Message.Cause, me.Message.Next)
			return rc, nil
		}
		return rc, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := query(ctx, conn, roleAttrsSQL)
	if err != nil {
		return rc, fmt.Errorf("read the attributes of %s: %w", cred.User, err)
	}
	a, err := readRoleAttrs(rows)
	if err != nil {
		return rc, err
	}
	switch purpose {
	case "replication":
		if !a.replication && !a.super {
			add(msg.LevelFailed, IDNoReplication, cred.User+" lacks the REPLICATION attribute, which WAL capture needs",
				"ALTER ROLE "+quoteIdent(cred.User)+" REPLICATION;")
		}
		if x := a.excess(true); len(x) > 0 {
			add(msg.LevelWarning, IDTooMuchPrivilege, cred.User+" has "+strings.Join(x, ", ")+", which is more privilege than WAL capture needs; it only needs REPLICATION",
				"use a role with only REPLICATION: pentym init --print-sql prints one")
		}
	case "restore":
		if x := a.excess(false); len(x) > 0 {
			add(msg.LevelWarning, IDTooMuchPrivilege, cred.User+" has "+strings.Join(x, ", ")+", which is more privilege than restores need; they only create tables",
				"use a role that may only create tables in the target schema: pentym init --print-sql prints one")
		}
		schemas, err := query(ctx, conn, `SELECT nspname FROM pg_namespace
			WHERE has_schema_privilege(oid, 'CREATE') AND has_schema_privilege(oid, 'USAGE')
			AND nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema' ORDER BY nspname`)
		if err != nil {
			return rc, fmt.Errorf("read the schemas %s may create tables in: %w", cred.User, err)
		}
		db := t.Config.Database
		if db == "" {
			db = "postgres"
		}
		if len(schemas) == 0 && !a.super {
			add(msg.LevelFailed, IDRestorePrivilege, cred.User+" cannot create tables in any schema of database "+db+", so restores cannot load into production",
				"GRANT USAGE, CREATE ON SCHEMA public TO "+quoteIdent(cred.User)+"; (in database "+db+")")
		}
	}
	return rc, nil
}

// Size is the total size of the cluster's databases, for init's storage
// estimate.
func (e *Engine) Size(ctx context.Context, t engine.Target) (int64, error) {
	conn, err := e.connect(ctx, t, false)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := query(ctx, conn, "SELECT coalesce(sum(pg_database_size(oid)), 0)::bigint FROM pg_database WHERE datallowconn")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(rows[0][0], 10, 64)
}
