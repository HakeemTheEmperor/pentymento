// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"
)

// rig runs the pentym binary, with its own config and work directory, for
// the chaos and soak tests.
type rig struct {
	bin, dir string
	env      []string
	health   string // the agent's health address
	agentKey string // the key slot the agent unlocks with
}

// newRig writes a config from its repository section's lines, its agent
// section's extra lines and the rest, and initialises the repository.
// extraEnv adds secrets the config names.
func newRig(t *testing.T, bin, repository, agentLines, rest string, extraEnv ...string) *rig {
	t.Helper()
	r := &rig{bin: bin, dir: t.TempDir(), health: freeAddr(t), agentKey: "env:DEMO_AGENT_KEY"}
	cfg := "repository:\n" + repository + "  key: env:DEMO_KEY1\n" +
		"work_dir: " + strconv.Quote(filepath.Join(r.dir, "work")) + "\n" +
		"agent:\n  health_listen: " + r.health + "\n" + agentLines + toolsConfig() + rest
	config := filepath.Join(r.dir, "config.yaml")
	if err := os.WriteFile(config, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	r.env = append([]string{"PENTYM_CONFIG=" + config}, extraEnv...)
	// The docker side-instance provider needs the user's Docker
	// configuration.
	for _, k := range []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONFIG"} {
		if v := os.Getenv(k); v != "" {
			r.env = append(r.env, k+"="+v)
		}
	}
	for k, v := range demoSecrets {
		r.env = append(r.env, k+"="+v)
	}
	r.must(t, "init", "--key", "env:DEMO_KEY1", "--key", "env:DEMO_KEY2", "--agent-key", "env:DEMO_AGENT_KEY")
	return r
}

// command is pentym with args, its output going to the buffers returned.
func (r *rig) command(args ...string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	cmd = exec.Command(r.bin, args...) // #nosec G204 -- the binary this test built
	cmd.Dir, cmd.Env = r.dir, r.env
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// A killed pentym's children, such as mongodump, may hold these pipes
	// a moment longer: do not wait for them long.
	cmd.WaitDelay = 10 * time.Second
	return cmd, stdout, stderr
}

// hangLimit is how long any one command may take before it counts as
// hanging.
const hangLimit = 10 * time.Minute

// run runs pentym to its end and returns its exit code and output. A
// command that hangs fails the test, with its goroutines.
func (r *rig) run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd, out, errs := r.command(args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	hung := time.AfterFunc(hangLimit, func() { _ = cmd.Process.Signal(syscall.SIGQUIT) })
	code = exitCode(t, cmd.Wait())
	if !hung.Stop() {
		t.Fatalf("pentym %s hung for %s\n%s", strings.Join(args, " "), hangLimit, errs)
	}
	return code, out.String(), errs.String()
}

// must is run for a command that has to succeed; it returns stdout.
func (r *rig) must(t *testing.T, args ...string) string {
	t.Helper()
	code, stdout, stderr := r.run(t, args...)
	if code != 0 {
		t.Fatalf("pentym %s: exit code %d\n%s\n%s", strings.Join(args, " "), code, stdout, stderr)
	}
	return stdout
}

// exitCode is the exit code of a finished command: -1 when a signal ended
// it.
func exitCode(t *testing.T, err error) int {
	t.Helper()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	t.Fatal(err)
	return 0
}

// check reads the whole repository, which must have no problem.
func (r *rig) check(t *testing.T, when string) {
	t.Helper()
	code, stdout, stderr := r.run(t, "--json", "check", "--full")
	if code != 0 {
		t.Fatalf("check --full %s: exit code %d\n%s\n%s", when, code, stdout, stderr)
	}
}

// snapshots lists the snapshot IDs of each target, oldest first.
func (r *rig) snapshots(t *testing.T) map[string][]string {
	t.Helper()
	var list struct {
		Snapshots []snapshotInfo `json:"snapshots"`
	}
	out := r.must(t, "--json", "list")
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("list --json: %v\n%s", err, out)
	}
	slices.SortFunc(list.Snapshots, func(a, b snapshotInfo) int { return a.End.Compare(b.End) })
	ids := map[string][]string{}
	for _, s := range list.Snapshots {
		ids[s.Target] = append(ids[s.Target], s.ID)
	}
	return ids
}

