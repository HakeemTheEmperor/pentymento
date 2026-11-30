// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/notify"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// messageOf splits an error into a message's parts: its own when it is a
// *msg.Error, otherwise its text, on one line and scrubbed of secrets.
func messageOf(err error) (id msg.ID, fact, next string) {
	var me *msg.Error
	if errors.As(err, &me) {
		return me.Message.ID, me.Message.Fact, me.Message.Next
	}
	text := secrets.Scrub(err.Error())
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	return "", text, ""
}

// notifyBackup reports a backup's outcome (PRD 7.12): a failure as a
// warning, a success as info, a heartbeat ping, and the end of any
// dead-man's switch alert. A backup stopped with its context (the agent
// shutting down) is not a failure to report.
func notifyBackup(ctx context.Context, n *notify.Notifier, target string, res *BackupResult, err error) {
	if n == nil || (err != nil && ctx.Err() != nil) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		id, fact, next := messageOf(err)
		if next == "" {
			next = "pentym doctor " + target + ", then pentym backup " + target
		}
		n.Raise(ctx, notify.Condition{Event: notify.EventBackupFailed, Target: target, Severity: notify.Warning, ID: id,
			Fact: "backup failed: " + fact, Impact: "the newest snapshot is older than the schedule expects", Next: next})
		return
	}
	s := res.Snapshot
	n.Raise(ctx, notify.Condition{Event: notify.EventBackupSucceeded, Target: target, Severity: notify.Info,
		Fact: fmt.Sprintf("backup %s stored (%s in %s)", s.ID, bytesText(s.TotalSize()), res.Duration.Round(time.Second))})
	n.Clear(ctx, notify.EventBackupOverdue, target, "", "backup "+s.ID+" succeeded")
	n.Succeeded(ctx, "backup", target)
}

// notifyVerify reports a verify run: a failure is critical and immediate,
// a pass is info and a heartbeat ping. A run that could not run at all is
// reported by the command, not here.
func notifyVerify(ctx context.Context, n *notify.Notifier, target string, res *repo.VerifyResult) {
	if n == nil || res == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if res.Passed {
		n.Raise(ctx, notify.Condition{Event: notify.EventVerifyPassed, Target: target, Severity: notify.Info,
			Fact: fmt.Sprintf("verify (%s) passed on snapshot %s", res.Preset, res.Snapshot)})
		n.Succeeded(ctx, "verify", target)
		return
	}
	level, why := "", ""
	if len(res.Levels) > 0 {
		last := res.Levels[len(res.Levels)-1]
		level = " at " + last.Level
		if len(last.Problems) > 0 {
			why = ": " + last.Problems[0]
		}
	}
	n.Raise(ctx, notify.Condition{Event: notify.EventVerifyFailed, Target: target, Severity: notify.Critical, ID: IDVerifyFailed,
		Fact:   fmt.Sprintf("verify (%s) failed%s on snapshot %s%s", res.Preset, level, res.Snapshot, why),
		Impact: "this snapshot was not marked verified, so it is not proven to restore",
		Next:   "pentym check " + target + ", then pentym verify " + target + " to run it again"})
}

// bytesText writes a size in binary units, such as 1.2 GiB.
func bytesText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
