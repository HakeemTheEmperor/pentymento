// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Secrets are the passwords and passphrases a run uses, in files: the
// bench user's for pentym, root's for the rest.
type Secrets struct {
	// Dir holds the bench user's files: pentym's role passwords and key
	// slot passphrases.
	Dir string
	// RootDir holds the MongoDB root user's password and the reference
	// tools' credentials.
	RootDir string
}

var benchSecrets = []string{"pg-backup", "pg-repl", "pg-restore", "mg-backup", "mg-restore", "full1", "full2", "agent"}

func secretsFor(data string) Secrets {
	return Secrets{Dir: filepath.Join(data, "bench", "secrets"), RootDir: filepath.Join(data, "bench", "root")}
}

func (s Secrets) path(name string) string { return filepath.Join(s.Dir, name) }

func (s Secrets) read(dir, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- the run's own secrets
	return strings.TrimSpace(string(b)), err
}

func newSecret() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ensure creates any missing secret file, readable only by its owner.
func (s Secrets) ensure(ctx context.Context) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(s.RootDir, 0o700); err != nil {
		return err
	}
	for _, n := range benchSecrets {
		if err := writeIfMissing(s.path(n), newSecret()); err != nil {
			return err
		}
	}
	for _, n := range []string{"mongo-root", "mongo-pbm"} {
		if err := writeIfMissing(filepath.Join(s.RootDir, n), newSecret()); err != nil {
			return err
		}
	}
	// The bench user's files are its own; root's stay root's.
	if _, err := must(ctx, Cmd{Name: "chown", Args: []string{"-R", "bench:bench", s.Dir}}); err != nil {
		return err
	}
	_, err := must(ctx, Cmd{Name: "chown", Args: []string{"bench:bench", filepath.Dir(s.Dir)}})
	return err
}

func writeIfMissing(path, value string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, []byte(value+"\n"), 0o600)
}

// cmdSetup prepares the databases for the benchmarks: the minimal roles
// pentym init prints, a MongoDB root user and PBM's user, and pbm-agent.
// It is safe to run again.
func cmdSetup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	s3c, data, pentym, err := envConfig()
	if err != nil {
		return err
	}
	c := &Config{Data: data, Pentym: pentym, PGBin: "/usr/lib/postgresql/17/bin", S3: s3c}
	sec := secretsFor(data)
	if err := sec.ensure(ctx); err != nil {
		return err
	}
	if err := setupPostgres(ctx, c, sec); err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	if err := setupMongo(ctx, c, sec); err != nil {
		return fmt.Errorf("mongodb: %w", err)
	}
	logf("setup done")
	return nil
}

// setupPostgres creates the bench database and the roles from pentym
// init --print-sql, setting their passwords from the secret files.
func setupPostgres(ctx context.Context, c *Config, sec Secrets) error {
	if _, err := psql(ctx, "postgres", "SELECT 1 FROM pg_database WHERE datname = 'bench'"); err != nil {
		return err
	}
	if out, _ := psql(ctx, "postgres", "SELECT 1 FROM pg_database WHERE datname = 'bench'"); out != "1" {
		if _, err := psql(ctx, "postgres", "CREATE DATABASE bench"); err != nil {
			return err
		}
	}
	if out, _ := psql(ctx, "postgres", "SELECT 1 FROM pg_roles WHERE rolname = 'pentym_backup'"); out == "1" {
		logf("postgres roles exist")
		return nil
	}
	script, err := must(ctx, Cmd{Name: c.Pentym, Args: []string{"init", "--print-sql", "--database", "bench"}})
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(line, `\password`) {
			continue // passwords are set below, from the secret files
		}
		b.WriteString(line + "\n")
	}
	for role, file := range map[string]string{"pentym_backup": "pg-backup", "pentym_repl": "pg-repl", "pentym_restore": "pg-restore"} {
		pw, err := sec.read(sec.Dir, file)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "ALTER ROLE %s PASSWORD '%s';\n", role, pw)
	}
	_, _, err = run(ctx, Cmd{Name: "psql", Args: []string{"-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "bench", "-f", "-"},
		User: "postgres", Stdin: strings.NewReader(b.String())})
	return err
}