// status is what status says about every target.
func (r *rig) status(t *testing.T) []targetStatusReport {
	t.Helper()
	var rep statusReport
	out := r.must(t, "--json", "status")
	if err := json.Unmarshal([]byte(out), &rep); err != nil || len(rep.Targets) == 0 {
		t.Fatalf("status --json: %v\n%s", err, out)
	}
	return rep.Targets
}

// restore runs pentym restore with --json and returns its report.
func (r *rig) restore(t *testing.T, args ...string) restoreReport {
	t.Helper()
	var rep restoreReport
	out := r.must(t, append([]string{"--json", "restore"}, args...)...)
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("restore --json: %v\n%s", err, out)
	}
	return rep
}

// noGaps checks that every target's captured log is unbroken.
func (r *rig) noGaps(t *testing.T) {
	t.Helper()
	for _, ts := range r.status(t) {
		if !ts.Window.PITR || len(ts.Gaps) != 0 || ts.Window.Break != "" {
			t.Errorf("%s: window %+v, gaps %+v; want an unbroken window", ts.Name, ts.Window, ts.Gaps)
		}
	}
}

// agentProc is a running pentym agent.
type agentProc struct {
	cmd  *exec.Cmd
	log  *lockedBuffer
	done chan struct{} // closed once it ended
	err  error         // its end, after done
}

// lockedBuffer keeps what a process writes, for reading while it runs.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// tail is the last n bytes.
func (b *lockedBuffer) tail(n int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.b.Bytes()
	return string(s[max(0, len(s)-n):])
}

func (r *rig) startAgent(t *testing.T) *agentProc {
	t.Helper()
	cmd, _, _ := r.command("agent")
	cmd.Env = append(slices.Clone(r.env), "PENTYM_REPOSITORY__KEY="+r.agentKey)
	a := &agentProc{cmd: cmd, log: &lockedBuffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = a.log, a.log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		a.err = cmd.Wait()
		close(a.done)
	}()
	t.Cleanup(a.kill)
	return a
}

// running fails the test if the agent has ended.
func (a *agentProc) running(t *testing.T) {
	t.Helper()
	select {
	case <-a.done:
		t.Fatalf("the agent ended by itself: %v\n%s", a.err, a.log.tail(8000))
	default:
	}
}

// kill ends the agent with SIGKILL.
func (a *agentProc) kill() {
	_ = a.cmd.Process.Kill()
	<-a.done
}

// stop ends the agent as a service manager does; it must finish cleanly.
func (a *agentProc) stop(t *testing.T) {
	t.Helper()
	a.running(t)
	_ = a.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-a.done:
	case <-time.After(time.Minute):
		_ = a.cmd.Process.Signal(syscall.SIGQUIT)
		<-a.done
		t.Fatalf("the agent did not stop within a minute\n%s", a.log.tail(30000))
	}
	if code := exitCode(t, a.err); code != 0 {
		t.Fatalf("the agent's graceful stop: exit code %d\n%s", code, a.log.tail(8000))
	}
}

// metrics reads the agent's metrics, keyed by name and labels as they are
// written; empty while it does not answer.
func (r *rig) metrics() map[string]float64 {
	out := map[string]float64{}
	client := http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get("http://" + r.health + "/metrics")
	if err != nil {
		return out
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return out
	}
	for line := range strings.Lines(string(b)) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if v, err := strconv.ParseFloat(value, 64); ok && err == nil {
			out[name] = v
		}
	}
	return out
}

func leaseMetric(target string) string { return `pentym_lease_held{target="` + target + `"}` }
func lagMetric(target string) string   { return `pentym_capture_lag_seconds{target="` + target + `"}` }

// maxLag is the capture lag, in seconds, up to which a target counts as
// keeping up: a partial segment is stored every 10 seconds, and the lag is
// measured some seconds later.
const maxLag = 60

// waitCapture waits until the agent holds every target's lease and lags
// at most maxLag, and returns how long that took.
func (r *rig) waitCapture(t *testing.T, a *agentProc, limit time.Duration, targets ...string) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		a.running(t)
		m := r.metrics()
		var behind []string
		for _, name := range targets {
			lag, ok := m[lagMetric(name)]
			if m[leaseMetric(name)] != 1 || !ok || lag > maxLag {
				behind = append(behind, fmt.Sprintf("%s: lease %v, lag %v s", name, m[leaseMetric(name)], lag))
			}
		}
		if len(behind) == 0 {
			return time.Since(start)
		}
		if time.Since(start) > limit {
			t.Fatalf("after %s capture has not caught up: %s\n%s", limit, strings.Join(behind, "; "), a.log.tail(20000))
		}
		time.Sleep(time.Second)
	}
}

