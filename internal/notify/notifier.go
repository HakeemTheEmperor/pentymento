// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// IDUndelivered is a notification that could not be delivered.
const IDUndelivered msg.ID = "PTM-9001"

// Delivery timings (PRD 9.1).
const (
	// MinBackoff and MaxBackoff bound the wait between attempts.
	MinBackoff = time.Second
	MaxBackoff = 5 * time.Minute
	// GiveUpAfter is when an undelivered message is dropped.
	GiveUpAfter = 24 * time.Hour
	// tickEvery is how often a running notifier applies the timings and
	// delivers.
	tickEvery = 15 * time.Second
)

// Attempt is one delivery attempt, for the journal.
type Attempt struct {
	Channel string
	Alert   Alert
	// Err is why it failed; nil when it was delivered.
	Err error
	// GaveUp: the message was dropped after GiveUpAfter.
	GaveUp bool
}

// Options configure a Notifier.
type Options struct {
	Config config.Notify
	// WorkDir holds the outbox and condition state, shared by every
	// pentym process on the machine that uses it.
	WorkDir  string
	Host     string
	Resolver secrets.Resolver
	// Journal records each delivery attempt; nil records nothing.
	Journal func(ctx context.Context, a Attempt)
	Client  *http.Client
	Log     *slog.Logger
	Version string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// TickEvery is how often Run applies the timings and delivers; zero
	// means 15 s.
	TickEvery time.Duration
}

// Notifier raises conditions and delivers alerts (SDD 10.4). Its methods
// never fail or block the work that calls them: problems are logged, and
// undelivered alerts wait in the outbox. A nil Notifier does nothing.
type Notifier struct {
	o     Options
	store store
	send  sender
}

// New returns a notifier, or nil when no channel is configured.
func New(o Options) *Notifier {
	if len(o.Config.Channels) == 0 {
		return nil
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: requestTimeout}
	}
	if o.TickEvery <= 0 {
		o.TickEvery = tickEvery
	}
	return &Notifier{o: o, store: store{dir: filepath.Join(o.WorkDir, "notify")},
		send: sender{client: o.Client, resolver: o.Resolver, version: o.Version, now: o.Now}}
}

// Raise reports a condition: a one-off event, or a state that holds until
// Clear.
func (n *Notifier) Raise(ctx context.Context, c Condition) {
	if n == nil {
		return
	}
	if n.o.Config.RedactObjectNames {
		c = redact(c)
	}
	probeLog("raise %s %s %s", n.o.WorkDir, c.Event, c.Severity) // PROBE
	n.track(ctx, func(t *tracker, now time.Time) []Alert { return t.raise(c, now) })
}

// Clear reports that a state no longer holds; fact says so, for the
// resolved message, such as "capture lag is back to normal".
func (n *Notifier) Clear(ctx context.Context, event, target, key, fact string) {
	if n == nil {
		return
	}
	n.track(ctx, func(t *tracker, now time.Time) []Alert { return t.clear(event, target, key, fact, now) })
}

// Succeeded reports a job's successful run, for heartbeat pings.
func (n *Notifier) Succeeded(_ context.Context, job, target string) {
	if n == nil {
		return
	}
	now := n.o.Now()
	for _, name := range sortedChannels(n.o.Config) {
		ch := n.o.Config.Channels[name]
		if ch.Type != config.ChannelHeartbeat || !slices.Contains(ch.PingJobs(), job) ||
			(len(ch.Targets) > 0 && !slices.Contains(ch.Targets, target)) {
			continue
		}
		a := Alert{Kind: KindPing, Event: job, Target: target, Severity: "info", Fact: job + " succeeded", Time: now.UTC(), Host: n.o.Host}
		n.queue(name, a, now)
	}
}

// track applies fn to the shared condition state and queues the alerts
// it returns.
func (n *Notifier) track(_ context.Context, fn func(*tracker, time.Time) []Alert) {
	now := n.o.Now()
	var alerts []Alert
	t0 := time.Now() // PROBE
	if err := n.store.update(func(t *tracker) { alerts = fn(t, now) }); err != nil {
		probeLog("UPDATE-ERR %s after %s: %v", n.o.WorkDir, time.Since(t0), err) // PROBE
		n.o.Log.Error("could not update the notification state", "error", err)
		return
	}
	if d := time.Since(t0); len(alerts) > 0 || d > 500*time.Millisecond { // PROBE
		probeLog("update %s alerts %d took %s", n.o.WorkDir, len(alerts), d)
	}
	n.route(alerts, now)
}

// route queues each alert for the channels its routes name.
func (n *Notifier) route(alerts []Alert, now time.Time) {
	for _, a := range alerts {
		a.Host = n.o.Host
		sev, _ := ParseSeverity(a.Severity)
		seen := map[string]bool{}
		for _, r := range n.o.Config.RoutesOrDefault() {
			minSev, _ := ParseSeverity(r.Minimum())
			if sev < minSev || (len(r.Events) > 0 && !slices.Contains(r.Events, a.Event)) ||
				(len(r.Targets) > 0 && !slices.Contains(r.Targets, a.Target)) {
				continue
			}
			for _, ch := range r.Channels {
				if !seen[ch] {
					seen[ch] = true
					n.queue(ch, a, now)
				}
			}
		}
	}
}

