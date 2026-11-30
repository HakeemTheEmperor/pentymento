// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func lag(sev Severity) Condition {
	return Condition{Event: EventCaptureLag, Target: "prod-pg", Severity: sev, State: true, Hold: true, Fact: "capture lags 6m"}
}

func kinds(as []Alert) string {
	s := ""
	for _, a := range as {
		s += a.Kind + "/" + a.Severity + " "
	}
	return s
}

// TestHeldState: a flapping reading alerts only after holding 2 min,
// escalates at once, and resolves only after 5 min clear.
func TestHeldState(t *testing.T) {
	var tr tracker
	if got := tr.raise(lag(Warning), t0); len(got) != 0 {
		t.Fatalf("alerted at once: %v", kinds(got))
	}
	if got := tr.tick(t0.Add(HoldFor - time.Second)); len(got) != 0 {
		t.Fatalf("alerted before the hold: %v", kinds(got))
	}
	got := tr.tick(t0.Add(HoldFor))
	if len(got) != 1 || got[0].Kind != KindAlert || got[0].Severity != "warning" || !got[0].Since.Equal(t0) {
		t.Fatalf("after the hold: %+v", got)
	}
	if got := tr.raise(lag(Warning), t0.Add(3*time.Minute)); len(got) != 0 {
		t.Errorf("a repeat of the same level alerted again: %v", kinds(got))
	}
	if got := tr.raise(lag(Critical), t0.Add(4*time.Minute)); len(got) != 1 || got[0].Severity != "critical" {
		t.Errorf("escalation: %v", kinds(got))
	}
	if got := tr.raise(lag(Warning), t0.Add(5*time.Minute)); len(got) != 0 {
		t.Errorf("a lower level alerted: %v", kinds(got))
	}
	// Clear, back within 5 min (flapping): no new alert, no resolved one.
	if got := tr.clear(EventCaptureLag, "prod-pg", "", "capture lag is back to normal", t0.Add(6*time.Minute)); len(got) != 0 {
		t.Errorf("resolved at once: %v", kinds(got))
	}
	if got := tr.tick(t0.Add(9 * time.Minute)); len(got) != 0 {
		t.Errorf("resolved before 5 min: %v", kinds(got))
	}
	if got := tr.raise(lag(Critical), t0.Add(10*time.Minute)); len(got) != 0 {
		t.Errorf("flapping back alerted again: %v", kinds(got))
	}
	tr.clear(EventCaptureLag, "prod-pg", "", "capture lag is back to normal", t0.Add(11*time.Minute))
	got = tr.tick(t0.Add(16 * time.Minute))
	if len(got) != 1 || got[0].Kind != KindResolved || got[0].Fact != "capture lag is back to normal" {
		t.Fatalf("after 5 min clear: %+v", got)
	}
	if len(tr.Entries) != 0 {
		t.Errorf("entries left: %+v", tr.Entries)
	}
	// A reading that clears within the hold never alerts or resolves.
	tr.raise(lag(Critical), t0)
	tr.clear(EventCaptureLag, "prod-pg", "", "fine", t0.Add(time.Minute))
	if got := tr.tick(t0.Add(time.Hour)); len(got) != 0 || len(tr.Entries) != 0 {
		t.Errorf("a short blip: %v, %d entries", kinds(got), len(tr.Entries))
	}
}

// TestUnheldState: a state without hold, such as the dead-man's switch,
// alerts and resolves at once.
func TestUnheldState(t *testing.T) {
	var tr tracker
	c := Condition{Event: EventBackupOverdue, Target: "prod-pg", Severity: Critical, State: true, Fact: "no backup for 37h"}
	if got := tr.raise(c, t0); len(got) != 1 || got[0].Severity != "critical" {
		t.Fatalf("raise: %v", kinds(got))
	}
	if got := tr.raise(c, t0.Add(time.Hour)); len(got) != 0 {
		t.Errorf("raised again: %v", kinds(got))
	}
	if got := tr.clear(EventBackupOverdue, "prod-pg", "", "a backup succeeded", t0.Add(2*time.Hour)); len(got) != 1 || got[0].Kind != KindResolved {
		t.Errorf("clear: %v", kinds(got))
	}
	if got := tr.clear(EventBackupOverdue, "prod-pg", "", "again", t0.Add(3*time.Hour)); len(got) != 0 {
		t.Errorf("cleared twice: %v", kinds(got))
	}
}

