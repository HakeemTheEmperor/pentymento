// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend/local"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// inbox is a webhook endpoint collecting the alerts an agent sends.
type inbox struct {
	mu   sync.Mutex
	got  []notify.Payload
	skew atomic.Int64 // added to the notifier's clock, to pass the hold
}

func (b *inbox) alerts() []notify.Payload {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]notify.Payload(nil), b.got...)
}

// find returns the first alert of an event and kind, or nil.
func (b *inbox) find(event, kind string) *notify.Payload {
	for _, p := range b.alerts() {
		if p.Event == event && p.Kind == kind {
			return &p
		}
	}
	return nil
}

func (b *inbox) count(event string) int {
	n := 0
	for _, p := range b.alerts() {
		if p.Event == event {
			n++
		}
	}
	return n
}

// notifierFor gives an agent a notifier that posts every alert, info
// included, to a local webhook, ticking every 20 ms.
func notifierFor(t *testing.T) (*notify.Notifier, *inbox) {
	t.Helper()
	b := &inbox{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p notify.Payload
		if json.Unmarshal(body, &p) == nil {
			b.mu.Lock()
			b.got = append(b.got, p)
			b.mu.Unlock()
		}
	}))
	t.Cleanup(srv.Close)
	ref, err := secrets.ParseRef("env:HOOK")
	if err != nil {
		t.Fatal(err)
	}
	n := notify.New(notify.Options{
		Config: config.Notify{
			Channels: map[string]config.Channel{"hook": {Type: config.ChannelWebhook, URL: ref}},
			Routes:   []config.Route{{Channels: []string{"hook"}, MinSeverity: "info"}},
		},
		WorkDir: t.TempDir(), Host: "a", TickEvery: 20 * time.Millisecond,
		Resolver: secrets.Resolver{Getenv: func(string) string { return srv.URL + "/hook" }},
		Now:      func() time.Time { return time.Now().Add(time.Duration(b.skew.Load())) },
	})
	return n, b
}

// TestNotifyDestructiveEvent: a detected event alerts at once, once, with
// the command that restores to just before it; the repository's single
// full key slot is warned about too.
func TestNotifyDestructiveEvent(t *testing.T) {
	dir := newRepoDir(t)
	e := &eventEngine{walEngine: &walEngine{segEvery: 30 * time.Millisecond},
		ev: engine.Event{Type: "DROP TABLE", Object: "public.orders", Database: "app", XID: "8812", Position: "0/3A00F128"}}
	o := captureOptions(t, dir, e.walEngine, &backups{})
	o.Engine = func(Target) (engine.Engine, error) { return e, nil }
	n, b := notifierFor(t)
	o.Notifier = n
	start(t, o)
	waitFor(t, "the event's alert", 5*time.Second, func() bool { return b.find(notify.EventDestructive, notify.KindAlert) != nil })
	p := b.find(notify.EventDestructive, notify.KindAlert)
	if p.Severity != "critical" || p.Target != "prod-pg" || p.Next != "pentym restore prod-pg --before-event 1" ||
		!strings.HasPrefix(p.Fact, "DROP TABLE public.orders · xid 8812 · 2026-11-29 14:03:00") {
		t.Errorf("alert = %+v", p)
	}
	waitFor(t, "the key slot warning", 5*time.Second, func() bool { return b.find(notify.EventOneKeySlot, notify.KindAlert) != nil })
	time.Sleep(100 * time.Millisecond)
	if c := b.count(notify.EventDestructive); c != 1 {
		t.Errorf("the event alerted %d times; detected twice, it must alert once", c)
	}
}

// TestNotifyGap: a capture gap is critical and immediate.
func TestNotifyGap(t *testing.T) {
	dir := newRepoDir(t)
	first := &walEngine{segEvery: 20 * time.Millisecond}
	r := start(t, captureOptions(t, dir, first, &backups{}))
	waitFor(t, "a checkpoint", 5*time.Second, func() bool { return checkpoint(t, dir) != nil })
	r.stop(t)
	e := &walEngine{segEvery: 20 * time.Millisecond, gapFrom: engine.Position(checkpoint(t, dir).Position)}
	o := captureOptions(t, dir, e, &backups{})
	n, b := notifierFor(t)
	o.Notifier = n
	start(t, o)
	waitFor(t, "the gap's alert", 5*time.Second, func() bool { return b.find(notify.EventCaptureGap, notify.KindAlert) != nil })
	if p := b.find(notify.EventCaptureGap, notify.KindAlert); p.Severity != "critical" || p.Alert.ID != IDGap ||
		!strings.Contains(p.Fact, "the replication slot was invalidated") {
		t.Errorf("alert = %+v", p)
	}
}

