// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package ops

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/mongodb"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

func roleFindingIDs(checks []engine.RoleCheck, purpose string) []msg.ID {
	var ids []msg.ID
	for _, c := range checks {
		if c.Purpose == purpose {
			for _, f := range c.Findings {
				ids = append(ids, f.ID)
			}
		}
	}
	return ids
}

func findingIDs(r *engine.CheckResult) []msg.ID {
	var ids []msg.ID
	for _, f := range r.Findings {
		ids = append(ids, f.ID)
	}
	return ids
}

func credential(user, env string) config.Credential {
	r, _ := secrets.ParseRef("env:" + env)
	return config.Credential{User: user, Password: r}
}

// TestPostgresRoles (Build Order C32): the generated roles pass doctor's
// checks with nothing missing and nothing extra, and each kind of
// misconfiguration is flagged. pgServer creates the roles; the other
// tests using it show they suffice for backups, capture and restores.
func TestPostgresRoles(t *testing.T) {
	for _, version := range dbtest.PostgresVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			target, eng, dsn, _ := pgServer(t, version)
			cfg, err := pgconn.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			target.Config.Database = cfg.Database

			if r, err := eng.Check(ctx, target); err != nil || len(r.Findings) != 0 {
				t.Errorf("generated backup role: %+v, %v", r, err)
			}
			checks, err := eng.CheckRoles(ctx, target)
			if err != nil || len(checks) != 2 || len(checks[0].Findings)+len(checks[1].Findings) != 0 {
				t.Errorf("generated replication and restore roles: %+v, %v", checks, err)
			}
			if n, err := eng.Size(ctx, target); err != nil || n < 50<<20 {
				t.Errorf("size = %d, %v", n, err)
			}

			// Misconfigurations.
			pgSQL(t, dsn, "CREATE ROLE norepl LOGIN PASSWORD 'x-pw'")
			pgSQL(t, dsn, "CREATE ROLE nocreate LOGIN PASSWORD 'x-pw'")
			pgSQL(t, dsn, "CREATE ROLE super LOGIN SUPERUSER PASSWORD 'x-pw'")
			pgSQL(t, dsn, "CREATE ROLE wide LOGIN REPLICATION CREATEDB PASSWORD 'x-pw'")
			pgSQL(t, dsn, "GRANT pg_write_all_data TO wide")
			eng.Resolver = secrets.Resolver{Getenv: func(k string) string {
				if k == "X_PW" {
					return "x-pw"
				}
				return pgPasswords[k]
			}}
			bad := target
			bad.Config.Credentials.Backup = credential("wide", "X_PW")
			if r, err := eng.Check(ctx, bad); err != nil || !slices.Contains(findingIDs(r), postgres.IDTooMuchPrivilege) {
				t.Errorf("backup role with CREATEDB and pg_write_all_data: %+v, %v", r, err)
			}
			bad = target
			bad.Config.Credentials.Replication = credential("norepl", "X_PW")
			bad.Config.Credentials.Restore = credential("nocreate", "X_PW")
			checks, err = eng.CheckRoles(ctx, bad)
			if err != nil {
				t.Fatal(err)
			}
			if ids := roleFindingIDs(checks, "replication"); !slices.Contains(ids, postgres.IDNoReplication) {
				t.Errorf("replication role without REPLICATION: %v", ids)
			}
			if ids := roleFindingIDs(checks, "restore"); !slices.Contains(ids, postgres.IDRestorePrivilege) {
				t.Errorf("restore role that cannot create tables: %v", ids)
			}
			bad.Config.Credentials.Replication = credential("super", "X_PW")
			bad.Config.Credentials.Restore = credential("wide", "X_PW")
			checks, err = eng.CheckRoles(ctx, bad)
			if err != nil {
				t.Fatal(err)
			}
			if ids := roleFindingIDs(checks, "replication"); !slices.Equal(ids, []msg.ID{postgres.IDTooMuchPrivilege}) {
				t.Errorf("superuser replication role: %v", ids)
			}
			if ids := roleFindingIDs(checks, "restore"); !slices.Contains(ids, postgres.IDTooMuchPrivilege) {
				t.Errorf("restore role with REPLICATION and CREATEDB: %v", ids)
			}
			bad.Config.Credentials.Restore = credential("nobody", "X_PW")
			checks, err = eng.CheckRoles(ctx, bad)
			if err != nil || !slices.Contains(roleFindingIDs(checks, "restore"), postgres.IDConnect) {
				t.Errorf("a restore role that does not exist: %+v, %v", checks, err)
			}
		})
	}
}

// TestMongoDBRoles: as TestPostgresRoles, for MongoDB. mgServerWith
// creates the generated users.
func TestMongoDBRoles(t *testing.T) {
	for _, version := range dbtest.MongoDBVersions() {
		t.Run(version, func(t *testing.T) {
			ctx := context.Background()
			mg := dbtest.StartMongoDB(t, version)
			target, eng, admin := mgServerWith(t, mg, 1000)

			if r, err := eng.Check(ctx, target); err != nil || len(r.Findings) != 0 {
				t.Errorf("generated backup user: %+v, %v", r, err)
			}
			checks, err := eng.CheckRoles(ctx, target)
			if err != nil || len(checks) != 1 || len(checks[0].Findings) != 0 {
				t.Errorf("generated restore user: %+v, %v", checks, err)
			}
			if n, err := eng.Size(ctx, target); err != nil || n <= 0 {
				t.Errorf("size = %d, %v", n, err)
			}

			// Misconfigurations.
			for _, u := range []struct {
				name  string
				roles bson.A
			}{
				{"reader", bson.A{bson.D{{Key: "role", Value: "read"}, {Key: "db", Value: "app"}}}},
				{"rooted", bson.A{bson.D{{Key: "role", Value: "root"}, {Key: "db", Value: "admin"}}}},
				{"writer", bson.A{bson.D{{Key: "role", Value: "readWrite"}, {Key: "db", Value: "app"}}}},
			} {
				if err := admin.Database("admin").RunCommand(ctx, bson.D{{Key: "createUser", Value: u.name},
					{Key: "pwd", Value: "x-pw"}, {Key: "roles", Value: u.roles}}).Err(); err != nil {
					t.Fatal(err)
				}
			}
			base := eng.Resolver.Getenv
			eng.Resolver = secrets.Resolver{Getenv: func(k string) string {
				if k == "X_PW" {
					return "x-pw"
				}
				return base(k)
			}}
			bad := target
			bad.Config.Credentials.Replication = credential("writer", "X_PW")
			bad.Config.Credentials.Restore = credential("reader", "X_PW")
			checks, err = eng.CheckRoles(ctx, bad)
			if err != nil {
				t.Fatal(err)
			}
			if ids := roleFindingIDs(checks, "replication"); !slices.Contains(ids, mongodb.IDPrivilege) || !slices.Contains(ids, mongodb.IDTooMuchPrivilege) {
				t.Errorf("replication user that writes and cannot read the oplog: %v", ids)
			}
			if ids := roleFindingIDs(checks, "restore"); !slices.Equal(ids, []msg.ID{mongodb.IDPrivilege}) {
				t.Errorf("restore user without restore: %v", ids)
			}
			bad.Config.Credentials.Restore = credential("rooted", "X_PW")
			checks, err = eng.CheckRoles(ctx, bad)
			if err != nil || !slices.Equal(roleFindingIDs(checks, "restore"), []msg.ID{mongodb.IDTooMuchPrivilege}) {
				t.Errorf("root as the restore user: %+v, %v", checks, err)
			}
		})
	}
}
