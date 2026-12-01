// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPostgresTarget(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca.pem")
	dir := files(t, map[string]string{"config.yaml": `
targets:
  prod-pg:
    engine: postgres
    host: db.internal
    port: 5433
    database: app
    sslmode: verify-full
    sslrootcert: '` + ca + `'
    credentials:
      backup:
        user: pentym_backup
        password: env:PG_BACKUP_PW
`})
	c, err := Load(filepath.Join(dir, "config.yaml"), []string{"PENTYM_TARGETS__PROD_PG__PORT=5434"})
	if err != nil {
		t.Fatal(err)
	}
	tg := c.Targets["prod-pg"]
	if tg.Host != "db.internal" || tg.Port != 5434 || tg.Database != "app" || tg.SSLMode != "verify-full" || tg.SSLRootCert != ca ||
		tg.Credentials.Backup.User != "pentym_backup" || tg.Credentials.Backup.Password.String() != "env:PG_BACKUP_PW" {
		t.Errorf("target = %+v", tg)
	}
}

func TestPostgresTargetInvalid(t *testing.T) {
	for _, tt := range []struct{ yaml, want string }{
		{"port: 70000", "target t: port 70000 is not a TCP port"},
		{"sslmode: strict", `target t: sslmode must be one of disable, allow, prefer, require, verify-ca, verify-full, not "strict"`},
		{"sslkey: key.pem", `target t: sslkey must be an absolute path, not "key.pem"`},
	} {
		dir := files(t, map[string]string{"config.yaml": "targets:\n  t:\n    engine: postgres\n    " + tt.yaml + "\n"})
		_, err := Load(filepath.Join(dir, "config.yaml"), nil)
		wantConfigError(t, err, IDInvalid, tt.want)
	}
	// A password written in the file is a plaintext secret.
	dir := files(t, map[string]string{"config.yaml": "targets:\n  t:\n    engine: postgres\n    credentials:\n      backup:\n        user: u\n        password: hunter2\n"})
	_, err := Load(filepath.Join(dir, "config.yaml"), nil)
	wantConfigError(t, err, IDPlaintextRejected, "targets.t.credentials.backup.password")
}

