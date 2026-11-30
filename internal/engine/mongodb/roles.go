// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// restoreExcess are built-in roles beyond what mongorestore needs.
var restoreExcess = map[string]bool{
	"root": true, "__system": true, "userAdminAnyDatabase": true, "userAdmin": true, "clusterAdmin": true,
	"clusterManager": true, "hostManager": true, "dbAdminAnyDatabase": true, "dbOwner": true,
}

// restoreRoles are built-in roles that let mongorestore load any
// collection.
var restoreRoles = []roleRef{{"restore", "admin"}, {"root", "admin"}, {"__system", "admin"}}

// RoleScript is the mongosh script that creates the minimal users (PRD
// 8.3, SDD 8.5): pentym_backup with the built-in backup role and read on
// local, which snapshots and oplog capture need, and pentym_restore with
// the built-in restore role, for extraction. passwordPrompt() asks for
// each password, so none is written down. With opts.AllowFrom, the backup
// user may log in only from there.
func (e *Engine) RoleScript(o engine.RoleOptions) (string, error) {
	restrict := ""
	if o.AllowFrom != "" {
		n, err := engine.AllowNetwork(o.AllowFrom)
		if err != nil {
			return "", err
		}
		restrict = fmt.Sprintf(", authenticationRestrictions: [{clientSource: [%q]}]", n)
	}
	pwd := func(user string) string {
		if pw, ok := o.Passwords[user]; ok {
			b, _ := json.Marshal(pw)
			return string(b)
		}
		return "passwordPrompt()"
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("// pentym's minimal MongoDB users (PRD 8.3). Save this, then in mongosh, connected")
	w("// to the primary as a user administrator, run it:")
	w("//   pentym init --print-mongo > pentym-users.js")
	w(`//   load("pentym-users.js")`)
	if o.Passwords == nil {
		w("// mongosh asks for each user's password, so none is written here.")
	}
	w("")
	w(`const admin = db.getSiblingDB("admin");`)
	w("")
	w("// Snapshots and oplog capture: mongodump of every database, and reading the oplog.")
	w(`admin.createUser({user: %q, pwd: %s, roles: [{role: "backup", db: "admin"}, {role: "read", db: "local"}]%s});`,
		engine.BackupRole, pwd(engine.BackupRole), restrict)
	w("")
	w("// Restores load collections with mongorestore, and nothing more.")
	w(`admin.createUser({user: %q, pwd: %s, roles: [{role: "restore", db: "admin"}]});`, engine.RestoreRole, pwd(engine.RestoreRole))
	return b.String(), nil
}

// AccessRules are what the server needs to accept pentym from another
// host: TLS required and an address it listens on. MongoDB has no peer
// authentication, so on the same host pentym logs in with a password, over
// the Unix socket.
func (e *Engine) AccessRules(o engine.RoleOptions) (string, error) {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	if o.Peer || o.AllowFrom == "" {
		w("# MongoDB has no peer authentication: pentym logs in as pentym_backup with its")
		w("# password, over the Unix socket mongod listens on (/tmp/mongodb-27017.sock by")
		w("# default). Nothing in mongod.conf needs to change.")
		return b.String(), nil
	}
	n, err := engine.AllowNetwork(o.AllowFrom)
	if err != nil {
		return "", err
	}
	w("# mongod.conf on each replica set member: listen on an address %s reaches, and", n)
	w("# accept only TLS connections. Then restart mongod, one member at a time.")
	w("net:")
	w("  bindIp: localhost,<this member's address>")
	w("  tls:")
	w("    mode: requireTLS")
	w("    certificateKeyFile: /etc/mongodb/server.pem")
	w("# pentym_backup may log in only from %s (authenticationRestrictions in", n)
	w("# pentym init --print-mongo --allow-from).")
	return b.String(), nil
}

// CheckRoles checks the replication and restore users, when configured
// (SDD 8.5): the replication user needs to read the oplog and nothing
// more; the restore user needs the built-in restore role and nothing more.
func (e *Engine) CheckRoles(ctx context.Context, t engine.Target) ([]engine.RoleCheck, error) {
	var out []engine.RoleCheck
	creds := t.Config.Credentials
	if c := creds.Replication; c.User != "" && c.User != creds.Backup.User {
		rc, err := e.checkUser(ctx, t, "replication", c)
		if err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	if c := creds.Restore; c.User != "" {
		rc, err := e.checkUser(ctx, t, "restore", c)
		if err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, nil
}

func (e *Engine) checkUser(ctx context.Context, t engine.Target, purpose string, cred config.Credential) (engine.RoleCheck, error) {
	rc := engine.RoleCheck{Purpose: purpose, Role: cred.User}
	add := func(level msg.Level, id msg.ID, fact, next string) {
		rc.Findings = append(rc.Findings, engine.Finding{Level: level, ID: id, Fact: fact, Next: next})
	}
	s, err := e.connectAs(ctx, t, cred)
	if err != nil {
		var me *msg.Error
		if errors.As(err, &me) {
			add(msg.LevelFailed, me.Message.ID, me.Message.Fact+": "+me.Message.Cause, me.Message.Next)
			return rc, nil
		}
		return rc, err
	}
	defer s.close(ctx)
	var st connStatus
	if err := s.client.Database("admin").RunCommand(ctx,
		bson.D{{Key: "connectionStatus", Value: 1}, {Key: "showPrivileges", Value: true}}).Decode(&st); err != nil {
		return rc, fmt.Errorf("read the roles of %s: %w", cred.User, err)
	}
	has := func(set []roleRef) bool {
		for _, g := range st.AuthInfo.Roles {
			for _, r := range set {
				if g == r {
					return true
				}
			}
		}
		return false
	}
	var extra []string
	switch purpose {
	case "replication":
		if s.hello.replicaSet() {
			denied, err := s.oplogDenied(ctx)
			if err != nil {
				return rc, err
			}
			if denied {
				add(msg.LevelFailed, IDPrivilege, cred.User+" cannot read the oplog (local.oplog.rs), which oplog capture needs",
					fmt.Sprintf(`db.getSiblingDB("admin").grantRolesToUser(%q, [{role: "read", db: "local"}])`, cred.User))
			}
		}
		for _, r := range st.AuthInfo.Roles {
			if writeRoles[r.Role] {
				extra = append(extra, r.String())
			}
		}
	case "restore":
		if !has(restoreRoles) {
			add(msg.LevelFailed, IDPrivilege, cred.User+" lacks the restore role, which mongorestore needs to load collections into production",
				fmt.Sprintf(`db.getSiblingDB("admin").grantRolesToUser(%q, [{role: "restore", db: "admin"}])`, cred.User))
		}
		for _, r := range st.AuthInfo.Roles {
			if restoreExcess[r.Role] {
				extra = append(extra, r.String())
			}
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		needs := map[string]string{"replication": "oplog capture needs; it only needs read on local", "restore": "restores need; they only need restore"}[purpose]
		add(msg.LevelWarning, IDTooMuchPrivilege, fmt.Sprintf("%s has %s, which is more privilege than %s", cred.User, strings.Join(extra, ", "), needs),
			"use the users pentym init --print-mongo prints")
	}
	return rc, nil
}

// Size is the server's total data size on disk, for init's storage
// estimate.
func (e *Engine) Size(ctx context.Context, t engine.Target) (int64, error) {
	s, err := e.connect(ctx, t)
	if err != nil {
		return 0, err
	}
	defer s.close(ctx)
	res, err := s.client.ListDatabases(ctx, bson.D{})
	if err != nil {
		return 0, fmt.Errorf("list databases: %w", err)
	}
	return res.TotalSize, nil
}
