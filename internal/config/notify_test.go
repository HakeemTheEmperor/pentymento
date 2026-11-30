// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestNotify(t *testing.T) {
	dir := files(t, map[string]string{"config.yaml": `
targets:
  prod-pg:
    engine: postgres
notify:
  redact_object_names: true
  channels:
    team-slack:
      type: slack
      url: env:SLACK_URL
    ops-hook:
      type: webhook
      url: env:HOOK_URL
      secret: env:HOOK_SECRET
    hc:
      type: heartbeat
      url: env:HC_URL
      targets: [prod-pg]
  routes:
    - channels: [ops-hook]
      targets: [prod-pg]
      events: [destructive_event, verify_failed]
      min_severity: info
`})
	c, err := Load(filepath.Join(dir, "config.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	n := c.Notify
	if !n.RedactObjectNames || len(n.Channels) != 3 || n.Channels["ops-hook"].Secret.String() != "env:HOOK_SECRET" {
		t.Errorf("notify = %+v", n)
	}
	if got := n.Channels["hc"].PingJobs(); !slices.Equal(got, []string{"backup"}) {
		t.Errorf("default ping jobs = %v", got)
	}
	if r := n.RoutesOrDefault(); len(r) != 1 || r[0].Minimum() != "info" || r[0].Channels[0] != "ops-hook" {
		t.Errorf("routes = %+v", r)
	}
	// Without routes, every alert channel gets warning and above.
	n.Routes = nil
	if r := n.RoutesOrDefault(); len(r) != 1 || !slices.Equal(r[0].Channels, []string{"ops-hook", "team-slack"}) || r[0].Minimum() != "warning" {
		t.Errorf("default routes = %+v", r)
	}
}

func TestNotifyInvalid(t *testing.T) {
	for _, tt := range []struct{ yaml, want string }{
		{"channels:\n    a:\n      url: env:U", "notify.channels.a has no type"},
		{"channels:\n    a:\n      type: email\n      url: env:U", `type must be slack, webhook or heartbeat, not "email"`},
		{"channels:\n    a:\n      type: slack", "notify.channels.a needs url"},
		{"channels:\n    a:\n      type: slack\n      url: env:U\n      secret: env:S", "secret signs webhook payloads; a slack channel has none"},
		{"channels:\n    a:\n      type: slack\n      url: env:U\n      jobs: [backup]", "jobs and targets are for heartbeat channels"},
		{"channels:\n    a:\n      type: heartbeat\n      url: env:U\n      jobs: [restore]", `jobs: not a job: "restore"`},
		{"channels:\n    a:\n      type: heartbeat\n      url: env:U\n      targets: [nope]", `targets: no target "nope"`},
		{"channels:\n    A:\n      type: slack\n      url: env:U", `channel name "A" must be lowercase`},
		{"channels:\n    a:\n      type: slack\n      url: env:U\n  routes:\n    - min_severity: info", "notify.routes[0] names no channels"},
		{"channels:\n    a:\n      type: slack\n      url: env:U\n  routes:\n    - channels: [b]", `no channel "b" under notify.channels`},
		{"channels:\n    a:\n      type: heartbeat\n      url: env:U\n  routes:\n    - channels: [a]", "a is a heartbeat channel"},
		{"channels:\n    a:\n      type: slack\n      url: env:U\n  routes:\n    - channels: [a]\n      events: [coffee]", `events: not an event: "coffee"`},
		{"channels:\n    a:\n      type: slack\n      url: env:U\n  routes:\n    - channels: [a]\n      min_severity: loud", `min_severity must be info, warning or critical, not "loud"`},
	} {
		dir := files(t, map[string]string{"config.yaml": "targets:\n  prod-pg:\n    engine: postgres\nnotify:\n  " + tt.yaml + "\n"})
		_, err := Load(filepath.Join(dir, "config.yaml"), nil)
		wantConfigError(t, err, IDInvalid, tt.want)
	}
}