// setupMongo initiates the replica set, creates the root user through the
// localhost exception, pentym's users from pentym init --print-mongo and
// PBM's user, and points pbm-agent at the server.
func setupMongo(ctx context.Context, c *Config, sec Secrets) error {
	root, err := sec.read(sec.RootDir, "mongo-root")
	if err != nil {
		return err
	}
	// Already set up when the root user can log in.
	if _, err := must(ctx, Cmd{Name: "mongosh", Args: []string{"--quiet", mongoRootURI(root), "--eval", "db.hello().isWritablePrimary"}}); err != nil {
		// A fresh server has no users: the localhost exception lets the
		// replica set be initiated and the first user created.
		local := "mongodb://127.0.0.1:27017/admin?directConnection=true"
		if _, err := must(ctx, Cmd{Name: "mongosh", Args: []string{"--quiet", local, "--eval",
			`rs.initiate({_id: "rs0", members: [{_id: 0, host: "127.0.0.1:27017"}]})`}}); err != nil {
			return fmt.Errorf("initiate the replica set: %w", err)
		}
		if err := waitFor(ctx, "the replica set's primary", 2*time.Minute, time.Second, func() error {
			out, err := must(ctx, Cmd{Name: "mongosh", Args: []string{"--quiet", local, "--eval", "db.hello().isWritablePrimary"}})
			if err != nil {
				return err
			}
			if out != "true" {
				return errors.New("not primary yet")
			}
			return nil
		}); err != nil {
			return err
		}
		if _, err := must(ctx, Cmd{Name: "mongosh", Args: []string{"--quiet", local, "--eval",
			fmt.Sprintf(`db.getSiblingDB("admin").createUser({user: "root", pwd: %q, roles: ["root"]})`, root)}}); err != nil {
			return fmt.Errorf("create the root user: %w", err)
		}
	}

	script, err := must(ctx, Cmd{Name: c.Pentym, Args: []string{"init", "--print-mongo"}})
	if err != nil {
		return err
	}
	for user, file := range map[string]string{"pentym_backup": "mg-backup", "pentym_restore": "mg-restore"} {
		pw, err := sec.read(sec.Dir, file)
		if err != nil {
			return err
		}
		script = strings.Replace(script, fmt.Sprintf(`user: %q, pwd: passwordPrompt()`, user), fmt.Sprintf(`user: %q, pwd: %q`, user, pw), 1)
	}
	pbmPW, err := sec.read(sec.RootDir, "mongo-pbm")
	if err != nil {
		return err
	}
	// PBM's user, as Percona's documentation creates it.
	script += fmt.Sprintf(`
admin.createRole({role: "pbmAnyAction", privileges: [{resource: {anyResource: true}, actions: ["anyAction"]}], roles: []});
admin.createUser({user: "pbmuser", pwd: %q, roles: ["backup", "clusterMonitor", "restore", "readWrite", "pbmAnyAction"]});
`, pbmPW)
	guarded := `if (db.getSiblingDB("admin").getUser("pentym_backup") === null) {` + "\n" + script + "\n}"
	if _, err := must(ctx, Cmd{Name: "mongosh", Args: []string{"--quiet", mongoRootURI(root), "--eval", guarded}}); err != nil {
		return err
	}
	env := fmt.Sprintf("PBM_MONGODB_URI=mongodb://pbmuser:%s@127.0.0.1:27017/?authSource=admin&replicaSet=rs0\n", pbmPW)
	if err := os.WriteFile("/etc/default/pbm-agent", []byte(env), 0o600); err != nil {
		return err
	}
	_, err = must(ctx, Cmd{Name: "systemctl", Args: []string{"restart", "pbm-agent"}})
	return err
}

// mongoRootURI is the root user's connection string.
func mongoRootURI(password string) string {
	return "mongodb://root:" + password + "@127.0.0.1:27017/admin?directConnection=true"
}
