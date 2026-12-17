// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
)

// TestGoldenVerify (PRD 10.1) restores the repositories of every earlier
// release: verify starts each backup's database, replays the captured log
// to its end, and checks what is in it. The nightly pipeline turns it on
// with PENTYM_TEST_GOLDEN; pull requests only read the repositories
// (TestGoldenRepositories), to keep their integration job short.
func TestGoldenVerify(t *testing.T) {
	if os.Getenv("PENTYM_TEST_GOLDEN") == "" {
		t.Skip("set PENTYM_TEST_GOLDEN=1 to restore the golden repositories")
	}
	bin := buildPentym(t)
	for _, release := range goldenReleases(t) {
		t.Run(release, func(t *testing.T) {
			dir := t.TempDir()
			unpackGolden(t, release, dir)
			r := &rig{bin: bin, dir: dir}
			config := filepath.Join(dir, "config.yaml")
			cfg := "repository:\n  path: " + strconv.Quote(filepath.Join(dir, "repo")) + "\n  key: env:K1\nwork_dir: " +
				strconv.Quote(filepath.Join(dir, "work")) + "\n" + toolsConfig() +
				"targets:\n" + pgTargetConfig("localhost:5432") + mgTargetConfig("mongodb://localhost:27017")
			if err := os.WriteFile(config, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			r.env = append(os.Environ(), "PENTYM_CONFIG="+config, "K1="+goldenKeys["K1"])
			for k, v := range demoSecrets {
				r.env = append(r.env, k+"="+v)
			}
			for _, name := range goldenTargets {
				t.Logf("%s", r.must(t, "verify", name, "--level", "standard"))
			}
		})
	}
}

// TestWriteGolden writes a golden repository, with PENTYM_WRITE_GOLDEN set
// to the directory it goes to, such as ../../testdata/golden/v1.0. Run it
// once per release that changes the repository format, with
// PENTYM_TEST_POSTGRES and PENTYM_TEST_MONGODB naming the versions to use;
// testdata/golden/README.md has the command.
//
// pentym runs inside the MongoDB container, which has mongodump, so the
// repository names a made-up host and user, not the machine it was made
// on: it is published, and so are its keys.
func TestWriteGolden(t *testing.T) {
	dest := os.Getenv("PENTYM_WRITE_GOLDEN")
	if dest == "" {
		t.Skip("set PENTYM_WRITE_GOLDEN to a directory to write a golden repository to it")
	}
	bin := buildPentym(t)
	pg := demoPostgres(t)
	mg := demoMongoDB(t, testcontainers.WithConfigModifier(func(c *container.Config) { c.Hostname = "golden" }))
	mg.CopyFile(t, bin, "/usr/local/bin/pentym", 0o755)
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("repository:\n  path: /tmp/golden/repo\n  key: env:K1\nwork_dir: /tmp/pentym\n"+
		"targets:\n"+pgTargetConfig(pg.InternalAddr(t))+mgTargetConfig("mongodb://localhost:27017/?directConnection=true")), 0o600); err != nil {
		t.Fatal(err)
	}
	mg.CopyFile(t, config, "/etc/pentym.yaml", 0o644)
	prefix := []string{"gosu", "mongodb", "env", "PENTYM_CONFIG=/etc/pentym.yaml"}
	for k, v := range demoSecrets {
		prefix = append(prefix, k+"="+v)
	}
	for k, v := range goldenKeys {
		prefix = append(prefix, k+"="+v)
	}
	run := func(cmd ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), hangLimit)
		defer cancel()
		// Output and errors come back together: keep errors only when it
		// fails.
		cmd = append(slices.Clone(prefix), append([]string{"sh", "-c", `"$@" 2>/tmp/stderr || { cat /tmp/stderr; exit 1; }`, "sh"}, cmd...)...)
		code, out, err := mg.ExecContext(ctx, cmd...)
		if err != nil || code != 0 {
			t.Fatalf("%v: exit code %d, %v\n%s", cmd, code, err, out)
		}
		return []byte(out)
	}
	pentym := func(args ...string) []byte {
		t.Helper()
		return run(append([]string{"pentym"}, args...)...)
	}
	sql := func(s string) {
		t.Helper()
		if _, err := pg.sql(t.Context(), "app", s); err != nil {
			t.Fatal(err)
		}
	}

	// Snapshots of each database (the agent takes one of its own as it
	// starts), with captured changes between and after them, among them a
	// drop that detection records.
	sql("DROP TABLE pgbench_accounts, pgbench_branches, pgbench_history, pgbench_tellers") // only bulk here
	sql("CREATE TABLE orders (id int PRIMARY KEY, note text, at timestamptz DEFAULT now()); INSERT INTO orders (id, note) SELECT i, 'order ' || i FROM generate_series(1, 1000) i; CREATE TABLE invoices AS SELECT id, note FROM orders")
	mg.Mongosh(t, `const s = db.getSiblingDB("shop");
for (const c of ["orders", "invoices"]) s[c].insertMany(Array.from({length: 1000}, (_, i) => ({_id: i, note: "order " + i})))`)
	run("mkdir", "-p", "/tmp/golden")
	pentym("init", "--key", "env:K1", "--key", "env:K2", "--agent-key", "env:KA")
	for _, name := range goldenTargets {
		pentym("backup", name)
	}
	ended := make(chan string, 1)
	go func() {
		code, out, err := mg.ExecContext(context.Background(), append(slices.Clone(prefix), "sh", "-c", "echo $$ > /tmp/agent.pid; PENTYM_REPOSITORY__KEY=env:KA exec pentym agent")...)
		ended <- fmt.Sprintf("exit code %d, %v\n%s", code, err, out)
	}()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Minute); !ok(); time.Sleep(time.Second) {
			select {
			case how := <-ended:
				t.Fatalf("the agent ended by itself: %s", how)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %s after 3 minutes:\n%s\n%s\n%s", what, pentym("--json", "status"),
					pentym("--json", "events", "demo-pg"), pentym("--json", "events", "demo-mg"))
			}
		}
	}
	waitFor("capture", func() bool {
		var st statusReport
		if err := json.Unmarshal(pentym("--json", "status"), &st); err != nil {
			t.Fatal(err)
		}
		for _, ts := range st.Targets {
			if ts.Checkpoint == nil {
				// Something to capture.
				sql("INSERT INTO orders (id) SELECT max(id) + 1 FROM orders")
				mg.Mongosh(t, `db.getSiblingDB("shop").audit.insertOne({what: "waiting"}).acknowledged`)
				return false
			}
		}
		return len(st.Targets) == len(goldenTargets)
	})
	sql("UPDATE orders SET note = 'changed' WHERE id % 10 = 0")
	mg.Mongosh(t, `db.getSiblingDB("shop").orders.updateMany({_id: {$mod: [10, 0]}}, {$set: {note: "changed"}}).modifiedCount`)
	for _, name := range goldenTargets {
		pentym("backup", name)
	}
	sql("DROP TABLE invoices")
	mg.Mongosh(t, `db.getSiblingDB("shop").invoices.drop()`)
	sql("SELECT pg_switch_wal()")
	sql("INSERT INTO orders (id, note) VALUES (5000, 'after the drop')")
	mg.Mongosh(t, `db.getSiblingDB("shop").audit.insertOne({what: "after the drop"}).acknowledged`)
	waitFor("recorded drop", func() bool {
		return strings.Contains(string(pentym("--json", "events", "demo-pg")), "invoices") &&
			strings.Contains(string(pentym("--json", "events", "demo-mg")), "invoices")
	})
	run("sh", "-c", "kill -TERM $(cat /tmp/agent.pid)")
	if how := <-ended; !strings.HasPrefix(how, "exit code 0, <nil>") {
		t.Fatalf("the agent's graceful stop: %s", how)
	}
	var list struct {
		Snapshots []snapshotInfo `json:"snapshots"`
	}
	if err := json.Unmarshal(pentym("--json", "list"), &list); err != nil || len(list.Snapshots) < 4 {
		t.Fatalf("%d snapshots, %v; want at least 4", len(list.Snapshots), err)
	}
	pentym("pin", list.Snapshots[0].ID, "--reason", "kept for the golden repository")

	expected, err := json.MarshalIndent(readGolden(t, pentym), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	run("tar", "-C", "/tmp/golden", "--owner=0", "--group=0", "--numeric-owner", "--sort=name", "-cf", "/tmp/repo.tar", "repo")
	if err := os.MkdirAll(dest, 0o750); err != nil { // #nosec G703 -- the directory the developer named
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"repo.tar": mg.ReadFile(t, "/tmp/repo.tar"), "expected.json": append(expected, '\n')} {
		if err := os.WriteFile(filepath.Join(dest, name), b, 0o600); err != nil { // #nosec G703 -- the directory the developer named
			t.Fatal(err)
		}
		t.Logf("wrote %s: %d bytes", name, len(b))
	}
}
