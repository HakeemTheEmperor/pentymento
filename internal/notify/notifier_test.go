// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.IgnoreTopFunction("net/http.(*persistConn).writeLoop"),
		goleak.IgnoreTopFunction("net/http.(*persistConn).readLoop"),
		goleak.IgnoreTopFunction("internal/poll.runtime_pollWait"))
}

// receiver is an HTTP endpoint that records what it is sent.
type receiver struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    []request
	status atomic.Int32
}

type request struct {
	method, path, sig string
	body              []byte
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{}
	r.status.Store(200)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		r.got = append(r.got, request{q.Method, q.URL.Path, q.Header.Get(SignatureHeader), b})
		r.mu.Unlock()
		w.WriteHeader(int(r.status.Load()))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) requests() []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]request(nil), r.got...)
}

// The URLs carry tokens, as Slack's do; they and the signing key are the
// secrets that must never leak.
const (
	slackToken = "T000/B000/slacksecrettoken42" // #nosec G101 -- a fake secret the test looks for
	hookToken  = "hooksecrettoken77"
	signingKey = "signingkey-0f1e2d3c"
)

type rig struct {
	n        *Notifier
	slack    *receiver
	hook     *receiver
	hc       *receiver
	clock    atomic.Int64
	logs     *bytes.Buffer
	mu       sync.Mutex
	attempts []Attempt
	env      map[string]string
	cfg      config.Notify
	dir      string
}

