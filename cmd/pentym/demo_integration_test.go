// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/testcontainers/testcontainers-go"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/mongodb"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres"
)

// The demo's secrets, by the environment variable the config names. None
// starts with PENTYM_, which would be read as a config override.
var demoSecrets = map[string]string{
	"DEMO_KEY1": "first demo passphrase", "DEMO_KEY2": "second demo passphrase", "DEMO_AGENT_KEY": "agent demo passphrase",
	"DEMO_PG_BACKUP": "pg-backup-pw", "DEMO_PG_REPL": "pg-repl-pw", "DEMO_PG_RESTORE": "pg-restore-pw",
	"DEMO_MG_BACKUP": "mg-backup-pw", "DEMO_MG_RESTORE": "mg-restore-pw",
}

// TestDemo (Build Order C35, PRD 11.2) runs the v1 demo as a user would,
// with the pentym binary: init, a first snapshot, the agent under a
// pgbench load and a MongoDB load; then a dropped table and a dropped
// collection, each alerted to Slack with the command that undoes it, and
// restored before the event while later writes stay; then status and
// verify. The script is testdata/demo/demo.txtar.
//
// The agent runs in the foreground of the script rather than as an
// installed service: installing one needs root and an init system, and
// the release pipeline tests that on every platform.
func TestDemo(t *testing.T) {
	bin := buildPentym(t)
	pg := demoPostgres(t)
	mg := demoMongoDB(t)
	slack := newFakeSlack(t)
	health := freeAddr(t)
	load := &demoLoad{pg: pg, mongoURI: mg.URI}
	t.Cleanup(load.stop)

	testscript.Run(t, testscript.Params{
		Dir:                 filepath.Join("testdata", "demo"),
		RequireExplicitExec: true,
		Setup: func(env *testscript.Env) error {
			env.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+env.Getenv("PATH"))
			// The docker side-instance provider needs the user's Docker
			// configuration.
			for _, k := range []string{"HOME", "DOCKER_HOST", "DOCKER_CONFIG"} {
				if v := os.Getenv(k); v != "" {
					env.Setenv(k, v)
				}
			}
			for k, v := range demoSecrets {
				env.Setenv(k, v)
			}
			env.Setenv("DEMO_SLACK_URL", slack.url)
			config := filepath.Join(env.WorkDir, "config.yaml")
			env.Setenv("PENTYM_CONFIG", config)
			return os.WriteFile(config, []byte(demoConfig(env.WorkDir, pg, mg, health)), 0o600)
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"pg":      pg.cmdSQL,
			"pgcount": pg.cmdCount,
			"mongo":   mg.cmdEval,
			"load":    load.cmd,
			"slack":   slack.cmdWait,
			"ready":   func(ts *testscript.TestScript, neg bool, args []string) { cmdReady(ts, neg, args, health) },
		},
	})
}

// buildPentym builds the binary the script runs.
func buildPentym(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "pentym")
	cmd := exec.Command("go", "build", "-o", bin, ".") // #nosec G204 -- builds this package
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")    // as released, and so it runs in any container
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// demoPG is the demo's Postgres server, with the database app holding
// pgbench's tables and pentym's roles.
type demoPG struct {
	*dbtest.Postgres
	cfg *pgconn.Config
}

