// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// Channel types (PRD 7.12).
const (
	ChannelSlack     = "slack"
	ChannelWebhook   = "webhook"
	ChannelHeartbeat = "heartbeat"
)

// Severities are the alert severities, lowest first.
var Severities = []string{"info", "warning", "critical"}

// NotifyEvents are the event types alerts are raised for, which routes
// can name (PRD 7.12).
var NotifyEvents = []string{
	"destructive_event", "verify_failed", "capture_gap", "backup_overdue", "slot_retention", "capture_lag", "check_failed",
	"backup_failed", "agent_failover", "oplog_window", "prune_refused", "one_key_slot",
	"backup_succeeded", "verify_passed", "prune_summary",
}

// HeartbeatJobs are the jobs a heartbeat channel can ping for.
var HeartbeatJobs = []string{"backup", "verify", "prune", "check"}

// Notify configures notifications (PRD 7.12).
type Notify struct {
	// RedactObjectNames hides table and collection names in alerts.
	RedactObjectNames bool `yaml:"redact_object_names"`
	// Channels are the places alerts go, by name.
	Channels map[string]Channel `yaml:"channels"`
	// Routes send alerts to channels. Without any, every slack and
	// webhook channel gets every alert of warning severity and above.
	Routes []Route `yaml:"routes"`
}

// Channel is one notification channel.
type Channel struct {
	// Type is slack, webhook or heartbeat.
	Type string `yaml:"type"`
	// URL is a secret reference to the channel's URL: a Slack incoming
	// webhook, the webhook endpoint, or the heartbeat ping URL. It must
	// use https, except on the loopback interface.
	URL secrets.Ref `yaml:"url"`
	// Secret is a reference to the key webhook payloads are signed with
	// (X-Pentym-Signature); webhook channels only, optional.
	Secret secrets.Ref `yaml:"secret"`
	// Jobs are the jobs whose successful runs a heartbeat channel pings
	// for; empty means backup.
	Jobs []string `yaml:"jobs"`
	// Targets limit a heartbeat channel to these targets; empty means all.
	Targets []string `yaml:"targets"`
}

// PingJobs returns the jobs a heartbeat channel pings for.
func (c Channel) PingJobs() []string {
	if len(c.Jobs) == 0 {
		return []string{"backup"}
	}
	return c.Jobs
}

// Route sends matching alerts to channels.
type Route struct {
	Channels []string `yaml:"channels"`
	// Targets and Events limit the route; empty means all.
	Targets []string `yaml:"targets"`
	Events  []string `yaml:"events"`
	// MinSeverity is info, warning or critical; empty means warning.
	MinSeverity string `yaml:"min_severity"`
}

// Minimum returns the route's minimum severity.
func (r Route) Minimum() string {
	if r.MinSeverity == "" {
		return "warning"
	}
	return r.MinSeverity
}

// RoutesOrDefault returns the configured routes, or the default: every
// slack and webhook channel, warning and above.
func (n Notify) RoutesOrDefault() []Route {
	if len(n.Routes) > 0 {
		return n.Routes
	}
	var names []string
	for name, c := range n.Channels {
		if c.Type != ChannelHeartbeat {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	return []Route{{Channels: names}}
}

var channelNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func (n Notify) validate(targets map[string]Target) error {
	names := make([]string, 0, len(n.Channels))
	for name := range n.Channels {
		names = append(names, name)
	}
	sort.Strings(names)
	known := func(list []string, kind string, ok func(string) bool) error {
		for _, v := range list {
			if !ok(v) {
				return fmt.Errorf("%s %q", kind, v)
			}
		}
		return nil
	}
	isTarget := func(s string) bool { _, ok := targets[s]; return ok }
	for _, name := range names {
		c := n.Channels[name]
		where := "notify.channels." + name
		if !channelNameRE.MatchString(name) {
			return fmt.Errorf("channel name %q must be lowercase letters, digits, - and _", name)
		}
		switch c.Type {
		case ChannelSlack, ChannelWebhook, ChannelHeartbeat:
		case "":
			return fmt.Errorf("%s has no type; set type: slack, webhook or heartbeat", where)
		default:
			return fmt.Errorf("%s: type must be slack, webhook or heartbeat, not %q", where, c.Type)
		}
		if c.URL.IsZero() {
			return fmt.Errorf("%s needs url, a secret reference such as env:SLACK_WEBHOOK_URL", where)
		}
		if !c.Secret.IsZero() && c.Type != ChannelWebhook {
			return fmt.Errorf("%s: secret signs webhook payloads; a %s channel has none", where, c.Type)
		}
		if c.Type != ChannelHeartbeat && (len(c.Jobs) > 0 || len(c.Targets) > 0) {
			return fmt.Errorf("%s: jobs and targets are for heartbeat channels; route %s alerts with notify.routes", where, c.Type)
		}
		if err := known(c.Jobs, where+": jobs: not a job:", func(s string) bool { return slices.Contains(HeartbeatJobs, s) }); err != nil {
			return fmt.Errorf("%w; use %s", err, strings.Join(HeartbeatJobs, ", "))
		}
		if err := known(c.Targets, where+": targets: no target", isTarget); err != nil {
			return err
		}
	}
	for i, r := range n.Routes {
		where := fmt.Sprintf("notify.routes[%d]", i)
		if len(r.Channels) == 0 {
			return fmt.Errorf("%s names no channels", where)
		}
		for _, ch := range r.Channels {
			c, ok := n.Channels[ch]
			if !ok {
				return fmt.Errorf("%s: no channel %q under notify.channels", where, ch)
			}
			if c.Type == ChannelHeartbeat {
				return fmt.Errorf("%s: %s is a heartbeat channel, which pings after successful jobs rather than taking alerts", where, ch)
			}
		}
		if err := known(r.Targets, where+": targets: no target", isTarget); err != nil {
			return err
		}
		if err := known(r.Events, where+": events: not an event:", func(s string) bool { return slices.Contains(NotifyEvents, s) }); err != nil {
			return fmt.Errorf("%w; see the list in the configuration reference", err)
		}
		if r.MinSeverity != "" && !slices.Contains(Severities, r.MinSeverity) {
			return fmt.Errorf("%s: min_severity must be info, warning or critical, not %q", where, r.MinSeverity)
		}
	}
	return nil
}