// TestNotifyMonitor: retained WAL past the critical threshold alerts only
// once it has held for 2 minutes, and resolves 5 minutes after it clears.
func TestNotifyMonitor(t *testing.T) {
	probeLog("TEST %s start", t.Name())                     // PROBE
	t.Cleanup(func() { probeLog("TEST %s end", t.Name()) }) // PROBE
	dir := newRepoDir(t)
	e := &walEngine{segEvery: time.Hour, health: engine.LogHealth{Head: "1/0/9000000", RetainedBytes: 60 << 30}}
	o := captureOptions(t, dir, e, &backups{})
	n, b := notifierFor(t)
	o.Notifier = n
	start(t, o)
	time.Sleep(300 * time.Millisecond) // several readings, all within the hold
	if b.count(notify.EventSlotRetention) != 0 {
		t.Fatal("alerted within the hold")
	}
	b.skew.Store(int64(notify.HoldFor))
	probeLog("TEST %s skew set", t.Name()) // PROBE
	waitFor(t, "the held alert", 5*time.Second, func() bool { return b.find(notify.EventSlotRetention, notify.KindAlert) != nil })
	if p := b.find(notify.EventSlotRetention, notify.KindAlert); p.Severity != "critical" ||
		!strings.Contains(p.Fact, "retains 60.0 GiB of WAL") || !strings.Contains(p.Next, "max_slot_wal_keep_size") {
		t.Errorf("alert = %+v", p)
	}
	e.mu.Lock()
	e.health.RetainedBytes = 1 << 30
	e.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	if b.find(notify.EventSlotRetention, notify.KindResolved) != nil {
		t.Fatal("resolved before 5 minutes clear")
	}
	b.skew.Store(int64(notify.HoldFor + notify.ClearFor + time.Minute))
	waitFor(t, "the resolved message", 5*time.Second, func() bool { return b.find(notify.EventSlotRetention, notify.KindResolved) != nil })
}

// TestNotifyFailover: an agent that takes over a lease its holder stopped
// renewing reports the failover; a graceful handover is not one.
func TestNotifyFailover(t *testing.T) {
	dir := newRepoDir(t)
	h := newHolders(t)
	lb, err := local.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	fb := &failingLocks{Backend: lb}
	start(t, Options{Config: testConfig("prod-pg"), Repo: openAs(t, dir, fb, "agent"), Host: "a", OnLease: h.hook("a")})
	waitFor(t, "a's lease", 5*time.Second, func() bool { return h.holder("prod-pg") == "a" })
	n, b := notifierFor(t)
	start(t, Options{Config: testConfig("prod-pg"), Repo: openAs(t, dir, nil, "agent"), Host: "b", OnLease: h.hook("b"), Notifier: n})
	fb.fail.Store(true) // a can no longer renew
	waitFor(t, "b's lease", fastTimings.Length+5*time.Second, func() bool { return h.holder("prod-pg") == "b" })
	waitFor(t, "the failover alert", 5*time.Second, func() bool { return b.find(notify.EventFailover, notify.KindAlert) != nil })
	if p := b.find(notify.EventFailover, notify.KindAlert); p.Severity != "warning" || !strings.Contains(p.Fact, "the agent on a stopped renewing") {
		t.Errorf("alert = %+v", p)
	}
	fb.fail.Store(false) // so a stops cleanly
}

// TestNotifyNoFailoverOnRelease: a lease released by a graceful stop is
// handed over without a failover alert.
func TestNotifyNoFailoverOnRelease(t *testing.T) {
	dir := newRepoDir(t)
	h := newHolders(t)
	a := start(t, Options{Config: testConfig("prod-pg"), Repo: openAs(t, dir, nil, "agent"), Host: "a", OnLease: h.hook("a")})
	waitFor(t, "a's lease", 5*time.Second, func() bool { return h.holder("prod-pg") == "a" })
	n, b := notifierFor(t)
	start(t, Options{Config: testConfig("prod-pg"), Repo: openAs(t, dir, nil, "agent"), Host: "b", OnLease: h.hook("b"), Notifier: n})
	a.stop(t)
	waitFor(t, "b's lease", 5*time.Second, func() bool { return h.holder("prod-pg") == "b" })
	time.Sleep(200 * time.Millisecond)
	if b.count(notify.EventFailover) != 0 {
		t.Errorf("a graceful handover alerted: %+v", b.alerts())
	}
}
