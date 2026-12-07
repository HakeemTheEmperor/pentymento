// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Env is what every scenario and tool shares during a run.
type Env struct {
	C     *Config
	Rec   *Recorder
	S3    *s3.Client
	Sec   Secrets
	Mongo *mongo.Client
	// MongoDocs is the current MongoDB dataset's document count.
	MongoDocs int
	// archive is the archive command each reference tool needs, by tool.
	archive map[string]string
	// logs is where long-running processes log.
	logs string
}

// Drop is the destructive operation a scenario undoes.
type Drop struct {
	// Before is the server's time just before it.
	Before time.Time
	// Object is the dropped table or db.collection.
	Object string
	// WAL is the Postgres WAL file that holds the drop.
	WAL string
}

// Options vary a tool's configuration.
type Options struct {
	// MaxRate caps pentym's base backups (targets.<name>.max_rate).
	MaxRate string
}

// Tool is one backup tool under test, for one engine at a time. Each
// repository lives under its own prefix in the bucket.
type Tool interface {
	Name() string
	// Prepare makes an empty repository under prefix.
	Prepare(ctx context.Context, e *Env, engine, prefix string, o Options) error
	// Backup takes one backup and measures it.
	Backup(ctx context.Context, e *Env, engine, prefix string) (Measure, error)
	// Protect brings the repository to where a later mistake can be
	// undone: pentym's agent capturing, a nightly dump, a base backup with
	// archiving, or PBM's backup with point-in-time recovery. stop ends
	// what keeps running.
	Protect(ctx context.Context, e *Env, engine, prefix string) (stop func() error, err error)
	// Ready waits until the log covering the drop is stored.
	Ready(ctx context.Context, e *Env, engine, prefix string, d Drop) error
	// Undo brings the dropped object back, as the tool can, and returns
	// when it can be queried.
	Undo(ctx context.Context, e *Env, engine, prefix string, d Drop) (Measure, error)
	// Cleanup removes what the tool left on the machine.
	Cleanup(ctx context.Context, e *Env, engine, prefix string) error
}

func toolByName(name string) Tool {
	switch name {
	case "pentym":
		return &pentymTool{}
	case "baseline":
		return &baselineTool{}
	case "pgbackrest":
		return &pgbackrestTool{}
	case "walg":
		return &walgTool{}
	case "pbm":
		return &pbmTool{}
	}
	return nil
}

// tmplData fills the configuration templates in bench/configs.
type tmplData struct {
	Bucket, Region, Endpoint, Prefix string
	PathStyle                        bool
	S3Host, Port                     string
	AccessKey, SecretKey             string
	Secrets, Work, PGBin, PGData     string
	Engine, MaxRate                  string
}

func (e *Env) tmpl(prefix string) tmplData {
	d := tmplData{Bucket: e.C.S3.Bucket, Region: e.C.S3.Region, Endpoint: e.C.S3.Endpoint, PathStyle: e.C.S3.PathStyle,
		Prefix: prefix, Secrets: e.Sec.Dir, Work: filepath.Join(e.C.Data, "bench", "work"), PGBin: e.C.PGBin,
		AccessKey: os.Getenv("AWS_ACCESS_KEY_ID"), SecretKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
		S3Host: "s3." + e.C.S3.Region + ".amazonaws.com"}
	if u, err := url.Parse(e.C.S3.Endpoint); err == nil && e.C.S3.Endpoint != "" {
		d.S3Host, d.Port = u.Hostname(), u.Port()
	}
	return d
}

// render fills a template from bench/configs into path, mode 0640, owned
// by owner (root:owner group, so the tool's user can read it).
func render(ctx context.Context, name, path, owner string, d tmplData) error {
	t, err := template.ParseFiles(filepath.Join("bench", "configs", name))
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- configuration directories
		return err
	}
	if err := os.WriteFile(path, b.Bytes(), 0o640); err != nil { // #nosec G306 -- readable by the tool's group
		return err
	}
	_, err = must(ctx, Cmd{Name: "chown", Args: []string{owner, path}})
	return err
}

