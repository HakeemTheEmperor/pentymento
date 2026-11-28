// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/cliout"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

func TestParseAt(t *testing.T) {
	wat := time.FixedZone("WAT", 3600)
	want := time.Date(2026, 11, 22, 14, 3, 0, 0, wat)
	for _, in := range []string{"2026-11-22T14:03:00+01:00", "2026-11-22 14:03", "2026-11-22 14:03:00", "2026-11-22T14:03", "2026-11-22T13:03:00Z"} {
		got, err := parseAt(in, wat)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseAt(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "yesterday", "2026-11-22", "14:03", "2026-13-01 00:00"} {
		if _, err := parseAt(in, wat); err == nil {
			t.Errorf("parseAt(%q) succeeded", in)
		}
	}
}

func TestRestoreUsage(t *testing.T) {
	c := backupEnv(t, "env:K1")
	for _, tt := range []struct {
		args []string
		code msg.ExitCode
		want string
	}{
		{[]string{"--table", "orders"}, msg.ExitUsage, "needs one restore point"},
		{[]string{"--xid", "1", "--at", "2026-11-22 14:03", "--table", "orders"}, msg.ExitUsage, "needs one restore point"},
		{[]string{"--xid", "1"}, msg.ExitUsage, "name the tables to load into production with --table"},
		{[]string{"--xid", "abc", "--table", "orders"}, msg.ExitUsage, `--xid "abc" is not a transaction ID`},
		{[]string{"--at", "soon", "--table", "orders"}, msg.ExitUsage, "is not a time"},
		{[]string{"--xid", "1", "--mode", "replace"}, msg.ExitUsage, "the only one is rewind"},
		{[]string{"--xid", "1", "--mode", "rewind"}, msg.ExitUsage, "--mode=rewind needs --data-dir"},
		{[]string{"--xid", "1", "--mode", "rewind", "--data-dir", "/x", "--table", "orders"}, msg.ExitUsage, "takes no --table, --collection or --in-place"},
		{[]string{"--xid", "1", "--table", "orders", "--data-dir", "/x"}, msg.ExitUsage, "--data-dir is for --mode=rewind"},
		{[]string{"--before-event", "3", "--table", "orders"}, msg.ExitNotImplemented, "restoring to just before an event is not implemented"},
	} {
		r := c.runFake(append([]string{"restore", "prod-pg"}, tt.args...)...)
		if r.code != tt.code || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("restore %v: exit %d\nstderr: %s", tt.args, r.code, r.stderr)
		}
	}
	// Each engine takes its own flags.
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"prod-mg", "--xid", "1", "--collection", "shop.orders"}, "--xid and --lsn are for Postgres targets"},
		{[]string{"prod-mg", "--lsn", "0/3A00F128", "--collection", "shop.orders"}, "--xid and --lsn are for Postgres targets"},
		{[]string{"prod-mg", "--at", "2026-11-22 14:03", "--table", "orders"}, "--table is for Postgres targets; name MongoDB collections with --collection"},
		{[]string{"prod-mg", "--at", "2026-11-22 14:03"}, "name the collections to load into production with --collection"},
		{[]string{"prod-mg", "--at", "2026-11-22 14:03", "--mode", "rewind", "--data-dir", "/x", "--collection", "shop.orders"}, "takes no --table, --collection or --in-place"},
		{[]string{"prod-pg", "--xid", "1", "--collection", "shop.orders"}, "--collection is for MongoDB targets; name Postgres tables with --table"},
	} {
		r := c.runFake(append([]string{"restore"}, tt.args...)...)
		if r.code != msg.ExitUsage || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("restore %v: exit %d\nstderr: %s", tt.args, r.code, r.stderr)
		}
	}
	r := c.runFake("restore", "nope", "--xid", "1", "--table", "orders")
	if r.code != msg.ExitNotFound {
		t.Errorf("unknown target: exit %d\nstderr: %s", r.code, r.stderr)
	}
}

// TestRestoreNeedsFullSlot: the agent slot cannot read backups.
func TestRestoreNeedsFullSlot(t *testing.T) {
	c := backupEnv(t, "env:KA")
	r := c.runFake("restore", "prod-pg", "--xid", "1", "--table", "orders")
	if r.code != msg.ExitAccess {
		t.Errorf("exit %d\nstderr: %s", r.code, r.stderr)
	}
}

// TestPrintMongoRestore: restored collections are reported with their
// documents, and a rewound replica set with the steps to swap it in.
func TestPrintMongoRestore(t *testing.T) {
	var stdout, stderr bytes.Buffer
	a := newApp(strings.NewReader(""), &stdout, &stderr, func(k string) string {
		if k == "LANG" {
			return "en_US.UTF-8"
		}
		return ""
	})
	p, err := cliout.NewPrinter(strings.NewReader(""), &stdout, &stderr, a.settings())
	if err != nil {
		t.Fatal(err)
	}
	p.Location = time.UTC
	a.printer = p
	at := engine.Point{Time: time.Date(2026, 11, 22, 14, 3, 12, 0, time.UTC)}
	a.printRestore(restoreReport{Target: "prod-mg", engine: "mongodb", Collections: []restoredColl{
		{Source: "shop.orders", Name: "shop.orders_recovered_20261122", Documents: 2},
		{Source: "shop.carts", Name: "shop.carts", Documents: 1},
	}}, at)
	if stdout.String() != "shop.orders_recovered_20261122\nshop.carts\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	for _, want := range []string{"restored shop.orders as shop.orders_recovered_20261122: 2 documents, as just before",
		"restored shop.carts: 1 document, as just before"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	a.printRestore(restoreReport{Target: "prod-mg", engine: "mongodb", Rewound: &rewoundCluster{DataDir: "/srv/mg-rewound"}}, at)
	for _, want := range []string{"rewound the whole replica set to just before", "the data directory of a standalone server",
		"rs.initiate()", "rs.add()", "pentym backup prod-mg"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
	if stdout.String() != "/srv/mg-rewound\n" || strings.Contains(stderr.String(), "mode 0700") {
		t.Errorf("stdout = %q; stderr:\n%s", stdout.String(), stderr.String())
	}
}