func newRig(t *testing.T, edit func(*config.Notify)) *rig {
	t.Helper()
	g := &rig{slack: newReceiver(t), hook: newReceiver(t), hc: newReceiver(t), logs: &bytes.Buffer{}, dir: t.TempDir()}
	g.clock.Store(t0.UnixNano())
	g.env = map[string]string{
		"SLACK": g.slack.srv.URL + "/services/" + slackToken, "HOOK": g.hook.srv.URL + "/hook/" + hookToken,
		"HC": g.hc.srv.URL + "/ping/abc", "KEY": signingKey,
	}
	ref := func(s string) secrets.Ref {
		r, err := secrets.ParseRef(s)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	g.cfg = config.Notify{
		Channels: map[string]config.Channel{
			"team-slack": {Type: config.ChannelSlack, URL: ref("env:SLACK")},
			"ops-hook":   {Type: config.ChannelWebhook, URL: ref("env:HOOK"), Secret: ref("env:KEY")},
			"hc":         {Type: config.ChannelHeartbeat, URL: ref("env:HC"), Jobs: []string{"backup", "verify"}, Targets: []string{"prod-pg"}},
		},
		Routes: []config.Route{
			{Channels: []string{"team-slack"}},
			{Channels: []string{"ops-hook"}, Targets: []string{"prod-pg"}, Events: []string{EventDestructive, EventBackupSucceeded}, MinSeverity: "info"},
		},
	}
	if edit != nil {
		edit(&g.cfg)
	}
	g.n = g.notifier()
	return g
}

// notifier is another process's notifier on the same work directory.
func (g *rig) notifier() *Notifier {
	return New(Options{
		Config: g.cfg, WorkDir: g.dir, Host: "db1", Version: "test",
		Resolver: secrets.Resolver{Getenv: func(k string) string { return g.env[k] }},
		Journal: func(_ context.Context, a Attempt) {
			g.mu.Lock()
			g.attempts = append(g.attempts, a)
			g.mu.Unlock()
		},
		Log: slog.New(slog.NewTextHandler(g.logs, nil)),
		Now: func() time.Time { return time.Unix(0, g.clock.Load()).UTC() },
	})
}

func (g *rig) advance(d time.Duration) { g.clock.Add(int64(d)) }

func (g *rig) flush(t *testing.T) int {
	t.Helper()
	return g.n.Flush(context.Background(), 5*time.Second)
}

var drop = Condition{Event: EventDestructive, Target: "prod-pg", Key: "e1", Severity: Critical, ID: "",
	Fact: "DROP TABLE public.orders · xid 8812 · 14:03:12 WAT", Impact: "last safe point 14:03:11 WAT",
	Next: "pentym restore prod-pg --before-event 3", Objects: []string{"public.orders"}}

func TestRouting(t *testing.T) {
	g := newRig(t, nil)
	ctx := context.Background()
	g.n.Raise(ctx, drop)
	g.n.Raise(ctx, Condition{Event: EventBackupFailed, Target: "prod-mg", Severity: Warning, Fact: "backup failed"})
	g.n.Raise(ctx, Condition{Event: EventBackupSucceeded, Target: "prod-pg", Severity: Info, Fact: "backup succeeded"})
	g.n.Raise(ctx, Condition{Event: EventVerifyPassed, Target: "prod-pg", Severity: Info, Fact: "verify passed"})
	if left := g.flush(t); left != 0 {
		t.Fatalf("%d left in the outbox", left)
	}
	// Slack: warning and above, every target and event (the info ones are
	// off by default).
	slack := g.slack.requests()
	if len(slack) != 2 {
		t.Fatalf("slack got %d messages", len(slack))
	}
	var texts []string
	for _, r := range slack {
		var m struct{ Text string }
		if err := json.Unmarshal(r.body, &m); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, m.Text)
	}
	want := ":red_circle: *prod-pg*: DROP TABLE public.orders · xid 8812 · 14:03:12 WAT\n_last safe point 14:03:11 WAT_\n→ pentym restore prod-pg --before-event 3"
	if !slices.Contains(texts, want) || !slices.Contains(texts, ":large_orange_circle: *prod-mg*: backup failed") {
		t.Errorf("slack texts = %q", texts)
	}
	// The webhook: prod-pg's destructive events and successful backups.
	hook := g.hook.requests()
	if len(hook) != 2 {
		t.Fatalf("webhook got %d messages", len(hook))
	}
	var p Payload
	sig, body := "", []byte(nil)
	for _, r := range hook {
		var q Payload
		if err := json.Unmarshal(r.body, &q); err != nil {
			t.Fatal(err)
		}
		if q.Event == EventDestructive {
			p, sig, body = q, r.sig, r.body
		}
	}
	if p.Schema != Schema || p.Kind != KindAlert || p.Event != EventDestructive || p.Severity != "critical" || p.Target != "prod-pg" ||
		p.Next != drop.Next || p.Host != "db1" || p.ID == "" || !strings.HasPrefix(p.Text, "✗ prod-pg: DROP TABLE") {
		t.Errorf("payload = %+v", p)
	}
	if err := Verify([]byte(signingKey), sig, body, g.n.o.Now(), 5*time.Minute); err != nil {
		t.Errorf("signature: %v", err)
	}
	if len(g.hc.requests()) != 0 {
		t.Error("the heartbeat channel took an alert")
	}
}

func TestSignature(t *testing.T) {
	body := []byte(`{"a":1}`)
	now := time.Unix(1_800_000_000, 0)
	sig := Sign([]byte("k"), now, body)
	if !strings.HasPrefix(sig, "t=1800000000,v1=") {
		t.Errorf("header = %s", sig)
	}
	if err := Verify([]byte("k"), sig, body, now.Add(time.Minute), 5*time.Minute); err != nil {
		t.Errorf("valid: %v", err)
	}
	for name, tc := range map[string]struct {
		key, sig string
		body     []byte
		at       time.Time
	}{
		"wrong key":    {"x", sig, body, now},
		"changed body": {"k", sig, []byte(`{"a":2}`), now},
		"replayed":     {"k", sig, body, now.Add(time.Hour)},
		"malformed":    {"k", "v1=abc", body, now},
	} {
		if err := Verify([]byte(tc.key), tc.sig, tc.body, tc.at, 5*time.Minute); err == nil {
			t.Errorf("%s: verified", name)
		}
	}
}