func demoPostgres(t *testing.T, opts ...testcontainers.ContainerCustomizer) *demoPG {
	t.Helper()
	p := &demoPG{Postgres: dbtest.StartPostgres(t, dbtest.PostgresVersions()[0], opts...)}
	cfg, err := pgconn.ParseConfig(p.ConnString)
	if err != nil {
		t.Fatal(err)
	}
	p.cfg = cfg
	hba, err := p.sql(context.Background(), cfg.Database, "SELECT current_setting('hba_file')")
	if err != nil {
		t.Fatal(err)
	}
	p.Exec(t, "sh", "-c", "echo 'host replication all all scram-sha-256' >> "+hba)
	if _, err := p.sql(context.Background(), cfg.Database, "SELECT pg_reload_conf()"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.sql(context.Background(), cfg.Database, "CREATE DATABASE app"); err != nil {
		t.Fatal(err)
	}
	script, err := (&postgres.Engine{}).RoleScript(engine.RoleOptions{Database: "app", Passwords: map[string]string{
		engine.BackupRole: demoSecrets["DEMO_PG_BACKUP"], engine.ReplicationRole: demoSecrets["DEMO_PG_REPL"],
		engine.RestoreRole: demoSecrets["DEMO_PG_RESTORE"],
	}})
	if err != nil {
		t.Fatal(err)
	}
	p.Psql(t, script)
	p.Exec(t, "pgbench", "-i", "-q", "-s", "2", "-U", cfg.User, "app")
	return p
}

// sql runs SQL as the superuser in db and returns the first column of the
// last row.
func (p *demoPG) sql(ctx context.Context, db, sql string) (string, error) {
	cfg := p.cfg.Copy()
	cfg.Database = db
	conn, err := pgconn.ConnectConfig(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	res, err := conn.Exec(ctx, sql).ReadAll()
	if err != nil {
		return "", err
	}
	if len(res) > 0 && len(res[len(res)-1].Rows) > 0 {
		return string(res[len(res)-1].Rows[0][0]), nil
	}
	return "", nil
}

// cmdSQL is the script's pg command: pg <database> <sql>, printing the
// first column of the last row.
func (p *demoPG) cmdSQL(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: pg <database> <sql>")
	}
	out, err := p.sql(context.Background(), args[0], args[1])
	if err != nil {
		ts.Fatalf("%s: %v", args[1], err)
	}
	_, _ = fmt.Fprintln(ts.Stdout(), out)
}

// cmdCount is the script's pgcount command: pgcount <database> <pattern>
// prints the row count of the one table whose name is LIKE pattern, such
// as a restored table whose name ends in the day's date.
func (p *demoPG) cmdCount(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: pgcount <database> <table pattern>")
	}
	ctx := context.Background()
	names, err := p.sql(ctx, args[0], "SELECT string_agg(relname, ',') FROM pg_class WHERE relkind = 'r' AND relname LIKE "+quoteLiteral(args[1]))
	if err != nil {
		ts.Fatalf("%v", err)
	}
	if names == "" || strings.Contains(names, ",") {
		ts.Fatalf("tables like %s: %q, want exactly one", args[1], names)
	}
	n, err := p.sql(ctx, args[0], "SELECT count(*) FROM "+names)
	if err != nil {
		ts.Fatalf("%v", err)
	}
	_, _ = fmt.Fprintln(ts.Stdout(), n)
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// demoMG is the demo's MongoDB replica set, with pentym's users.
type demoMG struct{ *dbtest.MongoDB }

func demoMongoDB(t *testing.T, opts ...testcontainers.ContainerCustomizer) *demoMG {
	t.Helper()
	m := &demoMG{dbtest.StartMongoDB(t, dbtest.MongoDBVersions()[0], opts...)}
	script, err := (&mongodb.Engine{}).RoleScript(engine.RoleOptions{Passwords: map[string]string{
		engine.BackupRole: demoSecrets["DEMO_MG_BACKUP"], engine.RestoreRole: demoSecrets["DEMO_MG_RESTORE"],
	}})
	if err != nil {
		t.Fatal(err)
	}
	m.Mongosh(t, script)
	return m
}

// cmdEval is the script's mongo command: mongo <script>, run by mongosh
// as the root user, printing what it prints.
func (m *demoMG) cmdEval(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: mongo <script>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := m.MongoshContext(ctx, args[0])
	if err != nil {
		ts.Fatalf("%v", err)
	}
	_, _ = fmt.Fprint(ts.Stdout(), out)
}

// demoLoad is the demo's background load: pgbench in the Postgres
// container, and a writer inserting into shop.events.
type demoLoad struct {
	pg       *demoPG
	mongoURI string

	mu       sync.Mutex
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	mongoErr error // the first insert that failed; read after wg.Wait
}

// cmd is the script's load command: load start, which returns once both
// databases take the load's writes, or load stop, which fails if a write
// to MongoDB did.
func (l *demoLoad) cmd(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: load start|stop")
	}
	switch args[0] {
	case "start":
		if err := l.start(); err != nil {
			ts.Fatalf("start the load: %v", err)
		}
	case "stop":
		l.stop()
		if l.mongoErr != nil {
			ts.Fatalf("the MongoDB load: %v", l.mongoErr)
		}
	default:
		ts.Fatalf("usage: load start|stop")
	}
}

