// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import (
	"context"
	"fmt"
	"net"
	"strings"
)

// Least privilege (PRD 8.3, SDD 8.5): each engine prints its minimal roles
// for init --print-sql and --print-mongo, and checks the roles a target is
// configured with for doctor, flagging too much privilege as well as too
// little. These are optional interfaces: an engine that lacks them gets
// no generated roles and only Check.

// The minimal roles' names.
const (
	BackupRole      = "pentym_backup"
	ReplicationRole = "pentym_repl"
	RestoreRole     = "pentym_restore"
)

// RoleOptions choose what RoleScript and AccessRules print.
type RoleOptions struct {
	// Database and Schema are where restores load tables (Postgres); empty
	// means postgres and public.
	Database, Schema string
	// AllowFrom is the address or network of the host pentym connects
	// from, such as 10.0.0.5 or 10.0.0.0/24, when it is not the database
	// host; its connections must use TLS.
	AllowFrom string
	// Peer is the same-host setup: Postgres roles log in by peer
	// authentication over the Unix socket, from SystemUsers (the agent's
	// service user, and whoever runs pentym by hand), with no password.
	Peer        bool
	SystemUsers []string
	// Passwords, by role, are written into the script; tests use them.
	// Without them the script asks for each password, so none is ever
	// written down.
	Passwords map[string]string
}

// RoleScripter prints an engine's minimal roles.
type RoleScripter interface {
	// RoleScript is the script that creates the roles: SQL for psql, or
	// JavaScript for mongosh.
	RoleScript(opts RoleOptions) (string, error)
	// AccessRules are the server-side lines that let pentym connect, such
	// as pg_hba.conf lines; empty when the engine needs none.
	AccessRules(opts RoleOptions) (string, error)
}

// RoleCheck is the check of one credential besides the backup one, which
// Check covers.
type RoleCheck struct {
	// Purpose is "replication" or "restore".
	Purpose  string
	Role     string
	Findings []Finding
}

// RoleChecker checks a target's replication and restore credentials, for
// doctor. Credentials that are not configured are skipped.
type RoleChecker interface {
	CheckRoles(ctx context.Context, t Target) ([]RoleCheck, error)
}

// Sizer reports how much data a target holds, for init's storage
// estimate.
type Sizer interface {
	Size(ctx context.Context, t Target) (int64, error)
}

// AllowNetwork returns opts.AllowFrom as a network in CIDR form: an
// address becomes a network of that one address.
func AllowNetwork(from string) (string, error) {
	from = strings.TrimSpace(from)
	if _, n, err := net.ParseCIDR(from); err == nil {
		return n.String(), nil
	}
	ip := net.ParseIP(from)
	switch {
	case ip == nil:
		return "", fmt.Errorf("%q is not an IP address or network, such as 10.0.0.5 or 10.0.0.0/24", from)
	case ip.To4() != nil:
		return ip.String() + "/32", nil
	}
	return ip.String() + "/128", nil
}