func TestHeartbeat(t *testing.T) {
	g := newRig(t, nil)
	ctx := context.Background()
	g.n.Succeeded(ctx, "backup", "prod-pg")
	g.n.Succeeded(ctx, "verify", "prod-pg")
	g.n.Succeeded(ctx, "prune", "prod-pg")  // not a job it watches
	g.n.Succeeded(ctx, "backup", "prod-mg") // not a target it watches
	g.flush(t)
	got := g.hc.requests()
	if len(got) != 2 || got[0].method != http.MethodGet || got[0].path != "/ping/abc" {
		t.Errorf("pings = %+v", got)
	}
}

// TestOutage: a channel that is down never blocks the work, alerts wait in
// the outbox with backoff, every attempt is journaled, and delivery goes
// through once the channel is back; after a day it gives up.
func TestOutage(t *testing.T) {
	g := newRig(t, nil)
	ctx := context.Background()
	g.slack.status.Store(503)
	start := time.Now()
	g.n.Raise(ctx, Condition{Event: EventBackupFailed, Target: "prod-pg", Severity: Warning, Fact: "backup failed"})
	if time.Since(start) > time.Second {
		t.Error("raising waited on delivery")
	}
	if left := g.flush(t); left != 1 {
		t.Fatalf("%d waiting after a failed attempt", left)
	}
	if left := g.flush(t); left != 0 || len(g.slack.requests()) != 1 {
		t.Fatalf("retried before its backoff: %d waiting, %d requests", left, len(g.slack.requests()))
	}
	g.advance(2 * time.Second)
	g.slack.status.Store(200)
	g.flush(t)
	if n := len(g.slack.requests()); n != 2 {
		t.Fatalf("%d requests, want 2", n)
	}
	if len(g.attempts) != 2 || g.attempts[0].Err == nil || g.attempts[1].Err != nil {
		t.Errorf("journal = %+v", g.attempts)
	}
	// Down for a day: given up, and journaled as such.
	g.slack.status.Store(500)
	g.n.Raise(ctx, Condition{Event: EventCheckFailed, Target: "prod-pg", Severity: Critical, Fact: "check found 2 problems"})
	for range 4 { // attempts at 0, 10, 20 and 30 hours
		g.flush(t)
		g.advance(10 * time.Hour)
	}
	if last := g.attempts[len(g.attempts)-1]; !last.GaveUp {
		t.Errorf("not given up: %+v", last)
	}
	if left := g.flush(t); left != 0 {
		t.Errorf("%d still waiting after giving up", left)
	}
	if b := backoff(1); b < 800*time.Millisecond || b > 1200*time.Millisecond {
		t.Errorf("backoff(1) = %s", b)
	}
	if b := backoff(3); b < 3200*time.Millisecond || b > 4800*time.Millisecond {
		t.Errorf("backoff(3) = %s", b)
	}
	if b := backoff(30); b < 4*time.Minute || b > 6*time.Minute {
		t.Errorf("backoff(30) = %s", b)
	}
}

// TestSharedOutbox: processes on one work directory share the condition
// state and the outbox, so a condition seen by two alerts once, and a
// message is delivered by one of them only.
func TestSharedOutbox(t *testing.T) {
	g := newRig(t, nil)
	other := g.notifier()
	ctx := context.Background()
	c := Condition{Event: EventBackupOverdue, Target: "prod-pg", Severity: Critical, State: true, Fact: "no backup for 37h"}
	g.n.Raise(ctx, c)
	other.Raise(ctx, c)
	for range 10 {
		g.n.Raise(ctx, Condition{Event: EventDestructive, Target: "prod-pg", Key: randomHex(4), Severity: Critical, Fact: "drop"})
	}
	var wg sync.WaitGroup
	for _, n := range []*Notifier{g.n, other} {
		wg.Go(func() { n.Flush(ctx, 5*time.Second) })
	}
	wg.Wait()
	if got := len(g.slack.requests()); got != 11 {
		t.Errorf("slack got %d messages, want 11 (each once)", got)
	}
	other.Clear(ctx, EventBackupOverdue, "prod-pg", "", "a backup succeeded")
	g.n.Flush(ctx, 5*time.Second)
	last := g.slack.requests()[len(g.slack.requests())-1]
	if !bytes.Contains(last.body, []byte("resolved: a backup succeeded")) {
		t.Errorf("resolved message = %s", last.body)
	}
}

