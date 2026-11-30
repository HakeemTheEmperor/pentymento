// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
)

const (
	hookToken = "hooktoken-5ecr3t"
	hookKey   = "signing-key-9f8e"
)

// endpoint is a local HTTP endpoint recording what pentym sends it.
type endpoint struct {
	srv    *httptest.Server
	status atomic.Int32
	mu     sync.Mutex
	bodies [][]byte
	sigs   []string
}

func newEndpoint(t *testing.T) *endpoint {
	t.Helper()
	e := &endpoint{}
	e.status.Store(200)
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.bodies = append(e.bodies, b)
		e.sigs = append(e.sigs, r.Header.Get(notify.SignatureHeader))
		e.mu.Unlock()
		w.WriteHeader(int(e.status.Load()))
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *endpoint) payloads(t *testing.T) []notify.Payload {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []notify.Payload
	for _, b := range e.bodies {
		var p notify.Payload
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("not a payload: %s", b)
		}
		out = append(out, p)
	}
	return out
}

func (e *endpoint) find(t *testing.T, event string) *notify.Payload {
	t.Helper()
	for _, p := range e.payloads(t) {
		if p.Event == event {
			return &p
		}
	}
	return nil
}

func (e *endpoint) hits() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.bodies)
}

// notifyEnv is backupEnv with a signed webhook taking every alert of prod-pg,
// info included, and a heartbeat channel for backups and checks.
func notifyEnv(t *testing.T, extra string) (*cliEnv, *endpoint, *endpoint) {
	t.Helper()
	c := backupEnv(t, "env:K1")
	hook, hc := newEndpoint(t), newEndpoint(t)
	c.env["HOOK"] = hook.srv.URL + "/hook/" + hookToken
	c.env["HOOK_KEY"] = hookKey
	c.env["HC"] = hc.srv.URL + "/ping"
	cfg, _ := os.ReadFile(c.config)
	// Each test its own work_dir: the outbox and condition state are shared
	// by every process that uses one.
	cfg = append(cfg, []byte("work_dir: '"+filepath.Join(t.TempDir(), "work")+"'\n")...)
	cfg = append(cfg, []byte(`notify:
  channels:
    ops:
      type: webhook
      url: env:HOOK
      secret: env:HOOK_KEY
    hc:
      type: heartbeat
      url: env:HC
      jobs: [backup, check]
  routes:
    - channels: [ops]
      min_severity: info
`+extra)...)
	if err := os.WriteFile(c.config, cfg, 0o600); err != nil { // #nosec G703 -- the test's own config
		t.Fatal(err)
	}
	return c, hook, hc
}

// failingBackups fail every base backup.
type failingBackups struct{ cliFakeEngine }

func (failingBackups) BaseBackup(context.Context, engine.Target, engine.ArchiveSink) (*engine.BaseBackup, error) {
	return nil, errors.New("could not receive base backup: connection reset by peer")
}

func TestNotifyTestCommand(t *testing.T) {
	c, hook, hc := notifyEnv(t, "")
	r := c.pentym("notify", "test", "--channel", "ops", "--severity", "critical")
	if r.code != msg.ExitOK || !strings.Contains(r.stderr, "✓ a sample critical alert reached ops") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	p := hook.payloads(t)
	if len(p) != 1 || p[0].Kind != notify.KindTest || p[0].Severity != "critical" || p[0].Schema != notify.Schema {
		t.Fatalf("payloads = %+v", p)
	}
	hook.mu.Lock()
	body, sig := hook.bodies[0], hook.sigs[0]
	hook.mu.Unlock()
	if err := notify.Verify([]byte(hookKey), sig, body, time.Now(), time.Minute); err != nil {
		t.Errorf("signature: %v", err)
	}
	if r := c.pentym("--json", "notify", "test", "--channel", "hc"); r.code != msg.ExitOK || !strings.Contains(r.stdout, `"delivered": true`) || hc.hits() != 1 {
		t.Errorf("heartbeat test: %d %s", r.code, r.stdout)
	}
	// A channel that answers with an error: exit 1, with the cause.
	hook.status.Store(500)
	r = c.pentym("notify", "test", "--channel", "ops")
	if r.code != msg.ExitFailure || !strings.Contains(r.stderr, "the sample did not reach ops") || !strings.Contains(r.stderr, "500") {
		t.Errorf("failing channel: %d\n%s", r.code, r.stderr)
	}
	if r := c.pentym("notify", "test", "--channel", "nope"); r.code != msg.ExitConfig {
		t.Errorf("unknown channel: %d %s", r.code, r.stderr)
	}
	if r := c.pentym("notify", "test"); r.code != msg.ExitUsage {
		t.Errorf("no channel: %d %s", r.code, r.stderr)
	}
	var attempts int
	for _, e := range c.journal() {
		if e.Operation == "notify" {
			attempts++
			if e.Credential != "env:HOOK" && e.Credential != "env:HC" {
				t.Errorf("journal credential = %q", e.Credential)
			}
		}
	}
	if attempts != 3 {
		t.Errorf("%d delivery attempts journaled, want 3", attempts)
	}
}

