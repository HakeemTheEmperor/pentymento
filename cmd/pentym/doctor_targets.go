// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend/local"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// doctorTargetTimeout bounds each target's checks, so an unreachable
// server does not hold doctor up.
const doctorTargetTimeout = 30 * time.Second

// doctorEnv is what the machine checks found, for the target checks.
type doctorEnv struct {
	// tools are client tool versions by name, such as pg_dump.
	tools map[string]toolrun.Version
	// servers are the server binaries found, by engine.
	servers map[string][]instance.Found
	docker  bool
}

// doctorTargets checks each target (or the one named) as it is
// configured: the backup, replication and restore roles, with too much
// privilege flagged as well as too little (SDD 8.5); TLS to a remote
// server (PRD 4.3); whether the client tools and side-instance servers
// here can handle its version; and its canary.
func (a *app) doctorTargets(ctx context.Context, cfg *config.Config, only string, env doctorEnv) []doctorCheck {
	names := make([]string, 0, len(cfg.Targets))
	for n := range cfg.Targets {
		if only == "" || n == only {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []doctorCheck
	for _, n := range names {
		t := cfg.Targets[n]
		tctx, cancel := context.WithTimeout(ctx, doctorTargetTimeout)
		version := ""
		e, err := a.newEngine(cfg, t)
		if err != nil {
			out = append(out, doctorCheck{Check: "backup role " + n, Status: "failed", Result: errText(err)})
		} else {
			var backup doctorCheck
			backup, version = doctorBackupRole(tctx, e, n, t)
			out = append(out, backup)
			if version != "" {
				out = append(out, doctorRoles(tctx, e, n, t)...)
			}
		}
		cancel()
		out = append(out, doctorTLS(n, t))
		if version != "" {
			out = append(out, doctorVersions(n, t.Engine, version, env))
		}
		out = append(out, doctorCanaries(cfg, n)...)
	}
	return out
}

// errText is an error as one line: a message's fact and cause.
func errText(err error) string {
	var me *msg.Error
	if errors.As(err, &me) {
		if me.Message.Cause != "" {
			return me.Message.Fact + ": " + me.Message.Cause
		}
		return me.Message.Fact
	}
	return err.Error()
}

// findingsCheck turns engine findings into one check: the worst level,
// every fact, and the next step of the first finding at that level.
func findingsCheck(name, okResult string, findings []engine.Finding) doctorCheck {
	c := doctorCheck{Check: name, Status: "ok", Result: okResult}
	if len(findings) == 0 {
		return c
	}
	worst := msg.LevelWarning
	for _, f := range findings {
		if f.Level == msg.LevelFailed {
			worst = msg.LevelFailed
		}
	}
	var facts []string
	for _, f := range findings {
		facts = append(facts, f.Fact)
		if f.Level == worst && c.Next == "" {
			c.Next = f.Next
		}
	}
	c.Status = map[msg.Level]string{msg.LevelWarning: "warning", msg.LevelFailed: "failed"}[worst]
	c.Result = strings.Join(facts, "; ")
	return c
}

// doctorBackupRole connects as the backup role and checks it, returning
// the server's version when it connected.
func doctorBackupRole(ctx context.Context, e engine.Engine, name string, t config.Target) (doctorCheck, string) {
	r, err := e.Check(ctx, engine.Target{Name: name, Config: t})
	if err != nil {
		return doctorCheck{Check: "backup role " + name, Status: "failed", Result: errText(err),
			Next: "check the connection settings and credentials.backup of target " + name}, ""
	}
	role := r.Role
	if role == "" {
		role = "the client certificate"
	}
	return findingsCheck("backup role "+name,
		fmt.Sprintf("%s on %s %s: nothing missing, nothing extra", role, t.Engine, r.ServerVersion), r.Findings), r.ServerVersion
}

// doctorRoles checks the replication and restore roles, when the engine
// can.
func doctorRoles(ctx context.Context, e engine.Engine, name string, t config.Target) []doctorCheck {
	rc, ok := e.(engine.RoleChecker)
	if !ok {
		return nil
	}
	var out []doctorCheck
	checks, err := rc.CheckRoles(ctx, engine.Target{Name: name, Config: t})
	if err != nil {
		return []doctorCheck{{Check: "roles " + name, Status: "failed", Result: errText(err)}}
	}
	restore := false
	for _, c := range checks {
		restore = restore || c.Purpose == "restore"
		out = append(out, findingsCheck(c.Purpose+" role "+name, c.Role+": nothing missing, nothing extra", c.Findings))
	}
	if !restore {
		flag := map[string]string{"mongodb": "--print-mongo"}[t.Engine]
		if flag == "" {
			flag = "--print-sql"
		}
		out = append(out, doctorCheck{Check: "restore role " + name, Status: "ok",
			Result: "not configured: pentym restore can restore into a side instance and dump, but cannot load into production; pentym init " + flag + " prints a minimal role"})
	}
	return out
}

// doctorTLS judges how the target's connections travel (PRD 4.3): a
// Unix socket or loopback needs no TLS; a separate host must require TLS,
// and should verify the server's certificate.
func doctorTLS(name string, t config.Target) doctorCheck {
	tr := t.Transport()
	c := doctorCheck{Check: "tls " + name}
	switch {
	case tr.Local:
		c.Status, c.Result = "ok", "a Unix socket or the loopback interface: no TLS needed"
	case !tr.Encrypted:
		c.Status, c.Result = "failed", "the server is on another host and TLS is not required ("+tr.Setting+"): passwords and data can cross the network in the clear"
		if t.Engine == "mongodb" {
			c.Next = "add tls=true to targets." + name + ".uri, and require TLS on the server (net.tls.mode: requireTLS)"
		} else {
			c.Next = "set targets." + name + ".sslmode: verify-full with sslrootcert, and use hostssl lines in pg_hba.conf"
		}
	case !tr.Verified:
		c.Status, c.Result = "warning", "TLS is required but the server's certificate is not checked ("+tr.Setting+"), so a machine in between could pose as the server"
		if t.Engine == "mongodb" {
			c.Next = "remove " + tr.Setting + " from targets." + name + ".uri, and give tlsCAFile if the server's CA is private"
		} else {
			c.Next = "set targets." + name + ".sslmode: verify-full, with sslrootcert naming the server's CA"
		}
	default:
		c.Status, c.Result = "ok", "TLS required, the server's certificate verified ("+tr.Setting+")"
	}
	return c
}

// doctorVersions checks the tools and side-instance servers here against
// the target's server version: extraction dumps a side instance and loads
// production with pg_dump and pg_restore, which must be at least the
// server's major version; restores and verify start a side instance of
// the server's version, from Docker or local binaries.
func doctorVersions(name, eng, version string, env doctorEnv) doctorCheck {
	c := doctorCheck{Check: "versions " + name, Status: "ok"}
	v, err := toolrun.ParseVersion([]byte(version))
	if err != nil {
		c.Status, c.Result = "warning", "server version "+version+" is not understood"
		return c
	}
	want := strconv.Itoa(v.Major)
	if eng == "mongodb" {
		want = fmt.Sprintf("%d.%d", v.Major, v.Minor)
	}
	parts := []string{eng + " " + version}
	if eng == "postgres" {
		for _, tool := range []string{"pg_dump", "pg_restore"} {
			tv, ok := env.tools[tool]
			switch {
			case !ok:
				parts = append(parts, tool+" not found")
			case tv.Major < v.Major:
				c.Status = "failed"
				parts = append(parts, fmt.Sprintf("%s %s is older than the server, so it cannot dump or load it", tool, tv))
				c.Next = fmt.Sprintf("install the Postgres %d client tools, or newer, and list their directory under tools.postgres", v.Major)
			default:
				parts = append(parts, fmt.Sprintf("%s %s", tool, tv))
			}
		}
	}
	var side []string
	if env.docker {
		side = append(side, "docker")
	}
	for _, f := range env.servers[eng] {
		have := strconv.Itoa(f.Version.Major)
		if eng == "mongodb" {
			have = fmt.Sprintf("%d.%d", f.Version.Major, f.Version.Minor)
		}
		if have == want {
			side = append(side, "local "+have+" in "+f.Dir)
			break
		}
	}
	if len(side) == 0 {
		if c.Status == "ok" {
			c.Status = "warning"
			c.Next = "start Docker, or install " + eng + " " + want + " server binaries and list their directory under tools." + eng
		}
		parts = append(parts, "no side instance of "+eng+" "+want+" can start here, so restores and verify of this target cannot run here")
	} else {
		parts = append(parts, "side instances: "+strings.Join(side, ", "))
	}
	c.Result = strings.Join(parts, "; ")
	return c
}

// doctorFilesystem reports the filesystem of a local repository: on a
// network filesystem, exclusive create and rename may not be atomic, so
// locks and capture leases may not hold.
func doctorFilesystem(cfg *config.Config) (doctorCheck, bool) {
	p := cfg.Repository.Path
	if p == "" || cfg.Repository.S3.IsSet() {
		return doctorCheck{}, false
	}
	// A repository not created yet will be on its nearest existing
	// parent's filesystem.
	for {
		if _, err := os.Stat(p); err == nil || filepath.Dir(p) == p {
			break
		}
		p = filepath.Dir(p)
	}
	fs, err := local.FilesystemAt(p)
	if err != nil {
		return doctorCheck{}, false
	}
	c := doctorCheck{Check: "repository filesystem"}
	next := "keep the repository on a local disk, or use S3-compatible storage"
	switch {
	case fs.Network:
		c.Status, c.Next = "warning", next
		c.Result = fs.Type + ", a network filesystem: exclusive create and rename may not be atomic, so locks and capture leases may not hold"
	case fs.Unknown:
		what := fs.Type
		if what == "" {
			what = "an unrecognized filesystem"
		}
		c.Status, c.Next = "warning", next+", unless you know this filesystem is local"
		c.Result = what + ": pentym cannot tell whether it is local; on a network filesystem locks and capture leases may not hold"
	default:
		c.Status, c.Result = "ok", fs.Type+", a local filesystem"
	}
	return c, true
}

// doctorSecrets warns about secrets written in the config rather than
// referenced (PRD 8.3): the config loads them only with
// allow_plaintext_secrets in a private file, and doctor warns either way.
func doctorSecrets(cfg *config.Config) doctorCheck {
	keys := cfg.PlaintextSecrets()
	if len(keys) == 0 {
		return doctorCheck{Check: "secrets", Status: "ok", Result: "every secret in the config is a reference"}
	}
	return doctorCheck{Check: "secrets", Status: "warning",
		Result: fmt.Sprintf("%d %s written in the config in plaintext: %s", len(keys), plural(len(keys), "secret", "secrets"), strings.Join(keys, ", ")),
		Next:   "replace each with a reference such as env:NAME or file:/path, then remove allow_plaintext_secrets"}
}