func (n *Notifier) queue(channel string, a Alert, now time.Time) {
	m := message{ID: newID(now), Channel: channel, Alert: a, Created: now.UTC(), Next: now.UTC()}
	if err := n.store.put(m); err != nil {
		probeLog("PUT-ERR %s %s: %v", n.o.WorkDir, a.Event, err) // PROBE
		n.o.Log.Error("could not queue a notification", "channel", channel, "event", a.Event, "error", err)
	}
}

// Tick sends what time has made due: held states, resolved states and
// grouped repeats.
func (n *Notifier) Tick(ctx context.Context) {
	if n == nil {
		return
	}
	n.track(ctx, func(t *tracker, now time.Time) []Alert { return t.tick(now) })
}

// Flush ticks, then delivers the outbox's due messages until it is empty
// or budget has passed; what is left waits for a later flush, here or in
// another process. It returns how many messages are still waiting to be
// retried.
func (n *Notifier) Flush(ctx context.Context, budget time.Duration) int {
	if n == nil {
		return 0
	}
	// Detached from ctx: a command that was interrupted still delivers
	// what it raised, within the budget.
	return n.flush(context.WithoutCancel(ctx), budget)
}

// flush is Flush within ctx.
func (n *Notifier) flush(ctx context.Context, budget time.Duration) int {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	n.Tick(ctx)
	waiting := 0
	for ctx.Err() == nil {
		c, ok, err := n.store.claimNext(n.o.Now())
		if err != nil {
			probeLog("CLAIM-ERR %s: %v", n.o.WorkDir, err) // PROBE
			n.o.Log.Error("could not read the notification outbox", "error", err)
			break
		}
		if !ok {
			break
		}
		if !n.deliver(ctx, c) {
			waiting++
		}
	}
	return waiting
}

// deliver makes one attempt, and reports whether the message is done
// with: delivered, dropped, or given up on.
func (n *Notifier) deliver(ctx context.Context, c claimed) bool {
	m := c.m
	ch, ok := n.o.Config.Channels[m.Channel]
	if !ok {
		c.done() // the channel was removed from the config
		return true
	}
	err := n.send.send(ctx, m.Channel, ch, m)
	probeLog("deliver %s %s %s err %v", n.o.WorkDir, m.Alert.Event, m.Alert.Kind, err) // PROBE
	now := n.o.Now()
	m.Attempts++
	if err == nil {
		c.done()
		n.journal(ctx, Attempt{Channel: m.Channel, Alert: m.Alert})
		return true
	}
	m.LastError = secrets.Scrub(err.Error())
	if now.Sub(m.Created) >= GiveUpAfter {
		c.done()
		n.o.Log.Error("gave up delivering a notification", "id", string(IDUndelivered), "channel", m.Channel, "event", m.Alert.Event, "error", err)
		n.journal(ctx, Attempt{Channel: m.Channel, Alert: m.Alert, Err: err, GaveUp: true})
		return true
	}
	m.Next = now.Add(backoff(m.Attempts)).UTC()
	n.o.Log.Warn("could not deliver a notification; it will be retried", "channel", m.Channel, "event", m.Alert.Event,
		"attempt", m.Attempts, "retry_at", m.Next, "error", err)
	n.journal(ctx, Attempt{Channel: m.Channel, Alert: m.Alert, Err: err})
	if rerr := c.release(m); rerr != nil {
		n.o.Log.Error("could not keep a notification for a retry", "error", rerr)
	}
	return false
}

func (n *Notifier) journal(ctx context.Context, a Attempt) {
	if n.o.Journal != nil {
		n.o.Journal(context.WithoutCancel(ctx), a)
	}
}

// backoff is the wait after a number of failed attempts: MinBackoff
// after the first, doubling up to MaxBackoff, with ±20% jitter.
func backoff(attempts int) time.Duration {
	d := MaxBackoff
	if attempts >= 1 && attempts < 20 {
		d = min(MaxBackoff, MinBackoff<<(attempts-1))
	}
	j := 0.8 + 0.4*rand.Float64() // #nosec G404 -- jitter, not security
	return time.Duration(float64(d) * j)
}

// Run ticks and delivers until ctx ends, for the agent.
func (n *Notifier) Run(ctx context.Context) {
	if n == nil {
		return
	}
	t := time.NewTicker(n.o.TickEvery)
	defer t.Stop()
	for {
		n.flush(ctx, max(n.o.TickEvery, requestTimeout))
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Test sends a sample alert of a severity to one channel now, without the
// outbox, and returns the delivery's error (pentym notify test).
func (n *Notifier) Test(ctx context.Context, channel string, sev Severity) error {
	if n == nil {
		return errors.New("no notification channels are configured")
	}
	ch, ok := n.o.Config.Channels[channel]
	if !ok {
		return fmt.Errorf("no channel %q under notify.channels", channel)
	}
	now := n.o.Now()
	a := Alert{Kind: KindTest, Event: "test", Severity: sev.String(), Host: n.o.Host, Time: now.UTC(),
		Fact: "pentym can reach this channel", Next: "nothing to do: this was a test from pentym notify test"}
	if ch.Type == config.ChannelHeartbeat {
		a.Kind = KindPing
	}
	m := message{ID: newID(now), Channel: channel, Alert: a, Created: now.UTC()}
	err := n.send.send(ctx, channel, ch, m)
	n.journal(ctx, Attempt{Channel: channel, Alert: a, Err: err})
	return err
}

func sortedChannels(c config.Notify) []string {
	names := make([]string, 0, len(c.Channels))
	for name := range c.Channels {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
