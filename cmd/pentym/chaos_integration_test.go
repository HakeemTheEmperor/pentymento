// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"

	"github.com/HakeemTheEmperor/pentymento/internal/devtools/dbtest"
)

// envChaos turns the chaos tests on (PRD 10.1): the number of rounds of
// kills, and, divided by ten, of network faults. The nightly pipeline sets
// it; make test-integration does not, since they take many minutes.
// envChaosSeed repeats an earlier run's random choices.
const (
	envChaos     = "PENTYM_TEST_CHAOS"
	envChaosSeed = "PENTYM_TEST_CHAOS_SEED"
)

// chaosRounds returns the rounds to run and the source of the random
// choices, whose seed it logs.
func chaosRounds(t *testing.T) (int, *rand.Rand) {
	t.Helper()
	v := os.Getenv(envChaos)
	if v == "" {
		t.Skipf("set %s to a number of rounds to run the chaos tests", envChaos)
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("%s=%q is not a number of rounds", envChaos, v)
	}
	seed := rand.Uint64() // #nosec G404 -- test choices
	if s := os.Getenv(envChaosSeed); s != "" {
		if seed, err = strconv.ParseUint(s, 10, 64); err != nil {
			t.Fatalf("%s: %v", envChaosSeed, err)
		}
	}
	t.Logf("%d rounds; repeat the same choices with %s=%d", n, envChaosSeed, seed)
	return n, rand.New(rand.NewPCG(seed, 0)) // #nosec G404 -- test choices
}

// churn rewrites part of both databases, so the next backup has new data.
func churn(t *testing.T, pg *demoPG, mg *demoMG, round int) {
	t.Helper()
	if _, err := pg.sql(t.Context(), "app", fmt.Sprintf(
		"UPDATE pgbench_accounts SET filler = md5(random()::text) WHERE aid %% 40 = %d", round%40)); err != nil {
		t.Fatal(err)
	}
	mg.Mongosh(t, fmt.Sprintf(`const o = db.getSiblingDB("shop").orders, ops = [];
for (let i = %d; i < 20000; i += 10) {
  const note = Array.from({length: 20}, () => Math.random().toString(36)).join("");
  ops.push({replaceOne: {filter: {_id: i}, replacement: {note}, upsert: true}});
}
o.bulkWrite(ops).ok`, round%10))
}