// awsEnv passes the run's static AWS credentials, if any, to commands run
// as another user; on EC2 the instance role needs none.
func awsEnv() []string {
	var out []string
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_REGION"} {
		if v := os.Getenv(k); v != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func target(engine string) string {
	if engine == "postgres" {
		return "bench-pg"
	}
	return "bench-mg"
}

// ---- pentym ----

type pentymTool struct{}

func (*pentymTool) Name() string { return "pentym" }

func (t *pentymTool) cfg(e *Env, prefix string) string {
	return filepath.Join(e.C.Data, "bench", "cfg", strings.ReplaceAll(prefix, "/", "_")+".yaml")
}

func (t *pentymTool) cmd(e *Env, prefix string, full bool, args ...string) Cmd {
	env := awsEnv()
	if full {
		env = append(env, "PENTYM_REPOSITORY__KEY=file:"+e.Sec.path("full1"))
	}
	return Cmd{Name: e.C.Pentym, Args: append([]string{"--config", t.cfg(e, prefix)}, args...), User: "bench", Env: env}
}

func (t *pentymTool) Prepare(ctx context.Context, e *Env, engine, prefix string, o Options) error {
	d := e.tmpl(prefix)
	d.Engine, d.MaxRate = engine, o.MaxRate
	if err := render(ctx, "pentym.yaml.tmpl", t.cfg(e, prefix), "bench:bench", d); err != nil {
		return err
	}
	_, err := must(ctx, t.cmd(e, prefix, false, "init", "--key", "file:"+e.Sec.path("full1"), "--key", "file:"+e.Sec.path("full2"),
		"--agent-key", "file:"+e.Sec.path("agent")))
	return err
}

func (t *pentymTool) Backup(ctx context.Context, e *Env, engine, prefix string) (Measure, error) {
	_, m, err := run(ctx, t.cmd(e, prefix, false, "backup", target(engine)))
	return m, err
}

// metrics reads the agent's metrics from its health port.
func agentMetrics(ctx context.Context) string {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:9187/metrics", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// Protect starts the agent and waits until it holds the lease and has
// taken the base backup capture starts with, so the window is open.
func (t *pentymTool) Protect(ctx context.Context, e *Env, engine, prefix string) (func() error, error) {
	stop, err := start(ctx, t.cmd(e, prefix, false, "agent", "--log-format", "json"), filepath.Join(e.logs, strings.ReplaceAll(prefix, "/", "_")+"-agent.log"))
	if err != nil {
		return nil, err
	}
	err = waitFor(ctx, "the agent's first base backup", 12*time.Hour, 5*time.Second, func() error {
		m := agentMetrics(ctx)
		if !strings.Contains(m, `pentym_lease_held{target="`+target(engine)+`"} 1`) {
			return errors.New("the agent does not hold the capture lease yet")
		}
		if !strings.Contains(m, `pentym_last_success_timestamp_seconds{job="backup"`) {
			return errors.New("no base backup has finished yet")
		}
		return nil
	})
	if err != nil {
		_ = stop()
		return nil, err
	}
	return stop, nil
}

type eventList struct {
	Events []struct {
		Number int    `json:"number"`
		Type   string `json:"type"`
		Object string `json:"object"`
	} `json:"events"`
}

func (t *pentymTool) event(ctx context.Context, e *Env, engine, prefix string, d Drop) (int, error) {
	out, err := must(ctx, t.cmd(e, prefix, false, "--json", "events", target(engine)))
	if err != nil {
		return 0, err
	}
	var l eventList
	if err := json.Unmarshal([]byte(out), &l); err != nil {
		return 0, fmt.Errorf("pentym events printed something other than its JSON (%w): %s", err, tail(out, 300))
	}
	for _, ev := range l.Events {
		if strings.HasSuffix(ev.Object, d.Object) || strings.HasPrefix(ev.Object, "public."+d.Object+" ") {
			return ev.Number, nil
		}
	}
	return 0, fmt.Errorf("none of the %d events listed so far is the drop of %s", len(l.Events), d.Object)
}

func (t *pentymTool) Ready(ctx context.Context, e *Env, engine, prefix string, d Drop) error {
	return waitFor(ctx, "pentym's event for the drop", e.C.Scale.ReadyLimit, 5*time.Second, func() error {
		_, err := t.event(ctx, e, engine, prefix, d)
		return err
	})
}

func (t *pentymTool) Undo(ctx context.Context, e *Env, engine, prefix string, d Drop) (Measure, error) {
	n, err := t.event(ctx, e, engine, prefix, d)
	if err != nil {
		return Measure{}, err
	}
	_, m, err := run(ctx, t.cmd(e, prefix, true, "restore", target(engine), "--before-event", fmt.Sprint(n)))
	return m, err
}

func (t *pentymTool) Cleanup(ctx context.Context, e *Env, engine, prefix string) error {
	_ = os.Remove(t.cfg(e, prefix))
	if engine == "postgres" {
		// A slot left behind would keep WAL forever.
		_, err := psql(ctx, "postgres", "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name LIKE 'pentym_%' AND NOT active")
		return err
	}
	return nil
}

// ---- baseline: pg_dump or mongodump, gzip, upload ----

type baselineTool struct{ n int }

func (*baselineTool) Name() string { return "baseline" }

func (*baselineTool) Prepare(context.Context, *Env, string, string, Options) error { return nil }

func (t *baselineTool) key(prefix string, n int) string {
	return fmt.Sprintf("%s/dump-%04d.gz", prefix, n)
}

func mongodumpConfig(e *Env) (string, error) {
	pw, err := e.Sec.read(e.Sec.RootDir, "mongo-root")
	if err != nil {
		return "", err
	}
	path := filepath.Join(e.Sec.RootDir, "mongotools.yaml")
	return path, os.WriteFile(path, []byte("password: "+pw+"\n"), 0o600)
}

const mongoToolsURI = "mongodb://root@127.0.0.1:27017/?authSource=admin&directConnection=true"

// Backup streams a dump through gzip to the bucket, as cron would: the
// measured pipeline is the dump, gzip and the upload together.
func (t *baselineTool) Backup(ctx context.Context, e *Env, engine, prefix string) (Measure, error) {
	t.n++
	up := fmt.Sprintf("%s upload -key %s", e.C.Self, t.key(prefix, t.n))
	var script string
	if engine == "postgres" {
		script = "runuser -u postgres -- pg_dump -d bench | gzip | " + up
	} else {
		cfg, err := mongodumpConfig(e)
		if err != nil {
			return Measure{}, err
		}
		script = fmt.Sprintf("mongodump --quiet --uri %q --config %s --archive | gzip | %s", mongoToolsURI, cfg, up)
	}
	_, m, err := run(ctx, Cmd{Name: script, Shell: true})
	return m, err
}

// Protect takes the night's dump: the baseline's protection is its last
// dump.
func (t *baselineTool) Protect(ctx context.Context, e *Env, engine, prefix string) (func() error, error) {
	_, err := t.Backup(ctx, e, engine, prefix)
	return func() error { return nil }, err
}

func (*baselineTool) Ready(context.Context, *Env, string, string, Drop) error { return nil }

// Undo restores the whole last dump into a new database: everything
// written since the dump is lost.
func (t *baselineTool) Undo(ctx context.Context, e *Env, engine, prefix string, _ Drop) (Measure, error) {
	down := fmt.Sprintf("%s download -key %s", e.C.Self, t.key(prefix, t.n))
	var script string
	if engine == "postgres" {
		if _, err := psql(ctx, "postgres", "DROP DATABASE IF EXISTS bench_restore"); err != nil {
			return Measure{}, err
		}
		script = down + " | gunzip | runuser -u postgres -- bash -c 'createdb bench_restore && psql -X -q -v ON_ERROR_STOP=1 -d bench_restore >/dev/null'"
	} else {
		cfg, err := mongodumpConfig(e)
		if err != nil {
			return Measure{}, err
		}
		// The dump holds every database but local, admin too (users, and
		// PBM's own collections): restore only ycsb, so --drop cannot roll
		// those back to the time of the dump.
		script = fmt.Sprintf("%s | gunzip | mongorestore --quiet --uri %q --config %s --archive --drop --nsInclude 'ycsb.*' --nsFrom 'ycsb.*' --nsTo 'ycsb_restore.*'", down, mongoToolsURI, cfg)
	}
	_, m, err := run(ctx, Cmd{Name: script, Shell: true})
	return m, err
}

func (t *baselineTool) Cleanup(ctx context.Context, e *Env, engine, _ string) error {
	t.n = 0
	if engine == "postgres" {
		_, err := psql(ctx, "postgres", "DROP DATABASE IF EXISTS bench_restore")
		return err
	}
	if e.Mongo != nil {
		return e.Mongo.Database("ycsb_restore").Drop(ctx)
	}
	return nil
}

// ---- pgBackRest ----

type pgbackrestTool struct{ backups int }

func (*pgbackrestTool) Name() string { return "pgbackrest" }

func (t *pgbackrestTool) Prepare(ctx context.Context, e *Env, _, prefix string, _ Options) error {
	t.backups = 0
	d := e.tmpl(prefix)
	data, err := pgDataDir(ctx)
	if err != nil {
		return err
	}
	d.PGData = data
	if err := render(ctx, "pgbackrest.conf.tmpl", "/etc/pgbackrest/pgbackrest.conf", "root:postgres", d); err != nil {
		return err
	}
	for _, dir := range []string{"/var/spool/pgbackrest", "/var/log/pgbackrest", "/var/lib/pgbackrest"} {
		if _, err := must(ctx, Cmd{Name: "install", Args: []string{"-d", "-o", "postgres", "-g", "postgres", dir}}); err != nil {
			return err
		}
	}
	e.archive["pgbackrest"] = "pgbackrest --stanza=bench archive-push %p"
	if err := setArchiveCommand(ctx, archiveCommands(e)); err != nil {
		return err
	}
	_, err = must(ctx, Cmd{Name: "pgbackrest", Args: []string{"--stanza=bench", "stanza-create"}, User: "postgres"})
	return err
}

// Backup takes a full backup first, then incremental ones, as the user
// guide's daily schedule does.
func (t *pgbackrestTool) Backup(ctx context.Context, _ *Env, _, _ string) (Measure, error) {
	typ := "incr"
	if t.backups == 0 {
		typ = "full"
	}
	_, m, err := run(ctx, Cmd{Name: "pgbackrest", Args: []string{"--stanza=bench", "--type=" + typ, "backup"}, User: "postgres"})
	if err == nil {
		t.backups++
	}
	return m, err
}

func (t *pgbackrestTool) Protect(ctx context.Context, e *Env, engine, prefix string) (func() error, error) {
	_, err := t.Backup(ctx, e, engine, prefix)
	return func() error { return nil }, err
}

// Ready switches WAL and waits until the segment holding the drop is
// archived.
func (*pgbackrestTool) Ready(ctx context.Context, e *Env, _, _ string, d Drop) error {
	return waitArchived(ctx, d, e.C.Scale.ReadyLimit)
}

// Undo restores into a second cluster beside the live one. The restore
// deletes the stanza's spool path before it starts, so it gets its own:
// the live cluster's asynchronous archive-push is still writing to the
// configured one, and the deletion fails with "Directory not empty" when
// a file arrives during it.
func (t *pgbackrestTool) Undo(ctx context.Context, e *Env, _, _ string, d Drop) (Measure, error) {
	dir := filepath.Join(e.C.Data, "pgrestore")
	spool := filepath.Join(e.C.Data, "pgrestore-spool")
	stopRestoredPG(ctx, e.C.PGBin, dir)
	_ = os.RemoveAll(spool)
	for _, p := range []string{dir, spool} {
		if _, err := must(ctx, Cmd{Name: "install", Args: []string{"-d", "-m", "0700", "-o", "postgres", "-g", "postgres", p}}); err != nil {
			return Measure{}, err
		}
	}
	defer func() {
		stopRestoredPG(context.WithoutCancel(ctx), e.C.PGBin, dir)
		_ = os.RemoveAll(spool)
	}()
	begin := time.Now()
	_, m, err := run(ctx, Cmd{Name: "pgbackrest", Args: []string{"--stanza=bench", "--pg1-path=" + dir, "--spool-path=" + spool, "--type=time",
		"--target=" + d.Before.UTC().Format("2006-01-02 15:04:05.000000+00"), "--target-action=promote", "--archive-mode=off", "restore"}, User: "postgres"})
	if err != nil {
		return m, err
	}
	if err := startRestoredPG(ctx, e.C.PGBin, dir, nil, d.Object, e.C.Scale.UndoLimit); err != nil {
		return m, err
	}
	m.Seconds = time.Since(begin).Seconds()
	return m, nil
}

func (*pgbackrestTool) Cleanup(ctx context.Context, e *Env, _, _ string) error {
	delete(e.archive, "pgbackrest")
	return setArchiveCommand(ctx, archiveCommands(e))
}

// ---- WAL-G ----

type walgTool struct{ backups int }

func (*walgTool) Name() string { return "walg" }

const walgWrapper = "/usr/local/bin/walg-bench"

func (t *walgTool) Prepare(ctx context.Context, e *Env, _, prefix string, _ Options) error {
	t.backups = 0
	if err := render(ctx, "walg.env.tmpl", "/etc/wal-g/bench.env", "root:postgres", e.tmpl(prefix)); err != nil {
		return err
	}
	wrapper := "#!/bin/sh\n# WAL-G with the benchmark's settings (bench/configs/walg.env.tmpl).\nset -a\n. /etc/wal-g/bench.env\nset +a\nexec /usr/local/bin/wal-g \"$@\"\n"
	if err := os.WriteFile(walgWrapper, []byte(wrapper), 0o755); err != nil { // #nosec G306 -- a command
		return err
	}
	e.archive["walg"] = walgWrapper + " wal-push %p"
	return setArchiveCommand(ctx, archiveCommands(e))
}

// Backup pushes a backup: full first, then deltas, up to six steps.
func (t *walgTool) Backup(ctx context.Context, _ *Env, _, _ string) (Measure, error) {
	data, err := pgDataDir(ctx)
	if err != nil {
		return Measure{}, err
	}
	_, m, err := run(ctx, Cmd{Name: walgWrapper, Args: []string{"backup-push", data}, User: "postgres"})
	if err == nil {
		t.backups++
	}
	return m, err
}

func (t *walgTool) Protect(ctx context.Context, e *Env, engine, prefix string) (func() error, error) {
	_, err := t.Backup(ctx, e, engine, prefix)
	return func() error { return nil }, err
}

func (*walgTool) Ready(ctx context.Context, e *Env, _, _ string, d Drop) error {
	return waitArchived(ctx, d, e.C.Scale.ReadyLimit)
}

func (t *walgTool) Undo(ctx context.Context, e *Env, _, _ string, d Drop) (Measure, error) {
	dir := filepath.Join(e.C.Data, "pgrestore")
	stopRestoredPG(ctx, e.C.PGBin, dir)
	if _, err := must(ctx, Cmd{Name: "install", Args: []string{"-d", "-m", "0700", "-o", "postgres", "-g", "postgres", dir}}); err != nil {
		return Measure{}, err
	}
	defer stopRestoredPG(context.WithoutCancel(ctx), e.C.PGBin, dir)
	begin := time.Now()
	_, m, err := run(ctx, Cmd{Name: walgWrapper, Args: []string{"backup-fetch", dir, "LATEST"}, User: "postgres"})
	if err != nil {
		return m, err
	}
	if err := writeAs(ctx, "postgres", filepath.Join(dir, "recovery.signal"), ""); err != nil {
		return m, err
	}
	rec := []string{"restore_command = '" + walgWrapper + " wal-fetch %f %p'",
		"recovery_target_time = '" + d.Before.UTC().Format("2006-01-02 15:04:05.000000+00") + "'", "recovery_target_action = 'promote'"}
	if err := startRestoredPG(ctx, e.C.PGBin, dir, rec, d.Object, e.C.Scale.UndoLimit); err != nil {
		return m, err
	}
	m.Seconds = time.Since(begin).Seconds()
	return m, nil
}

func (*walgTool) Cleanup(ctx context.Context, e *Env, _, _ string) error {
	delete(e.archive, "walg")
	return setArchiveCommand(ctx, archiveCommands(e))
}

// archiveCommands are the reference tools' archive commands, in a fixed
// order.
func archiveCommands(e *Env) []string {
	var out []string
	for _, n := range []string{"pgbackrest", "walg"} {
		if c, ok := e.archive[n]; ok {
			out = append(out, c)
		}
	}
	return out
}

// waitArchived waits until the archive holds the WAL file with the drop.
// While it does not, it asks Postgres to switch WAL files, which does
// nothing once the drop's file is complete and nothing was written
// since, so a file left open on an idle server still gets archived.
func waitArchived(ctx context.Context, d Drop, limit time.Duration) error {
	if d.WAL == "" {
		return errors.New("the drop's WAL file is unknown")
	}
	return waitFor(ctx, "WAL "+d.WAL+" to be archived", limit, 2*time.Second, func() error {
		st, err := psql(ctx, "postgres", "SELECT coalesce(last_archived_wal, '') || ' ' || failed_count || ' ' || coalesce(last_failed_wal, '') FROM pg_stat_archiver")
		if err != nil {
			return err
		}
		f := strings.Fields(st)
		if len(f) > 0 && f[0] >= d.WAL && len(f[0]) == len(d.WAL) {
			return nil
		}
		if _, err := psql(ctx, "postgres", "SELECT pg_switch_wal()"); err != nil {
			return err
		}
		return fmt.Errorf("archiver (last archived, failures, last failed): %s", st)
	})
}

// ---- Percona Backup for MongoDB ----

type pbmTool struct{}

func (*pbmTool) Name() string { return "pbm" }

func (t *pbmTool) cmd(e *Env, args ...string) (Cmd, error) {
	pw, err := e.Sec.read(e.Sec.RootDir, "mongo-pbm")
	if err != nil {
		return Cmd{}, err
	}
	return Cmd{Name: "pbm", Args: args, Env: []string{"PBM_MONGODB_URI=mongodb://pbmuser:" + pw + "@127.0.0.1:27017/?authSource=admin&replicaSet=rs0"}}, nil
}

func (t *pbmTool) run(ctx context.Context, e *Env, args ...string) (string, Measure, error) {
	c, err := t.cmd(e, args...)
	if err != nil {
		return "", Measure{}, err
	}
	return run(ctx, c)
}

func (t *pbmTool) Prepare(ctx context.Context, e *Env, _, prefix string, _ Options) error {
	path := filepath.Join(e.Sec.RootDir, "pbm.yaml")
	if err := render(ctx, "pbm.yaml.tmpl", path, "root:root", e.tmpl(prefix)); err != nil {
		return err
	}
	// A new storage makes pbm resync from it, and pbm config returns
	// before the resync ends unless told to wait; a backup sent while it
	// runs is refused as "another operation in progress".
	if _, _, err := t.run(ctx, e, "config", "--file", path, "--wait"); err != nil {
		return err
	}
	// pbm-agent offers itself for a backup only once its own check has
	// found the storage working, and it checks every few seconds: a backup
	// sent before that finds no node to run it, and stays "starting". The
	// resync's lock must be gone too.
	return waitFor(ctx, "pbm-agent to find the storage working and go idle", e.C.Scale.ReadyLimit, 2*time.Second, func() error {
		out, _, err := t.run(ctx, e, "status", "--out=json")
		if err != nil {
			return err
		}
		if err := pbmNodesOK(out); err != nil {
			return err
		}
		op, err := pbmRunning(out)
		if err != nil {
			return err
		}
		if op != "" {
			return fmt.Errorf("pbm status shows a %s running", op)
		}
		return nil
	})
}

// pbmNodesOK reports, from pbm status --out=json, why any replica set
// member's agent is not ready for a backup, or nil when every one is.
func pbmNodesOK(statusJSON string) error {
	var st struct {
		Cluster []struct {
			RS    string `json:"rs"`
			Nodes []struct {
				Host   string   `json:"host"`
				OK     bool     `json:"ok"`
				Errors []string `json:"errors"`
			} `json:"nodes"`
		} `json:"cluster"`
	}
	if err := json.Unmarshal([]byte(statusJSON), &st); err != nil {
		return fmt.Errorf("pbm status printed something other than its JSON (%w): %s", err, tail(statusJSON, 300))
	}
	var bad []string
	nodes := 0
	for _, rs := range st.Cluster {
		for _, n := range rs.Nodes {
			nodes++
			if !n.OK {
				bad = append(bad, fmt.Sprintf("%s/%s: %s", rs.RS, n.Host, strings.Join(n.Errors, "; ")))
			}
		}
	}
	switch {
	case nodes == 0:
		return errors.New("pbm status lists no replica set members")
	case len(bad) > 0:
		return fmt.Errorf("not ready: %s", strings.Join(bad, ", "))
	}
	return nil
}

// Backup takes a logical backup. The work happens in pbm-agent, so its
// memory is sampled while it runs. pbm sends the backup to the agent and
// then only waits, so ending pbm leaves the backup running: when ctx ends
// it, the backup is cancelled too, before the next measurement starts.
func (t *pbmTool) Backup(ctx context.Context, e *Env, _, _ string) (Measure, error) {
	s := sampleRSS(ctx, "pbm-agent")
	_, m, err := t.run(ctx, e, "backup", "--wait")
	m.PeakRSS = s.Peak()
	if err != nil && ctx.Err() != nil {
		if cerr := t.cancelBackup(context.WithoutCancel(ctx), e); cerr != nil {
			logf("pbm: cancelling the interrupted backup: %v", cerr)
		}
	}
	return m, err
}

// cancelBackup cancels PBM's running backup and waits until it stops.
func (t *pbmTool) cancelBackup(ctx context.Context, e *Env) error {
	if _, _, err := t.run(ctx, e, "cancel-backup"); err != nil {
		return err
	}
	return waitFor(ctx, "PBM's cancelled backup to stop", e.C.Scale.ReadyLimit, 2*time.Second, func() error {
		out, _, err := t.run(ctx, e, "status", "--out=json")
		if err != nil {
			return err
		}
		op, err := pbmRunning(out)
		if err != nil {
			return err
		}
		if op == "backup" {
			return errors.New("pbm status still shows a backup running")
		}
		return nil
	})
}

// pbmRunning is the type of the operation pbm status --out=json shows
// running ("backup", "restore"…), or "" when none is.
func pbmRunning(statusJSON string) (string, error) {
	var st struct {
		Running struct {
			Type string `json:"type"`
		} `json:"running"`
	}
	if err := json.Unmarshal([]byte(statusJSON), &st); err != nil {
		return "", fmt.Errorf("pbm status printed something other than its JSON (%w): %s", err, tail(statusJSON, 300))
	}
	return st.Running.Type, nil
}

func (t *pbmTool) Protect(ctx context.Context, e *Env, engine, prefix string) (func() error, error) {
	if _, err := t.Backup(ctx, e, engine, prefix); err != nil {
		return nil, err
	}
	if _, _, err := t.run(ctx, e, "config", "--set", "pitr.enabled=true"); err != nil {
		return nil, err
	}
	return func() error {
		_, _, err := t.run(context.WithoutCancel(ctx), e, "config", "--set", "pitr.enabled=false")
		return err
	}, nil
}

// Ready waits until PBM's saved oplog reaches past the drop.
func (t *pbmTool) Ready(ctx context.Context, e *Env, _, _ string, d Drop) error {
	return waitFor(ctx, "PBM's point-in-time range to cover the drop", e.C.Scale.ReadyLimit, 10*time.Second, func() error {
		out, _, err := t.run(ctx, e, "status", "--out=json")
		if err != nil {
			return err
		}
		if !pbmCovers(out, d.Before) {
			return errors.New("no point-in-time range covers the drop yet")
		}
		return nil
	})
}

// pbmCovers reports whether pbm status --out=json shows a point-in-time
// range reaching past t.
func pbmCovers(statusJSON string, t time.Time) bool {
	var st struct {
		Backups struct {
			PITR struct {
				Ranges []struct {
					Range struct {
						Start int64 `json:"start"`
						End   int64 `json:"end"`
					} `json:"range"`
				} `json:"pitrChunks"`
			} `json:"pitrChunks"`
		} `json:"backups"`
	}
	if json.Unmarshal([]byte(statusJSON), &st) != nil {
		return false
	}
	for _, r := range st.Backups.PITR.Ranges {
		if r.Range.Start <= t.Unix() && r.Range.End > t.Unix() {
			return true
		}
	}
	return false
}

// Undo restores the whole replica set in place to just before the drop.
func (t *pbmTool) Undo(ctx context.Context, e *Env, _, _ string, d Drop) (Measure, error) {
	if _, _, err := t.run(ctx, e, "config", "--set", "pitr.enabled=false"); err != nil {
		return Measure{}, err
	}
	// --yes: without it pbm asks for confirmation, reads no answer, and
	// cancels the restore with exit status 0.
	out, m, err := t.run(ctx, e, "restore", "--time="+d.Before.UTC().Format("2006-01-02T15:04:05"), "--wait", "--yes")
	if err != nil {
		return m, err
	}
	// pbm has returned success without restoring anything: the dropped
	// collection must be back.
	names, err := e.Mongo.Database(mongoDB).ListCollectionNames(ctx, map[string]any{"name": mongoColl})
	if err != nil {
		return m, err
	}
	if len(names) == 0 {
		return m, fmt.Errorf("pbm restore finished, but %s is not back; pbm printed: %s", d.Object, tail(out, 1000))
	}
	return m, nil
}

func (t *pbmTool) Cleanup(ctx context.Context, e *Env, _, _ string) error {
	_, _, err := t.run(ctx, e, "config", "--set", "pitr.enabled=false")
	return err
}