func TestMongoDBTarget(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": `
targets:
  prod-mg:
    engine: mongodb
    uri: mongodb://db1:27017,db2:27017/?replicaSet=rs0&tls=true
    credentials:
      backup:
        user: pentym_backup
        password: env:MG_BACKUP_PW
`})
	c, err := Load(filepath.Join(dir, "config.yaml"), []string{"PENTYM_TARGETS__PROD_MG__URI=mongodb+srv://cluster.internal/?authSource=admin"})
	if err != nil {
		t.Fatal(err)
	}
	tg := c.Targets["prod-mg"]
	if tg.URI != "mongodb+srv://cluster.internal/?authSource=admin" || tg.Credentials.Backup.User != "pentym_backup" ||
		tg.Credentials.Backup.Password.String() != "env:MG_BACKUP_PW" {
		t.Errorf("target = %+v", tg)
	}
}

func TestMongoDBTargetInvalid(t *testing.T) {
	for _, tt := range []struct{ engine, yaml, want string }{
		{"mongodb", "uri: postgres://db", "target t: uri must start with mongodb:// or mongodb+srv://"},
		{"mongodb", "uri: 'mongodb://'", "target t: uri names no host"},
		{"mongodb", "uri: 'mongodb://ada:hunter2@db/'", "target t: uri must not hold a user name or password; set credentials.backup.user, and its password as a secret reference"},
		{"mongodb", "uri: 'mongodb://ada@db'", "target t: uri must not hold a user name or password; set credentials.backup.user, and its password as a secret reference"},
		{"mongodb", "uri: 'mongodb://db/?tls=true&tlsCertificateKeyFilePassword=hunter2'", "target t: uri must not hold a password (tlsCertificateKeyFilePassword)"},
		{"mongodb", "host: db", "target t: host is for postgres targets; a mongodb target sets its connection in uri"},
		{"mongodb", "port: 27017", "target t: port is for postgres targets; a mongodb target sets its connection in uri"},
		{"postgres", "uri: mongodb://db", "target t: uri is for mongodb targets; a postgres target uses host, port and database"},
	} {
		dir := files(t, map[string]string{"config.yaml": "targets:\n  t:\n    engine: " + tt.engine + "\n    " + tt.yaml + "\n"})
		_, err := Load(filepath.Join(dir, "config.yaml"), nil)
		wantConfigError(t, err, IDInvalid, tt.want)
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error quotes the password: %v", err)
		}
	}
}

func TestCaptureSettings(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": `
targets:
  prod-pg:
    engine: postgres
    slot: pentym_main
    credentials:
      backup:
        user: pentym_backup
      replication:
        user: pentym_repl
        password: env:PG_REPL_PW
  other-pg:
    engine: postgres
    credentials:
      backup:
        user: pentym_backup
`})
	c, err := Load(filepath.Join(dir, "config.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pg, other := c.Targets["prod-pg"], c.Targets["other-pg"]
	if pg.SlotName("prod-pg") != "pentym_main" || other.SlotName("other-pg") != "pentym_other_pg" {
		t.Errorf("slots = %q, %q", pg.SlotName("prod-pg"), other.SlotName("other-pg"))
	}
	if cc := pg.Credentials.CaptureCredential(); cc.User != "pentym_repl" || cc.Password.String() != "env:PG_REPL_PW" {
		t.Errorf("capture credential = %+v", cc)
	}
	if cc := other.Credentials.CaptureCredential(); cc.User != "pentym_backup" {
		t.Errorf("capture falls back to %+v", cc)
	}
	if got := DefaultSlot(strings.Repeat("a", 80)); len(got) != 63 {
		t.Errorf("a long default slot is %d characters", len(got))
	}
	for _, tt := range []struct{ engine, yaml, want string }{
		{"postgres", "slot: Pentym-Slot", `target t: slot must be 1-63 lowercase letters, digits and underscores, not "Pentym-Slot"`},
		{"mongodb", "slot: s1", "target t: slot is for postgres targets; a mongodb target sets its connection in uri"},
		{"mongodb", "fast_checkpoint: true", "target t: fast_checkpoint is for postgres targets; mongodb has no checkpoint to wait for"},
	} {
		dir := files(t, map[string]string{"config.yaml": "targets:\n  t:\n    engine: " + tt.engine + "\n    " + tt.yaml + "\n"})
		_, err := Load(filepath.Join(dir, "config.yaml"), nil)
		wantConfigError(t, err, IDInvalid, tt.want)
	}
}

// TestCanary: the canary is off unless enabled, updates every minute
// unless told otherwise, and needs a user to write as.
func TestCanary(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": `
targets:
  prod-pg:
    engine: postgres
    canary:
      enabled: true
      interval: 30s
    credentials:
      canary:
        user: pentym_canary
        password: env:PG_CANARY_PW
  prod-mg:
    engine: mongodb
    uri: mongodb://db1/?authMechanism=MONGODB-X509&tls=true
    canary: {enabled: true}
  other:
    engine: postgres
`})
	c, err := Load(filepath.Join(dir, "config.yaml"), []string{"PENTYM_TARGETS__OTHER__CANARY__INTERVAL=2m"})
	if err != nil {
		t.Fatal(err)
	}
	pg, mg, other := c.Targets["prod-pg"], c.Targets["prod-mg"], c.Targets["other"]
	if !pg.Canary.Enabled || pg.Canary.Every() != 30*time.Second || pg.Credentials.Canary.User != "pentym_canary" ||
		pg.Credentials.Canary.Password.String() != "env:PG_CANARY_PW" {
		t.Errorf("prod-pg = %+v", pg)
	}
	if !mg.Canary.Enabled || mg.Canary.Every() != time.Minute {
		t.Errorf("prod-mg = %+v", mg.Canary)
	}
	if other.Canary.Enabled || other.Canary.Every() != 2*time.Minute {
		t.Errorf("other = %+v", other.Canary)
	}
	for _, tt := range []struct{ yaml, want string }{
		{"targets:\n  p:\n    engine: postgres\n    canary: {enabled: true}\n", "the canary is enabled but credentials.canary.user is not set"},
		{"targets:\n  m:\n    engine: mongodb\n    canary: {enabled: true}\n", "the canary is enabled but credentials.canary.user is not set"},
		{"targets:\n  p:\n    engine: postgres\n    canary: {interval: 5s}\n", "canary.interval must be at least 10s, not 5s"},
	} {
		dir := files(t, map[string]string{"config.yaml": tt.yaml})
		_, err := Load(filepath.Join(dir, "config.yaml"), nil)
		wantConfigError(t, err, IDInvalid, tt.want)
	}
}

func TestPlaintextSecretList(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": "allow_plaintext_secrets: true\ntargets:\n  t:\n    engine: postgres\n    credentials:\n      backup:\n        user: u\n        password: hunter2\n      restore:\n        user: r\n        password: env:R\n"})
	c, err := Load(filepath.Join(dir, "config.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.PlaintextSecrets(); len(got) != 1 || got[0] != "targets.t.credentials.backup.password" {
		t.Errorf("PlaintextSecrets = %v", got)
	}
}

func TestSecretFiles(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": "repository:\n  key: file:/etc/pentym/agent.key\ntargets:\n  t:\n    engine: postgres\n    credentials:\n      backup:\n        user: u\n        password: file:/etc/pentym/secrets/b\n      restore:\n        user: r\n        password: env:R\n      replication:\n        user: x\n        password: file:/etc/pentym/secrets/b\n"})
	c, err := Load(filepath.Join(dir, "config.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.SecretFiles(), ","); got != "/etc/pentym/agent.key,/etc/pentym/secrets/b" {
		t.Errorf("SecretFiles = %s", got)
	}
}
