// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"time"
)

// Anti-fatigue timings (PRD 9.1).
const (
	// HoldFor is how long a flapping state must hold before it alerts.
	HoldFor = 2 * time.Minute
	// ClearFor is how long it must stay clear before it resolves.
	ClearFor = 5 * time.Minute
	// GroupFor is how long repeats of an event are grouped into one alert.
	GroupFor = time.Hour
)

// entry is what the tracker remembers of one condition.
type entry struct {
	Cond Condition `json:"cond"`
	// Active: a state that has not cleared (or is waiting out ClearFor).
	Active    bool      `json:"active"`
	FirstSeen time.Time `json:"first_seen"`
	// ClearedAt is when a held state cleared, while it waits out
	// ClearFor.
	ClearedAt time.Time `json:"cleared_at,omitzero"`
	// Sent and SentSeverity: an alert went out, at that severity.
	Sent         bool      `json:"sent"`
	SentSeverity Severity  `json:"sent_severity"`
	LastSent     time.Time `json:"last_sent,omitzero"`
	// Suppressed counts repeats of an event held back since LastSent.
	Suppressed int `json:"suppressed,omitempty"`
}

// tracker applies the hold, clear and grouping rules (SDD 10.4). It is
// plain data, kept on disk between processes.
type tracker struct {
	Entries map[string]*entry `json:"entries"`
}

func condKey(event, target, key string) string { return event + "\x00" + target + "\x00" + key }

// raise records a condition and returns the alerts it causes now.
func (t *tracker) raise(c Condition, now time.Time) []Alert {
	if t.Entries == nil {
		t.Entries = map[string]*entry{}
	}
	k := condKey(c.Event, c.Target, c.Key)
	e := t.Entries[k]
	if !c.State {
		if e != nil && e.Sent && now.Sub(e.LastSent) < GroupFor && c.Severity <= e.SentSeverity {
			e.Cond = c
			e.Suppressed++
			return nil
		}
		a := alertOf(KindAlert, c, now)
		if e != nil && now.Sub(e.LastSent) >= GroupFor {
			a.Repeats = e.Suppressed // held back, and no tick has sent them yet
		}
		t.Entries[k] = &entry{Cond: c, FirstSeen: now, Sent: true, SentSeverity: c.Severity, LastSent: now}
		return []Alert{a}
	}
	if e == nil {
		e = &entry{FirstSeen: now}
		t.Entries[k] = e
	}
	if !e.Active {
		e.Active, e.FirstSeen = true, now
	}
	e.ClearedAt = time.Time{} // cleared and back within ClearFor: flapping, no new alert
	e.Cond = c
	return t.due(e, now)
}

// due alerts for an active state once its hold has passed, and again when
// it gets worse.
func (t *tracker) due(e *entry, now time.Time) []Alert {
	c := e.Cond
	if !e.Active || !e.ClearedAt.IsZero() || (e.Sent && c.Severity <= e.SentSeverity) {
		return nil
	}
	if c.Hold && !e.Sent && now.Sub(e.FirstSeen) < HoldFor {
		return nil
	}
	e.Sent, e.SentSeverity, e.LastSent = true, c.Severity, now
	a := alertOf(KindAlert, c, now)
	a.Since = e.FirstSeen.UTC()
	return []Alert{a}
}

// clear records that a state no longer holds, with the fact of the
// resolved message.
func (t *tracker) clear(event, target, key, fact string, now time.Time) []Alert {
	k := condKey(event, target, key)
	e := t.Entries[k]
	if e == nil || !e.Active {
		return nil
	}
	if !e.Sent {
		delete(t.Entries, k) // never alerted: nothing to resolve
		return nil
	}
	e.Cond.Fact = fact
	if e.Cond.Hold {
		if e.ClearedAt.IsZero() {
			e.ClearedAt = now
		}
		return nil
	}
	delete(t.Entries, k)
	return []Alert{resolved(e, now)}
}

func resolved(e *entry, now time.Time) Alert {
	a := alertOf(KindResolved, e.Cond, now)
	a.Time, a.Since = now.UTC(), e.FirstSeen.UTC()
	return a
}

// tick sends what time has made due: held states past HoldFor, cleared
// states past ClearFor, and grouped repeats once GroupFor has passed. It
// forgets one-off events whose grouping window has ended.
func (t *tracker) tick(now time.Time) []Alert {
	var out []Alert
	for k, e := range t.Entries {
		switch {
		case !e.Cond.State:
			if now.Sub(e.LastSent) < GroupFor {
				continue
			}
			if e.Suppressed > 0 {
				a := alertOf(KindAlert, e.Cond, now)
				a.Repeats = e.Suppressed
				out = append(out, a)
			}
			delete(t.Entries, k)
		case !e.ClearedAt.IsZero():
			if now.Sub(e.ClearedAt) >= ClearFor {
				out = append(out, resolved(e, now))
				delete(t.Entries, k)
			}
		default:
			out = append(out, t.due(e, now)...)
		}
	}
	return out
}