// backdate makes a local repository look old enough for prune's margins: locks
// not refreshed for an hour, data stored three days ago.
func backdate(t *testing.T, repo string) {
	t.Helper()
	for dir, by := range map[string]time.Duration{"locks": time.Hour, "data": 72 * time.Hour} {
		at := time.Now().Add(-by)
		for _, f := range filesUnder(t, filepath.Join(repo, dir)) {
			if err := os.Chtimes(f, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// TestChaosKill (PRD 10.1) kills pentym with SIGKILL at random moments of
// real backups and prunes. After every kill the whole repository must
// check clean and hold every snapshot it should; at the end both databases
// must verify.
func TestChaosKill(t *testing.T) {
	rounds, rng := chaosRounds(t)
	bin := buildPentym(t)
	pg, mg := demoPostgres(t), demoMongoDB(t)
	for i := range 10 {
		churn(t, pg, mg, i)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	r := newRig(t, bin, "  path: "+strconv.Quote(repo)+"\n", "",
		"retention:\n  pitr_window: 1s\n  snapshots: {keep_last: 2, keep_daily: 0, keep_weekly: 0, keep_monthly: 0}\n"+
			"targets:\n"+pgTargetConfig(pg.addr())+mgTargetConfig(mg.TargetURI))

	// newLock reports whether a lock record is there that stale does not
	// list.
	locks := filepath.Join(repo, "locks")
	newLock := func(stale []string) bool {
		return slices.ContainsFunc(filesUnder(t, locks), func(f string) bool { return !slices.Contains(stale, f) })
	}
	// waitLock waits until a started command has taken its lock, which it
	// holds while it changes the repository, or has ended.
	waitLock := func(stale []string, ended <-chan error) {
		for len(ended) == 0 && !newLock(stale) {
			time.Sleep(time.Millisecond)
		}
	}
	// start starts pentym; its end arrives on the channel.
	start := func(args []string) (cmd *exec.Cmd, stderr fmt.Stringer, ended <-chan error) {
		cmd, _, stderr = r.command(args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		end := make(chan error, 1)
		go func() { end <- cmd.Wait() }()
		return cmd, stderr, end
	}

	// How long each command takes uninterrupted, and how long it holds its
	// lock, so a kill can fall anywhere in either. By the third time prune
	// has something to collect.
	const prune = 2
	ops := [][]string{{"backup", "demo-pg"}, {"backup", "demo-mg"}, {"prune", "--yes"}}
	took, locked := make([]time.Duration, len(ops)), make([]time.Duration, len(ops))
	for i := range 3 {
		churn(t, pg, mg, i)
		for op, args := range ops {
			backdate(t, repo)
			began := time.Now()
			_, stderr, ended := start(args)
			waitLock(nil, ended)
			holds := time.Now()
			if code := exitCode(t, <-ended); code != 0 {
				t.Fatalf("pentym %v: exit code %d\n%s", args, code, stderr)
			}
			took[op], locked[op] = time.Since(began), time.Since(holds)
		}
	}
	t.Logf("uninterrupted: backup demo-pg %s (locked %s), backup demo-mg %s (%s), prune %s (%s)",
		took[0], locked[0], took[1], locked[1], took[2], locked[2])

	midway := make([]int, len(ops)) // kills that left a lock behind
	for round := range rounds {
		churn(t, pg, mg, round)
		op := rng.IntN(len(ops))
		if op == prune {
			// Something to forget and collect.
			r.must(t, ops[rng.IntN(prune)]...)
		}
		backdate(t, repo)
		before := r.snapshots(t)
		stale := filesUnder(t, locks) // left by earlier kills
		name := strings.Join(ops[op], " ")
		cmd, stderr, ended := start(ops[op])
		// Most kills aim at the time the command changes the repository;
		// the rest fall anywhere.
		span, from := took[op], "its start"
		if rng.IntN(4) > 0 {
			waitLock(stale, ended)
			span, from = locked[op], "its lock"
		}
		delay := time.Duration(rng.Int64N(int64(span)))
		time.Sleep(delay)
		_ = cmd.Process.Kill() // it may have ended
		code := exitCode(t, <-ended)
		if code > 0 {
			t.Fatalf("round %d: %s: exit code %d\n%s", round, name, code, stderr)
		}
		holding := newLock(stale)
		if code < 0 && holding {
			midway[op]++
		}
		when := fmt.Sprintf("after round %d (%s, killed %t %s after %s, holding its lock %t)", round, name, code < 0,
			delay.Round(time.Millisecond), from, holding)
		t.Log(when)
		backdate(t, repo) // the killed process' lock no longer counts
		r.check(t, when)
		compareSnapshots(t, when, before, r.snapshots(t), op, code == 0)
		if t.Failed() {
			return
		}
	}
	t.Logf("kills that fell while the command held its lock: backup demo-pg %d, backup demo-mg %d, prune %d, of %d rounds",
		midway[0], midway[1], midway[2], rounds)
	if rounds >= 30 {
		for op, n := range midway {
			if n == 0 {
				t.Errorf("no kill fell inside %s, so the test did not test it", strings.Join(ops[op], " "))
			}
		}
	}

	// The next ordinary runs clean up whatever the kills left.
	churn(t, pg, mg, rounds)
	for _, args := range ops {
		backdate(t, repo)
		r.must(t, args...)
	}
	for _, f := range filesUnder(t, filepath.Join(repo, "data")) {
		if strings.HasPrefix(filepath.Base(f), ".tmp-") {
			t.Errorf("prune left the temporary file %s", f)
		}
	}
	r.check(t, "at the end")
	r.must(t, "verify", "demo-pg", "--level", "standard")
	r.must(t, "verify", "demo-mg", "--level", "standard")
}

// compareSnapshots checks what one command did to the snapshots. A backup
// (op 0 of demo-pg, 1 of demo-mg) adds at most its own, and exactly that
// when it finished; a prune (op 2) only removes, and never a target's
// newest two (keep_last: 2).
func compareSnapshots(t *testing.T, when string, before, after map[string][]string, op int, finished bool) {
	t.Helper()
	for i, name := range []string{"demo-pg", "demo-mg"} {
		was, is := before[name], after[name]
		must, added := was, 0
		if op == 2 {
			must = was[max(0, len(was)-2):]
		}
		for _, id := range must {
			if !slices.Contains(is, id) {
				t.Errorf("%s: %s lost snapshot %s", when, name, id)
			}
		}
		for _, id := range is {
			if !slices.Contains(was, id) {
				added++
			}
		}
		if i != op && added != 0 || i == op && (added > 1 || finished && added != 1) {
			t.Errorf("%s: %s gained %d snapshots", when, name, added)
		}
	}
}

// fault is a network fault; gentle faults leave connections working.
type fault struct {
	name   string
	gentle bool
	start  func(*dbtest.Proxy) error
}

func toxic(kind, stream string, attributes map[string]any) func(*dbtest.Proxy) error {
	return func(p *dbtest.Proxy) error {
		return p.Add(dbtest.Toxic{Type: kind, Stream: stream, Attributes: attributes})
	}
}

// faults, the last being the proxy refusing every connection.
var faults = []fault{
	{"latency", true, toxic("latency", "downstream", map[string]any{"latency": 400, "jitter": 300})},
	{"slow uploads", true, toxic("bandwidth", "upstream", map[string]any{"rate": 200})},
	{"slow downloads", true, toxic("bandwidth", "downstream", map[string]any{"rate": 200})},
	{"requests lost", false, toxic("timeout", "upstream", map[string]any{"timeout": 0})},
	{"responses lost", false, toxic("timeout", "downstream", map[string]any{"timeout": 0})},
	{"resets", false, toxic("reset_peer", "downstream", map[string]any{"timeout": 200})},
	{"cut responses", false, toxic("limit_data", "downstream", map[string]any{"bytes": 20000})},
	{"cut uploads", false, toxic("limit_data", "upstream", map[string]any{"bytes": 100000})},
	{"down", false, (*dbtest.Proxy).Down},
}

// TestChaosNetwork (PRD 10.1) puts toxiproxy between pentym and its
// storage, Postgres and MongoDB. Backups and capture run through random
// faults: no command may hang, faults of the storage must be ridden out,
// the repository must check clean, and once the faults end capture must
// catch up without a gap, so that every row restores.
func TestChaosNetwork(t *testing.T) {
	rounds, rng := chaosRounds(t)
	rounds = max(3, rounds/10)
	bin := buildPentym(t)
	pg, mg := demoPostgres(t), demoMongoDB(t)
	minio := dbtest.StartMinIO(t)
	tox := dbtest.StartToxiproxy(t)
	proxies := []*dbtest.Proxy{tox.Proxy(t, minio.InternalAddr(t)), tox.Proxy(t, pg.InternalAddr(t)), tox.Proxy(t, mg.InternalAddr(t))}
	proxyNames := []string{"storage", "postgres", "mongodb"}
	u, err := url.Parse(mg.TargetURI)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = proxies[2].Addr
	churn(t, pg, mg, 0)
	r := newRig(t, bin, fmt.Sprintf(`  s3:
    bucket: %s
    prefix: chaos
    region: us-east-1
    endpoint: http://%s
    path_style: true
    credentials:
      access_key_id: env:S3_KEY_ID
      secret_access_key: env:S3_SECRET
`, minio.Bucket, proxies[0].Addr), "", "targets:\n"+pgTargetConfig(proxies[1].Addr)+mgTargetConfig(u.String()),
		"S3_KEY_ID="+minio.AccessKey, "S3_SECRET="+minio.SecretKey)

	targets := []string{"demo-pg", "demo-mg"}
	took := make([]time.Duration, len(targets))
	for op, name := range targets {
		start := time.Now()
		r.must(t, "backup", name)
		took[op] = time.Since(start)
	}
	t.Logf("undisturbed: backup demo-pg %s, backup demo-mg %s", took[0], took[1])

	for round := range 2 * rounds {
		churn(t, pg, mg, round+1)
		op, on := rng.IntN(len(targets)), 0
		if rng.IntN(3) == 0 {
			on = op + 1 // the backup's own database rather than the storage
		}
		f := faults[rng.IntN(len(faults))]
		delay, hold := time.Duration(rng.Int64N(int64(took[op]))), time.Duration(rng.Int64N(int64(10*time.Second)))
		before := r.snapshots(t)
		cleared := make(chan error, 1)
		go func() {
			time.Sleep(delay)
			err := f.start(proxies[on])
			time.Sleep(hold)
			if cerr := proxies[on].Clear(); err == nil {
				err = cerr
			}
			cleared <- err
		}()
		start := time.Now()
		code, _, stderr := r.run(t, "backup", targets[op])
		end := time.Since(start)
		if err := <-cleared; err != nil {
			t.Fatal(err)
		}
		when := fmt.Sprintf("backup round %d (%s, %s on %s from %s for %s, exit code %d after %s)", round, targets[op], f.name, proxyNames[on],
			delay.Round(time.Millisecond), hold.Round(time.Millisecond), code, end.Round(time.Millisecond))
		t.Log(when)
		// Storage requests are retried for minutes, so a fault of seconds
		// is ridden out; a database connection that breaks ends a backup.
		if code != 0 && (on == 0 || f.gentle) {
			t.Errorf("%s\n%s", when, stderr)
		}
		r.check(t, when)
		compareSnapshots(t, when, before, r.snapshots(t), op, code == 0)
		if t.Failed() {
			return
		}
	}

	// Capture under load. The load reaches the databases directly.
	events := demoEvents(t, mg.URI)
	a := r.startAgent(t)
	r.waitCapture(t, a, 3*time.Minute, targets...)
	load := &demoLoad{pg: pg, mongoURI: mg.URI}
	t.Cleanup(load.stop)
	if err := load.start(); err != nil {
		t.Fatal(err)
	}
	for round := range 2*rounds + 1 {
		on, f, hold := rng.IntN(len(proxies)), faults[rng.IntN(len(faults))], time.Duration(rng.Int64N(int64(20*time.Second)))
		if round == 2*rounds {
			// The storage is gone for longer than a lease lasts: the agent
			// must step down, and go on by itself where it was.
			on, f, hold = 0, faults[len(faults)-1], 150*time.Second
		}
		if err := f.start(proxies[on]); err != nil {
			t.Fatal(err)
		}
		time.Sleep(hold)
		if err := proxies[on].Clear(); err != nil {
			t.Fatal(err)
		}
		// The metrics may not show the fault yet.
		time.Sleep(15 * time.Second)
		caught := r.waitCapture(t, a, 8*time.Minute, targets...)
		t.Logf("capture round %d: %s on %s for %s; caught up within %s", round, f.name, proxyNames[on],
			hold.Round(time.Millisecond), (caught + 15*time.Second).Round(time.Second))
	}
	load.stop()
	if load.mongoErr != nil {
		t.Fatalf("the MongoDB load: %v", load.mongoErr)
	}
	p := r.markRestorePoint(t, pg, events)
	a.stop(t)
	r.noGaps(t)
	r.check(t, "after capture")
	r.restoreAndCompare(t, p, pg, events)
}

// TestChaosDiskFull (PRD 10.1) fills the repository's disk, during a
// backup and then under the capturing agent. The backup must fail and say
// why, the snapshot already there must survive, and once there is space
// again backups and capture must go on, without a gap. pentym runs inside
// the Postgres container, on a small tmpfs: making a small disk on the
// host would need root.
func TestChaosDiskFull(t *testing.T) {
	_, _ = chaosRounds(t)
	if runtime.GOOS != "linux" {
		t.Skip("runs the binary it builds in a Linux container")
	}
	bin := buildPentym(t)
	pg := demoPostgres(t, testcontainers.WithTmpfs(map[string]string{"/repo": "rw,size=256m,mode=1777"}))
	pg.CopyFile(t, bin, "/usr/local/bin/pentym", 0o755)
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("repository:\n  path: /repo/r\n  key: env:DEMO_KEY1\nwork_dir: /tmp/pentym\n"+
		"instance_provider: [local]\ntools:\n  postgres: [/usr/lib/postgresql/"+pg.Version+"/bin]\n"+
		"targets:\n"+pgTargetConfig("localhost:5432")), 0o600); err != nil {
		t.Fatal(err)
	}
	pg.CopyFile(t, config, "/etc/pentym.yaml", 0o644)
	// As the postgres user, since a side instance does not run as root.
	prefix := []string{"gosu", "postgres", "env", "PENTYM_CONFIG=/etc/pentym.yaml"}
	for k, v := range demoSecrets {
		prefix = append(prefix, k+"="+v)
	}
	run := func(cmd ...string) (int, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), hangLimit)
		defer cancel()
		code, out, err := pg.ExecContext(ctx, append(slices.Clone(prefix), cmd...)...)
		if err != nil {
			t.Fatalf("%v: %v", cmd, err)
		}
		return code, out
	}
	must := func(cmd ...string) string {
		t.Helper()
		code, out := run(cmd...)
		if code != 0 {
			t.Fatalf("%v: exit code %d\n%s", cmd, code, out)
		}
		return out
	}
	// fill leaves this many MiB of the repository's disk free. Filling all
	// of it may meet the end early, the agent writing at the same time.
	fill := func(free int) {
		t.Helper()
		must("sh", "-c", fmt.Sprintf(`n=$(( $(df -Pk /repo | awk 'NR == 2 {print $4}') - %[1]d )); [ $n -gt 0 ] && { head -c ${n}K /dev/zero > /repo/filler || [ %[1]d = 0 ]; }`, free<<10))
	}
	empty := func() {
		t.Helper()
		must("rm", "/repo/filler")
	}

	must("pentym", "init", "--key", "env:DEMO_KEY1", "--key", "env:DEMO_KEY2", "--agent-key", "env:DEMO_AGENT_KEY")
	must("pentym", "backup", "demo-pg")
	first := must("ls", "/repo/r/snapshots")

	// 40 MB that does not compress, and 10 MB of space for it.
	if _, err := pg.sql(t.Context(), "app", `CREATE TABLE noise AS SELECT i, decode(string_agg(md5(random()::text), ''), 'hex') AS b
		FROM generate_series(1, 2500) i, generate_series(1, 1000) GROUP BY i`); err != nil {
		t.Fatal(err)
	}
	fill(10)
	code, out := run("pentym", "backup", "demo-pg")
	if code <= 0 || !strings.Contains(out, "no space left on device") {
		t.Fatalf("a backup on a full disk: exit code %d\n%s", code, out)
	}
	t.Logf("a backup on a full disk: exit code %d\n%s", code, out)
	empty()
	must("pentym", "check", "--full")
	if now := must("ls", "/repo/r/snapshots"); now != first {
		t.Errorf("snapshots after the failed backup:\n%swant\n%s", now, first)
	}
	must("pentym", "backup", "demo-pg")

	// The agent, with the disk full for longer than its lease lasts.
	ended := make(chan string, 1)
	go func() {
		code, out, err := pg.ExecContext(context.Background(), append(slices.Clone(prefix), "sh", "-c", "echo $$ > /tmp/agent.pid; PENTYM_REPOSITORY__KEY=env:DEMO_AGENT_KEY exec pentym agent")...)
		ended <- fmt.Sprintf("exit code %d, %v\n%s", code, err, out)
	}()
	// waitStored waits until the agent has stored the log of a write made
	// now: it tells the slot only then.
	waitStored := func(limit time.Duration) time.Duration {
		t.Helper()
		lsn, err := pg.sql(t.Context(), "app", "CREATE TABLE IF NOT EXISTS ticks (n int); INSERT INTO ticks VALUES (1); SELECT pg_current_wal_insert_lsn()")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for {
			select {
			case how := <-ended:
				t.Fatalf("the agent ended by itself: %s", how)
			default:
			}
			stored, err := pg.sql(t.Context(), "app", "INSERT INTO ticks VALUES (1); SELECT coalesce(bool_or(restart_lsn >= "+
				quoteLiteral(lsn)+"), false) FROM pg_replication_slots WHERE slot_type = 'physical'")
			if err != nil {
				t.Fatal(err)
			}
			if stored == "t" {
				return time.Since(start)
			}
			if time.Since(start) > limit {
				_, status := run("pentym", "--json", "status", "--live")
				t.Fatalf("after %s the agent has not stored %s\n%s", limit, lsn, status)
			}
			time.Sleep(time.Second)
		}
	}
	waitStored(2 * time.Minute)
	loadEnded := make(chan string, 1)
	go func() {
		code, out, err := pg.ExecContext(context.Background(), "pgbench", "-n", "-c", "2", "-R", "50", "-T", "180", "-U", pg.cfg.User, "app")
		loadEnded <- fmt.Sprintf("exit code %d, %v\n%s", code, err, out)
	}()
	fill(0)
	time.Sleep(150 * time.Second)
	empty()
	t.Logf("with space again, capture caught up in %s", waitStored(6*time.Minute).Round(time.Second))
	if how := <-loadEnded; !strings.HasPrefix(how, "exit code 0, <nil>") {
		t.Fatalf("pgbench: %s", how)
	}
	must("sh", "-c", "kill -TERM $(cat /tmp/agent.pid)")
	select {
	case how := <-ended:
		if !strings.HasPrefix(how, "exit code 0, <nil>") {
			t.Fatalf("the agent's graceful stop: %s", how)
		}
		if !strings.Contains(how, "no space left on device") {
			t.Errorf("the agent never met the full disk:\n%s", how)
		}
	case <-time.After(time.Minute):
		t.Fatal("the agent did not stop within a minute")
	}
	if status := must("pentym", "--json", "status"); !strings.Contains(status, `"gaps": []`) || !strings.Contains(status, `"pitr": true`) {
		t.Errorf("the captured log is not whole:\n%s", status)
	}
	must("pentym", "check", "--full")
	must("pentym", "backup", "demo-pg")
	must("pentym", "verify", "demo-pg", "--level", "standard")
}

// TestChaosLease (PRD 10.1) runs the lease's property test, in which
// agents with skewed clocks race through kills, pauses and storage
// outages, for many more sequences than make test does.
func TestChaosLease(t *testing.T) {
	rounds, _ := chaosRounds(t)
	out, err := exec.Command("go", "test", "../../internal/lock/", "-run", "^TestLeaseProperty$", "-count=1", "-timeout=30m", // #nosec G204 -- this repository's test
		"-rapid.checks="+strconv.Itoa(rounds*1000)).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}