// TestEvents: one-off events alert at once; repeats within an hour are
// grouped into one alert with a count.
func TestEvents(t *testing.T) {
	var tr tracker
	failed := Condition{Event: EventBackupFailed, Target: "prod-pg", Severity: Warning, Fact: "backup failed"}
	if got := tr.raise(failed, t0); len(got) != 1 {
		t.Fatalf("first: %v", kinds(got))
	}
	for i := 1; i <= 3; i++ {
		if got := tr.raise(failed, t0.Add(time.Duration(i)*10*time.Minute)); len(got) != 0 {
			t.Fatalf("repeat %d alerted: %v", i, kinds(got))
		}
	}
	if got := tr.tick(t0.Add(59 * time.Minute)); len(got) != 0 {
		t.Fatalf("grouped before the hour: %v", kinds(got))
	}
	got := tr.tick(t0.Add(time.Hour))
	if len(got) != 1 || got[0].Repeats != 3 {
		t.Fatalf("after the hour: %+v", got)
	}
	if len(tr.Entries) != 0 {
		t.Errorf("the event was not forgotten: %+v", tr.Entries)
	}
	// Repeats held back, then a new one after the hour with no tick in
	// between (one-shot commands): the new alert carries the count.
	tr.raise(failed, t0)
	tr.raise(failed, t0.Add(time.Minute))
	if got := tr.raise(failed, t0.Add(2*time.Hour)); len(got) != 1 || got[0].Repeats != 1 {
		t.Errorf("late repeat: %+v", got)
	}
	// Each destructive event is its own: none is grouped.
	for i, key := range []string{"e1", "e2"} {
		c := Condition{Event: EventDestructive, Target: "prod-pg", Key: key, Severity: Critical, Fact: "DROP TABLE"}
		if got := tr.raise(c, t0.Add(time.Duration(i)*time.Second)); len(got) != 1 {
			t.Errorf("destructive event %s: %v", key, kinds(got))
		}
	}
	// A worse repeat is not held back.
	tr = tracker{}
	tr.raise(Condition{Event: EventVerifyFailed, Target: "t", Severity: Warning}, t0)
	if got := tr.raise(Condition{Event: EventVerifyFailed, Target: "t", Severity: Critical}, t0.Add(time.Minute)); len(got) != 1 {
		t.Errorf("worse repeat: %v", kinds(got))
	}
}

func TestText(t *testing.T) {
	a := Alert{Kind: KindAlert, Target: "prod-pg", Severity: "critical", Fact: "DROP TABLE public.orders · xid 8812 · 14:03:12 WAT",
		Impact: "last safe point 14:03:11 WAT · PITR coverage OK", Next: "pentym restore prod-pg --before-event 3"}
	want := "✗ prod-pg: DROP TABLE public.orders · xid 8812 · 14:03:12 WAT\n  last safe point 14:03:11 WAT · PITR coverage OK\n→ pentym restore prod-pg --before-event 3"
	if got := a.Text(); got != want {
		t.Errorf("Text =\n%s\nwant\n%s", got, want)
	}
	a.Kind, a.Fact = KindResolved, "capture lag is back to normal"
	if got := a.Text(); got != "✓ prod-pg: capture lag is back to normal" {
		t.Errorf("resolved = %q", got)
	}
	r := redact(Condition{Fact: "DROP TABLE public.orders", Next: "restore public.orders", Objects: []string{"public.orders"}})
	if r.Fact != "DROP TABLE [redacted]" || r.Next != "restore [redacted]" {
		t.Errorf("redacted = %+v", r)
	}
}