func (l *demoLoad) start() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancel != nil {
		return fmt.Errorf("the load already runs")
	}
	client, err := mongo.Connect(mopts.Client().ApplyURI(l.mongoURI))
	if err != nil {
		return err
	}
	events := client.Database("shop").Collection("events")
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	// pgbench at 20 transactions a second. Dropping pgbench_accounts
	// makes its clients fail and pgbench stop, as an application would, so
	// its end is an error only while the load starts.
	ended := make(chan error, 1)
	l.wg.Go(func() {
		code, out, err := l.pg.ExecContext(ctx, "pgbench", "-n", "-c", "2", "-R", "20", "-T", "86400", "-U", l.pg.cfg.User, "app")
		ended <- fmt.Errorf("pgbench ended: exit code %d, %v: %s", code, err, out)
	})
	l.wg.Go(func() {
		defer func() { _ = client.Disconnect(context.Background()) }()
		for i := 0; ctx.Err() == nil; i++ {
			_, err := events.InsertOne(ctx, bson.D{{Key: "n", Value: i}, {Key: "at", Value: time.Now()}})
			if err != nil && ctx.Err() == nil && l.mongoErr == nil {
				l.mongoErr = err
			}
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
	return l.waitWrites(ctx, events, ended)
}

// waitWrites returns once each database has at least 100 of the load's
// writes, about five seconds of it.
func (l *demoLoad) waitWrites(ctx context.Context, events *mongo.Collection, ended <-chan error) error {
	const want = 100
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		rows, err := l.pg.sql(ctx, "app", "SELECT count(*) FROM pgbench_history")
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(rows)
		if err != nil {
			return err
		}
		docs, err := events.CountDocuments(ctx, bson.D{})
		if err != nil {
			return err
		}
		if n >= want && docs >= want {
			return nil
		}
		select {
		case err := <-ended:
			return err
		case <-ctx.Done():
			return fmt.Errorf("after a minute the load wrote %d rows and %d documents, want %d of each", n, docs, want)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (l *demoLoad) stop() {
	l.mu.Lock()
	cancel := l.cancel
	l.cancel = nil
	l.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	// Ending the exec does not end pgbench in the container: end its
	// connections, so it exits.
	_, _ = l.pg.sql(context.Background(), l.pg.cfg.Database,
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'pgbench'")
	l.wg.Wait()
}

// fakeSlack is a Slack incoming webhook that keeps the messages posted.
type fakeSlack struct {
	url  string
	mu   sync.Mutex
	msgs []string
}

func newFakeSlack(t *testing.T) *fakeSlack {
	t.Helper()
	s := &fakeSlack{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			Text string `json:"text"`
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &m); err != nil {
			http.Error(w, "not JSON", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.msgs = append(s.msgs, m.Text)
		s.mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL + "/services/T000/B000/demo"
	return s
}

// cmdWait is the script's slack command: slack <regexp> waits up to two
// minutes for a message matching it and prints that message.
func (s *fakeSlack) cmdWait(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: slack <regexp>")
	}
	re, err := regexp.Compile(args[0])
	if err != nil {
		ts.Fatalf("%v", err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		s.mu.Lock()
		msgs := append([]string(nil), s.msgs...)
		s.mu.Unlock()
		for _, m := range msgs {
			if re.MatchString(m) {
				_, _ = fmt.Fprintln(ts.Stdout(), m)
				return
			}
		}
		if time.Now().After(deadline) {
			ts.Fatalf("no Slack message matched %q in 2 minutes; received:\n%s", args[0], strings.Join(msgs, "\n---\n"))
		}
		time.Sleep(time.Second)
	}
}

// cmdReady is the script's ready command: ready <target>... waits up to
// three minutes until the agent holds each target's capture lease and
// reports its capture lag, so capture runs.
func cmdReady(ts *testscript.TestScript, neg bool, args []string, health string) {
	if neg || len(args) == 0 {
		ts.Fatalf("usage: ready <target>...")
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		m := ""
		if resp, err := http.Get("http://" + health + "/metrics"); err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			m = string(b)
		}
		var missing []string
		for _, t := range args {
			if !strings.Contains(m, `pentym_lease_held{target="`+t+`"} 1`) || !strings.Contains(m, `pentym_capture_lag_seconds{target="`+t+`"}`) {
				missing = append(missing, t)
			}
		}
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			ts.Fatalf("capture is not running for %s after 3 minutes", strings.Join(missing, ", "))
		}
		time.Sleep(time.Second)
	}
}

// freeAddr is a loopback address with a port nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// demoConfig is the demo's config: an encrypted repository in the
// script's work directory, the two targets, Slack, and the agent's health
// port, with the side-instance providers and tools the integration tests
// use.
func demoConfig(work string, pg *demoPG, mg *demoMG, health string) string {
	return fmt.Sprintf(`repository:
  path: %q
  key: env:DEMO_AGENT_KEY
work_dir: %q
agent:
  health_listen: %s
notify:
  channels:
    team-slack:
      type: slack
      url: env:DEMO_SLACK_URL
`, filepath.Join(work, "repo"), filepath.Join(work, "work"), health) +
		toolsConfig() + "targets:\n" + pgTargetConfig(pg.addr()) + mgTargetConfig(mg.TargetURI)
}

// addr is the server's host:port.
func (p *demoPG) addr() string { return net.JoinHostPort(p.cfg.Host, strconv.Itoa(int(p.cfg.Port))) }

// toolsConfig is the config's side-instance providers and tools, from the
// environment variables every integration test uses.
func toolsConfig() string {
	out := ""
	if p := os.Getenv("PENTYM_TEST_PROVIDERS"); p != "" {
		out += "instance_provider: [" + p + "]\n"
	}
	tools := ""
	for _, t := range []struct{ engine, env string }{{"postgres", "PENTYM_TEST_POSTGRES_BIN"}, {"mongodb", "PENTYM_TEST_MONGODB_BIN"}} {
		if dir := os.Getenv(t.env); dir != "" {
			tools += fmt.Sprintf("  %s: [%q]\n", t.engine, dir)
		}
	}
	if tools != "" {
		out += "tools:\n" + tools
	}
	return out
}

// pgTargetConfig is the target demo-pg, reached at a host:port.
func pgTargetConfig(addr string) string {
	host, port, _ := net.SplitHostPort(addr)
	return fmt.Sprintf(`  demo-pg:
    engine: postgres
    host: %s
    port: %s
    database: app
    sslmode: disable
    fast_checkpoint: true
    credentials:
      backup: {user: %s, password: env:DEMO_PG_BACKUP}
      replication: {user: %s, password: env:DEMO_PG_REPL}
      restore: {user: %s, password: env:DEMO_PG_RESTORE}
`, host, port, engine.BackupRole, engine.ReplicationRole, engine.RestoreRole)
}

// mgTargetConfig is the target demo-mg, reached at a URI.
func mgTargetConfig(uri string) string {
	return fmt.Sprintf(`  demo-mg:
    engine: mongodb
    uri: %q
    credentials:
      backup: {user: %s, password: env:DEMO_MG_BACKUP}
      restore: {user: %s, password: env:DEMO_MG_RESTORE}
`, uri, engine.BackupRole, engine.RestoreRole)
}