// TestNotifyOperations: a backup's success and failure, and check finding
// corruption, each reach the webhook with the next command, and successful
// jobs ping the heartbeat channel.
func TestNotifyOperations(t *testing.T) {
	c, hook, hc := notifyEnv(t, "")
	if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
		t.Fatalf("backup: %d %s", r.code, r.stderr)
	}
	if p := hook.find(t, notify.EventBackupSucceeded); p == nil || p.Severity != "info" || p.Target != "prod-pg" {
		t.Errorf("backup succeeded: %+v", p)
	}
	if hc.hits() != 1 {
		t.Errorf("%d heartbeat pings after a backup, want 1", hc.hits())
	}

	var stdout, stderr bytes.Buffer
	a := newApp(strings.NewReader(""), &stdout, &stderr, func(k string) string { return c.env[k] })
	a.engineFor = func(*config.Config, config.Target) (engine.Engine, error) { return failingBackups{}, nil }
	if code := a.execute(context.Background(), []string{"--config", c.config, "backup", "prod-pg"}); code == msg.ExitOK {
		t.Fatal("the failing backup succeeded")
	}
	p := hook.find(t, notify.EventBackupFailed)
	if p == nil || p.Severity != "warning" || !strings.Contains(p.Fact, "connection reset by peer") || !strings.HasPrefix(p.Next, "pentym doctor prod-pg") {
		t.Errorf("backup failed: %+v", p)
	}

	if r := c.pentym("check"); r.code != msg.ExitOK || hc.hits() != 2 {
		t.Errorf("a clean check: %d, %d pings", r.code, hc.hits())
	}
	for _, k := range c.objects("data/") {
		path := c.objectPath(k)
		b, err := os.ReadFile(path) // #nosec G304 -- the test's own repository
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)/2] ^= 0xff
		if err := os.WriteFile(path, b, 0o600); err != nil { // #nosec G703 -- the test's own repository
			t.Fatal(err)
		}
	}
	if r := c.pentym("check", "--full"); r.code != msg.ExitIntegrity {
		t.Fatalf("check on corrupt data: %d %s", r.code, r.stderr)
	}
	if p := hook.find(t, notify.EventCheckFailed); p == nil || p.Severity != "critical" || !strings.Contains(p.Fact, "check found") {
		t.Errorf("check failed: %+v", p)
	}
}

// TestNotifyStatusDeadMan: status raises the dead-man's switch for a cron
// user, once, and a later backup resolves it.
func TestNotifyStatusDeadMan(t *testing.T) {
	c, hook, _ := notifyEnv(t, "")
	cfg, _ := os.ReadFile(c.config)
	cfg = bytes.Replace(cfg, []byte("  prod-pg:\n    engine: postgres\n"), []byte("  prod-pg:\n    engine: postgres\n    schedule:\n      backup: every 1h\n"), 1)
	if err := os.WriteFile(c.config, cfg, 0o600); err != nil { // #nosec G703 -- the test's own config
		t.Fatal(err)
	}
	if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
		t.Fatalf("backup: %d %s", r.code, r.stderr)
	}
	for range 2 {
		if r := c.runAt(3*time.Hour, "", false, "status"); r.code != msg.ExitOK {
			t.Fatalf("status: %d %s", r.code, r.stderr)
		}
	}
	var overdue []notify.Payload
	for _, p := range hook.payloads(t) {
		if p.Event == notify.EventBackupOverdue {
			overdue = append(overdue, p)
		}
	}
	if len(overdue) != 1 || overdue[0].Kind != notify.KindAlert || overdue[0].Severity != "critical" || overdue[0].Alert.ID != "PTM-8002" {
		t.Fatalf("overdue alerts = %+v", overdue)
	}
	// The repository has two full slots: no key-slot warning.
	if p := hook.find(t, notify.EventOneKeySlot); p != nil {
		t.Errorf("key slot warning: %+v", p)
	}
	if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
		t.Fatalf("backup: %d %s", r.code, r.stderr)
	}
	var resolved bool
	for _, p := range hook.payloads(t) {
		resolved = resolved || (p.Event == notify.EventBackupOverdue && p.Kind == notify.KindResolved)
	}
	if !resolved {
		t.Error("a successful backup did not resolve the dead-man's switch")
	}
}

// TestNotifyOutage: a channel that is down never fails the work; the
// alert waits in the outbox and the next command delivers it.
func TestNotifyOutage(t *testing.T) {
	c, hook, _ := notifyEnv(t, "")
	hook.status.Store(503)
	if r := c.runFake("backup", "prod-pg"); r.code != msg.ExitOK {
		t.Fatalf("backup with the channel down: %d %s", r.code, r.stderr)
	}
	if n := hook.hits(); n != 1 {
		t.Fatalf("%d attempts", n)
	}
	hook.status.Store(200)
	time.Sleep(1300 * time.Millisecond) // past the first retry's backoff
	if r := c.pentym("check"); r.code != msg.ExitOK {
		t.Fatalf("check: %d %s", r.code, r.stderr)
	}
	if p := hook.find(t, notify.EventBackupSucceeded); p == nil {
		t.Fatal("no success alert")
	}
	if hook.hits() != 2 {
		t.Errorf("%d attempts, want 2 (one failed, one delivered by the next command)", hook.hits())
	}
}

// TestSecretLeakNotifications: the channel URL's token and the signing key
// never appear in output, payloads or the journal.
func TestSecretLeakNotifications(t *testing.T) {
	c, hook, _ := notifyEnv(t, "")
	var seen bytes.Buffer
	for _, args := range [][]string{{"notify", "test", "--channel", "ops"}, {"--json", "notify", "test", "--channel", "ops"}, {"-v", "backup", "prod-pg"}} {
		r := c.runFake(args...)
		seen.WriteString(r.stdout + r.stderr)
	}
	hook.srv.Close() // connection refused now
	r := c.runFake("-v", "notify", "test", "--channel", "ops")
	seen.WriteString(r.stdout + r.stderr)
	for _, p := range hook.payloads(t) {
		b, _ := json.Marshal(p)
		seen.Write(b)
	}
	for _, e := range c.journal() {
		b, _ := json.Marshal(e)
		seen.Write(b)
	}
	for _, secret := range []string{hookToken, hookKey} {
		if strings.Contains(seen.String(), secret) {
			t.Errorf("secret %q leaked", secret)
		}
	}
}
