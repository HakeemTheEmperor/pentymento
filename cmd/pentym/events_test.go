// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// putEvents records events for the tests, newest an hour ago.
func (c *cliEnv) putEvents(target string, evs ...repo.Event) {
	c.t.Helper()
	r, _, err := c.unlock(c.env["K1"], repo.UnlockOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	tid, err := r.TargetID(target)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, e := range evs {
		e.Target = tid
		if _, err := r.PutEvent(context.Background(), e); err != nil {
			c.t.Fatal(err)
		}
	}
}

func pgEvents() []repo.Event {
	now := time.Now().UTC()
	return []repo.Event{
		{Type: "TRUNCATE", Object: "public.sessions", Database: "postgres", XID: "8790", LSN: "0/39000100", Position: "0/39000100", Time: now.Add(-3 * time.Hour)},
		{Type: "DROP TABLE", Object: "public.orders", Database: "postgres", XID: "8812", LSN: "0/3A00F128", Position: "0/3A00F128", Time: now.Add(-90 * time.Minute)},
		{Type: "DROP TABLE", Object: "public.audit", Database: "billing", XID: "8820", LSN: "0/3B000028", Position: "0/3B000028", Time: now.Add(-80 * time.Minute)},
		{Type: "DROP DATABASE", Object: "scratch", XID: "8830", LSN: "0/3C000028", Position: "0/3C000028", Time: now.Add(-70 * time.Minute)},
		{Type: "DROP TABLE", Object: "unknown table (oid 16431), created after the last catalog refresh", Database: "postgres", XID: "8840", LSN: "0/3D000028", Position: "0/3D000028", Time: now.Add(-time.Hour)},
	}
}

// TestEventsCommand lists events newest first, numbered from the oldest,
// whatever --since shows; with any key slot.
func TestEventsCommand(t *testing.T) {
	c := backupEnv(t, "env:KA")
	r := c.runFake("events", "prod-pg")
	if r.code != msg.ExitOK || !strings.Contains(r.stderr, "no destructive events recorded for prod-pg") {
		t.Fatalf("no events: exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	c.putEvents("prod-pg", pgEvents()...)
	c.putEvents("prod-mg", repo.Event{Type: "dropDatabase", Object: "shop", OplogTS: "1764424980:3", Position: "1764424980:3", Time: time.Now().Add(-time.Minute)})

	r = c.runFake("events", "prod-pg")
	if r.code != msg.ExitOK {
		t.Fatalf("exit %d\nstderr: %s", r.code, r.stderr)
	}
	out := r.stdout
	for _, want := range []string{"#1", "xid 8790", "TRUNCATE", "public.sessions in postgres", "#2", "xid 8812", "public.orders in postgres",
		"public.audit in billing", "DROP DATABASE", "scratch", "#5"} {
		if !strings.Contains(out, want) {
			t.Errorf("events lack %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "#5") > strings.Index(out, "#1") || strings.Contains(out, "shop") {
		t.Errorf("not newest first, or another target's events:\n%s", out)
	}

	r = c.runFake("events", "prod-pg", "--since", "100m", "--json")
	var rep struct {
		Target string        `json:"target"`
		Events []eventReport `json:"events"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil || r.code != msg.ExitOK {
		t.Fatalf("--json: exit %d, %v\n%s", r.code, err, r.stdout)
	}
	if rep.Target != "prod-pg" || len(rep.Events) != 4 || rep.Events[3].Number != 2 || rep.Events[3].XID != "8812" ||
		rep.Events[3].LSN != "0/3A00F128" || rep.Events[3].ID == "" || rep.Events[0].Number != 5 {
		t.Errorf("--since 100m --json = %+v", rep)
	}

	r = c.runFake("events", "prod-mg")
	if !strings.Contains(r.stdout, "ts 1764424980:3") || !strings.Contains(r.stdout, "dropDatabase") {
		t.Errorf("MongoDB events:\n%s\n%s", r.stdout, r.stderr)
	}
	r = c.runFake("events", "prod-pg", "--since", "1h", "--json")
	if !strings.Contains(r.stdout, `"events": []`) && !strings.Contains(r.stdout, `"events":[]`) {
		t.Errorf("no events in the last hour: %s", r.stdout)
	}
	r = c.runFake("events", "prod-pg", "--since", "soon")
	if r.code != msg.ExitUsage || !strings.Contains(r.stderr, "is not a duration") {
		t.Errorf("--since soon: exit %d\n%s", r.code, r.stderr)
	}
	r = c.runFake("events", "nope")
	if r.code != msg.ExitNotFound {
		t.Errorf("unknown target: exit %d\n%s", r.code, r.stderr)
	}
}

// TestRestoreBeforeEvent resolves --before-event by number or id to the
// event's position, and loads what the event affected when nothing is
// named.
func TestRestoreBeforeEvent(t *testing.T) {
	c := backupEnv(t, "env:K1")
	for _, tg := range []string{"prod-pg", "prod-mg"} {
		if r := c.runFake("backup", tg); r.code != msg.ExitOK {
			t.Fatalf("backup %s: exit %d\n%s", tg, r.code, r.stderr)
		}
	}
	c.putEvents("prod-pg", pgEvents()...)
	c.putEvents("prod-mg", repo.Event{Type: "drop", Object: "shop.orders", OplogTS: "1764424980:3", Position: "1764424980:3", Time: time.Now().Add(-time.Minute)})
	r := c.runFake("events", "prod-pg", "--json")
	var rep struct {
		Events []eventReport `json:"events"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatal(err)
	}
	id := rep.Events[3].ID // #2

	for _, tt := range []struct {
		args []string
		code msg.ExitCode
		want string
	}{
		{[]string{"prod-pg", "--before-event", "9"}, msg.ExitNotFound, "no event 9 on prod-pg"},
		{[]string{"prod-pg", "--before-event", "x"}, msg.ExitNotFound, "pentym events prod-pg"},
		{[]string{"prod-pg", "--before-event", "4"}, msg.ExitUsage, "event #4 dropped the whole database scratch; name what to load into production with --table, or restore the whole cluster with --mode=rewind"},
		{[]string{"prod-pg", "--before-event", "3"}, msg.ExitUsage, "event #3 affected public.audit in database billing, but restore loads tables into database postgres"},
		{[]string{"prod-pg", "--before-event", "5"}, msg.ExitUsage, "event #5 dropped a table pentym cannot name"},
		// Resolved: the restore goes ahead, to the event's position, and
		// finds no stored log reaching it in this test.
		{[]string{"prod-pg", "--before-event", "2"}, msg.ExitUnrecoverable, "restoring to just before event #2, DROP TABLE public.orders in postgres at"},
		{[]string{"prod-pg", "--before-event", id}, msg.ExitUnrecoverable, "restoring to just before event #2, DROP TABLE public.orders"},
		{[]string{"prod-pg", "--before-event", "3", "--table", "public.orders"}, msg.ExitUnrecoverable, "restoring to just before event #3"},
		{[]string{"prod-pg", "--before-event", "4", "--mode", "rewind", "--data-dir", t.TempDir()}, msg.ExitUnrecoverable, "restoring to just before event #4, DROP DATABASE scratch"},
		{[]string{"prod-mg", "--before-event", "1"}, msg.ExitUnrecoverable, "restoring to just before event #1, drop shop.orders"},
	} {
		r := c.runFake(append([]string{"restore"}, tt.args...)...)
		if r.code != tt.code || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("restore %v: exit %d, want %d\nstderr: %s", tt.args, r.code, tt.code, r.stderr)
		}
	}
	// The position reached the planner.
	r = c.runFake("restore", "prod-pg", "--before-event", "2")
	if !strings.Contains(r.stderr, "0/3A00F128") {
		t.Errorf("the event's position is not the restore point:\n%s", r.stderr)
	}
	r = c.runFake("restore", "prod-mg", "--before-event", "1")
	if !strings.Contains(r.stderr, "1764424980:3") {
		t.Errorf("the event's position is not the restore point:\n%s", r.stderr)
	}
	// It waits for the log holding the event, says so, then refuses.
	c.eventLogWait = time.Millisecond
	r = c.runFake("restore", "prod-mg", "--before-event", "1")
	if r.code != msg.ExitUnrecoverable || !strings.Contains(r.stderr, "waiting up to 1ms for the agent to store the log up to the event") {
		t.Errorf("no wait for the log: exit %d\n%s", r.code, r.stderr)
	}
}