// demoEvents is the collection the load writes to.
func demoEvents(t *testing.T, uri string) *mongo.Collection {
	t.Helper()
	client, err := mongo.Connect(mopts.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	return client.Database("shop").Collection("events")
}

// restorePoint is a moment after the load stopped, with how much the load
// had written by then.
type restorePoint struct {
	lsn  string
	at   time.Time
	rows string
	docs int64
}

// markRestorePoint records what the stopped load wrote, writes something
// more to both databases, and waits until the agent has stored that too,
// so the point lies inside the captured logs.
func (r *rig) markRestorePoint(t *testing.T, pg *demoPG, events *mongo.Collection) restorePoint {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var p restorePoint
	var err error
	if p.rows, err = pg.sql(ctx, "app", "SELECT count(*) FROM pgbench_history"); err != nil {
		t.Fatal(err)
	}
	if p.docs, err = events.CountDocuments(ctx, bson.D{}); err != nil {
		t.Fatal(err)
	}
	if p.lsn, err = pg.sql(ctx, "app", "SELECT pg_current_wal_insert_lsn()"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // the oplog counts in whole seconds
	p.at = time.Now()
	time.Sleep(2 * time.Second)
	if _, err := pg.sql(ctx, "app", "CREATE TABLE after_the_load (n int); INSERT INTO after_the_load VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Database().Collection("after_the_load").InsertOne(ctx, bson.D{{Key: "n", Value: 1}}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		st := r.status(t)
		if !slices.ContainsFunc(st, func(ts targetStatusReport) bool { return !ts.Window.End.After(p.at) }) {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("two minutes after the load stopped, its end at %s is not stored: %+v", p.at, st)
		}
	}
}

// restoreAndCompare restores the load's table and collection to the
// point, and checks that every row and document is there, and that the
// --json report says so too.
func (r *rig) restoreAndCompare(t *testing.T, p restorePoint, pg *demoPG, events *mongo.Collection) {
	t.Helper()
	ctx := t.Context()
	pgRep := r.restore(t, "demo-pg", "--lsn", p.lsn, "--table", "pgbench_history")
	name, err := pg.sql(ctx, "app", `SELECT relname FROM pg_class WHERE relkind = 'r' AND relname LIKE 'pgbench\_history\_recovered\_%'`)
	if err != nil || name == "" {
		t.Fatalf("the restored table: %q, %v", name, err)
	}
	if rows, err := pg.sql(ctx, "app", "SELECT count(*) FROM "+name); err != nil || rows != p.rows {
		t.Errorf("%s holds %s rows, %v; the original held %s", name, rows, err, p.rows)
	}
	if len(pgRep.Tables) != 1 || pgRep.Tables[0].Name != name || strconv.FormatInt(pgRep.Tables[0].Rows, 10) != p.rows {
		t.Errorf("restore --json reports %+v; want %s with %s rows", pgRep.Tables, name, p.rows)
	}
	mgRep := r.restore(t, "demo-mg", "--at", p.at.Format(time.RFC3339), "--collection", "shop.events")
	db := events.Database()
	names, err := db.ListCollectionNames(ctx, bson.D{{Key: "name", Value: bson.D{{Key: "$regex", Value: "^events_recovered_"}}}})
	if err != nil || len(names) != 1 {
		t.Fatalf("the restored collections: %v, %v; want one", names, err)
	}
	if docs, err := db.Collection(names[0]).CountDocuments(ctx, bson.D{}); err != nil || docs != p.docs {
		t.Errorf("%s holds %d documents, %v; the original held %d", names[0], docs, err, p.docs)
	}
	if want := db.Name() + "." + names[0]; len(mgRep.Collections) != 1 || mgRep.Collections[0].Name != want || mgRep.Collections[0].Documents != p.docs {
		t.Errorf("restore --json reports %+v; want %s with %d documents", mgRep.Collections, want, p.docs)
	}
	t.Logf("restored all %s rows and %d documents", p.rows, p.docs)
}