func TestRedaction(t *testing.T) {
	g := newRig(t, func(n *config.Notify) { n.RedactObjectNames = true })
	g.n.Raise(context.Background(), drop)
	g.flush(t)
	for _, r := range append(g.slack.requests(), g.hook.requests()...) {
		if bytes.Contains(r.body, []byte("orders")) || !bytes.Contains(r.body, []byte("[redacted]")) {
			t.Errorf("not redacted: %s", r.body)
		}
	}
}

func TestPlainHTTPRefused(t *testing.T) {
	g := newRig(t, nil)
	g.env["SLACK"] = "http://hooks.example.com/services/" + slackToken
	if err := g.n.Test(context.Background(), "team-slack", Warning); err == nil || !strings.Contains(err.Error(), "must use https") {
		t.Errorf("plain http = %v", err)
	}
	if err := checkURL("http://127.0.0.1:8080/x"); err != nil {
		t.Errorf("loopback http = %v", err)
	}
	if err := checkURL("https://hooks.slack.com/x"); err != nil {
		t.Errorf("https = %v", err)
	}
}

func TestTest(t *testing.T) {
	g := newRig(t, nil)
	ctx := context.Background()
	if err := g.n.Test(ctx, "ops-hook", Critical); err != nil {
		t.Fatal(err)
	}
	var p Payload
	if err := json.Unmarshal(g.hook.requests()[0].body, &p); err != nil || p.Kind != KindTest || p.Severity != "critical" {
		t.Errorf("test payload = %+v, %v", p, err)
	}
	if err := g.n.Test(ctx, "hc", Info); err != nil || len(g.hc.requests()) != 1 {
		t.Errorf("heartbeat test: %v", err)
	}
	if err := g.n.Test(ctx, "nope", Info); err == nil {
		t.Error("an unknown channel was accepted")
	}
	if len(g.attempts) != 2 {
		t.Errorf("journal = %+v", g.attempts)
	}
	var none *Notifier
	none.Raise(ctx, drop) // a nil notifier does nothing
	if none.Flush(ctx, time.Second) != 0 || none.Test(ctx, "x", Info) == nil {
		t.Error("nil notifier")
	}
}

// TestSecretLeakNotify: channel URLs (with their tokens) and the signing
// key never appear in payloads, the journal or the logs, even when
// delivery fails.
func TestSecretLeakNotify(t *testing.T) {
	g := newRig(t, nil)
	ctx := context.Background()
	g.slack.srv.Close() // connection refused: the error must not quote the URL
	g.hook.status.Store(500)
	g.n.Raise(ctx, drop)
	g.flush(t)
	var seen bytes.Buffer
	for _, r := range append(g.slack.requests(), g.hook.requests()...) {
		seen.Write(r.body)
		seen.WriteString(r.sig)
	}
	for _, a := range g.attempts {
		if a.Err != nil {
			seen.WriteString(a.Err.Error())
		}
	}
	seen.Write(g.logs.Bytes())
	for _, secret := range []string{slackToken, hookToken, signingKey, "slacksecrettoken42"} {
		if strings.Contains(seen.String(), secret) {
			t.Errorf("secret %q leaked:\n%s", secret, seen.String())
		}
	}
	if len(g.attempts) != 2 || g.attempts[0].Err == nil {
		t.Errorf("attempts = %+v", g.attempts)
	}
}
