// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// Severity is how urgent an alert is.
type Severity int

// Severities, lowest first.
const (
	Info Severity = iota
	Warning
	Critical
)

func (s Severity) String() string {
	switch s {
	case Critical:
		return "critical"
	case Warning:
		return "warning"
	}
	return "info"
}

// ParseSeverity reads info, warning or critical.
func ParseSeverity(s string) (Severity, error) {
	switch s {
	case "info":
		return Info, nil
	case "warning":
		return Warning, nil
	case "critical":
		return Critical, nil
	}
	return Info, fmt.Errorf("%q is not a severity; use info, warning or critical", s)
}

// Event types (PRD 7.12); routes name them.
const (
	EventDestructive     = "destructive_event"
	EventVerifyFailed    = "verify_failed"
	EventCaptureGap      = "capture_gap"
	EventBackupOverdue   = "backup_overdue"
	EventSlotRetention   = "slot_retention"
	EventCaptureLag      = "capture_lag"
	EventCheckFailed     = "check_failed"
	EventBackupFailed    = "backup_failed"
	EventFailover        = "agent_failover"
	EventOplogWindow     = "oplog_window"
	EventPruneRefused    = "prune_refused"
	EventOneKeySlot      = "one_key_slot"
	EventBackupSucceeded = "backup_succeeded"
	EventVerifyPassed    = "verify_passed"
	EventPruneSummary    = "prune_summary"
)

// Condition is something a component reports (SDD 10.4): a one-off event,
// such as a failed backup, or a state that holds until it is cleared,
// such as capture lag.
type Condition struct {
	Event string
	// Target names the target; empty for the whole repository.
	Target string
	// Key tells apart conditions of one event and target, such as each
	// destructive event; empty when there is one.
	Key      string
	Severity Severity
	// State conditions hold until cleared and resolve with a message;
	// the rest are one-off events.
	State bool
	// Hold makes a state wait HoldFor before alerting and ClearFor before
	// resolving, for readings that flap.
	Hold bool
	// ID, Fact, Impact and Next are the message (Brand 11): what happened,
	// without the target; why it matters; what to do.
	ID                 msg.ID
	Fact, Impact, Next string
	// Objects are table, database or collection names in the text, which
	// notify.redact_object_names hides.
	Objects []string
	Time    time.Time
}

// Alert kinds.
const (
	KindAlert    = "alert"
	KindResolved = "resolved"
	KindTest     = "test"
	KindPing     = "ping"
)

// Alert is what a channel delivers.
type Alert struct {
	Kind     string    `json:"kind"`
	Event    string    `json:"event"`
	Target   string    `json:"target,omitempty"`
	Key      string    `json:"key,omitempty"`
	Severity string    `json:"severity"`
	ID       msg.ID    `json:"message_id,omitempty"`
	Fact     string    `json:"fact"`
	Impact   string    `json:"impact,omitempty"`
	Next     string    `json:"next,omitempty"`
	Time     time.Time `json:"time"`
	// Since is when a state began; Repeats how many more times an event
	// happened since the last alert, grouped into this one.
	Since   time.Time `json:"since,omitzero"`
	Repeats int       `json:"repeats,omitempty"`
	Host    string    `json:"host,omitempty"`
}

func alertOf(kind string, c Condition, now time.Time) Alert {
	t := c.Time
	if t.IsZero() {
		t = now
	}
	return Alert{Kind: kind, Event: c.Event, Target: c.Target, Key: c.Key, Severity: c.Severity.String(),
		ID: c.ID, Fact: c.Fact, Impact: c.Impact, Next: c.Next, Time: t.UTC()}
}

// redact replaces object names in the condition's text.
func redact(c Condition) Condition {
	for _, o := range c.Objects {
		if o == "" {
			continue
		}
		c.Fact = strings.ReplaceAll(c.Fact, o, "[redacted]")
		c.Impact = strings.ReplaceAll(c.Impact, o, "[redacted]")
		c.Next = strings.ReplaceAll(c.Next, o, "[redacted]")
	}
	c.Objects = nil
	return c
}

// Text writes an alert as Brand 11 lays messages out:
//
//	✗ prod-pg: DROP TABLE public.orders · xid 8812 · 14:03:12 WAT
//	  last safe point 14:03:11 WAT · PITR coverage OK
//	→ pentym restore prod-pg --before-event 3
func (a Alert) Text() string {
	var b strings.Builder
	sym := map[string]string{"critical": "✗", "warning": "!", "info": "✓"}[a.Severity]
	fact := a.Fact
	switch a.Kind {
	case KindResolved:
		sym = "✓"
	case KindTest:
		fact = "test: " + fact
	}
	b.WriteString(sym + " ")
	if a.Target != "" {
		b.WriteString(a.Target + ": ")
	}
	b.WriteString(fact)
	if a.Repeats > 0 {
		fmt.Fprintf(&b, " (and %d more %s in the last hour)", a.Repeats, plural(a.Repeats, "time", "times"))
	}
	if a.Impact != "" && a.Kind != KindResolved {
		b.WriteString("\n  " + a.Impact)
	}
	if a.Next != "" && a.Kind != KindResolved {
		b.WriteString("\n→ " + a.Next)
	}
	return b.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
