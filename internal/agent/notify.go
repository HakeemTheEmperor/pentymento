// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/crypto"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/lock"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/scheduler"
)

// IDOneFullSlot is the repository having a single full key slot.
const IDOneFullSlot msg.ID = "PTM-4006"

// shutdownFlush bounds the delivery of queued alerts while the agent
// stops; what is left waits in the outbox for the next process.
const shutdownFlush = 5 * time.Second

// severityOf maps a monitoring level to a severity.
func severityOf(level int) notify.Severity {
	if level == levelCritical {
		return notify.Critical
	}
	return notify.Warning
}

// state raises a held monitoring state at its level, or clears it.
func (a *Agent) state(ctx context.Context, event, target string, level int, fact, impact, next, cleared string) {
	if level == levelOK {
		a.o.Notifier.Clear(ctx, event, target, "", cleared)
		return
	}
	a.o.Notifier.Raise(ctx, notify.Condition{Event: event, Target: target, Severity: severityOf(level), State: true, Hold: true,
		Fact: fact, Impact: impact, Next: next})
}

// notifyGap reports a capture gap (PRD 7.12): critical, at once.
func (a *Agent) notifyGap(ctx context.Context, t Target, gap *engine.Gap, at time.Time) {
	span := "since the last checkpoint"
	if gap.From != "" || gap.To != "" {
		span = fmt.Sprintf("from %s to %s", orUnknown(string(gap.From)), orUnknown(string(gap.To)))
	}
	a.o.Notifier.Raise(ctx, notify.Condition{Event: notify.EventCaptureGap, Target: t.Name, Key: at.UTC().Format(time.RFC3339Nano),
		Severity: notify.Critical, ID: IDGap, Time: at,
		Fact:   fmt.Sprintf("log missing %s (%s)", span, gap.Reason),
		Impact: "point-in-time recovery cannot reach a time inside the gap",
		Next:   "nothing to start: the agent is taking a new base backup; pentym status " + t.Name + " shows the window"})
}

func orUnknown(s string) string {
	if s == "" {
		return "an unknown position"
	}
	return s
}

// notifyEvent reports a destructive event (PRD 7.12): critical, at once,
// with the restore command that undoes it.
func (a *Agent) notifyEvent(ctx context.Context, t Target, e repo.Event) {
	id := repo.EventID(e)
	ref := id
	if found, err := a.o.Repo.FindEvent(ctx, t.ID, id); err == nil {
		ref = fmt.Sprint(found.Number)
	}
	parts := []string{e.Type}
	if e.Object != "" {
		parts[0] += " " + e.Object
	}
	if e.XID != "" {
		parts = append(parts, "xid "+e.XID)
	}
	parts = append(parts, e.Time.UTC().Format("2006-01-02 15:04:05 MST"))
	a.o.Notifier.Raise(ctx, notify.Condition{Event: notify.EventDestructive, Target: t.Name, Key: id, Severity: notify.Critical,
		Time: e.Time, Objects: []string{e.Object, e.Database},
		Fact:   strings.Join(parts, " · "),
		Impact: "what it removed is still in the backups: restoring to just before it brings it back",
		Next:   "pentym restore " + t.Name + " --before-event " + ref})
}

// notifyFailover reports this agent taking over a lease another agent
// stopped renewing (PRD 7.12): a warning.
func (a *Agent) notifyFailover(ctx context.Context, t Target, from lock.Holder, gen uint64) {
	a.o.Notifier.Raise(ctx, notify.Condition{Event: notify.EventFailover, Target: t.Name, Severity: notify.Warning,
		Fact: fmt.Sprintf("the agent on %s stopped renewing the capture lease; the agent on %s took over (generation %d)",
			orUnknown(from.Host), a.o.Host, gen),
		Impact: "capture resumes from the last checkpoint; a gap, if any, is reported on its own",
		Next:   "find out why the agent on " + orUnknown(from.Host) + " stopped; pentym status " + t.Name})
}

// onDeadMan raises or clears the dead-man's switch for a target.
func (a *Agent) onDeadMan(ctx context.Context, t Target) func(scheduler.DeadMan) {
	return func(d scheduler.DeadMan) {
		if !d.Overdue {
			a.o.Notifier.Clear(ctx, notify.EventBackupOverdue, t.Name, "", "a backup succeeded again")
			return
		}
		a.o.Notifier.Raise(ctx, notify.Condition{Event: notify.EventBackupOverdue, Target: t.Name, Severity: notify.Critical, State: true,
			ID:     scheduler.IDBackupOverdue,
			Fact:   fmt.Sprintf("no successful backup since %s; the schedule allows %s", d.Since.UTC().Format("2006-01-02 15:04 MST"), d.After),
			Impact: "scheduled backups are not succeeding, so restores start from an ever older snapshot",
			Next:   "pentym backup " + t.Name + " takes one now; the agent's log says why the scheduled ones did not run"})
	}
}

// checkSlots raises or clears the single-full-slot warning (PRD 7.12).
func (a *Agent) checkSlots(ctx context.Context) {
	if a.o.Notifier == nil {
		return
	}
	slots, err := a.o.Repo.Slots(ctx)
	if err != nil {
		a.log.Warn("could not read the key slots", "error", err)
		return
	}
	full := 0
	for _, s := range slots {
		if s.Scope == crypto.ScopeFull {
			full++
		}
	}
	if full >= 2 {
		a.o.Notifier.Clear(ctx, notify.EventOneKeySlot, "", "", "the repository has more than one full key slot again")
		return
	}
	a.o.Notifier.Raise(ctx, notify.Condition{Event: notify.EventOneKeySlot, Severity: notify.Warning, State: true, ID: IDOneFullSlot,
		Fact:   fmt.Sprintf("the repository has only %d full key slot", full),
		Impact: "losing its passphrase or identity would make every backup unreadable",
		Next:   "pentym key add, or pentym key export --paper"})
}
