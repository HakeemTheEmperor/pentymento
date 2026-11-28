// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/devtools/leaktest"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

func TestParseCollection(t *testing.T) {
	for in, want := range map[string]namespace{
		"shop.orders":        {"shop", "orders"},
		"shop.orders.2026":   {"shop", "orders.2026"},
		"app.system_archive": {"app", "system_archive"},
	} {
		if got, err := parseCollection(in); err != nil || got != want {
			t.Errorf("parseCollection(%q) = %+v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"orders", ".orders", "shop.", ""} {
		if _, err := parseCollection(bad); err == nil || !strings.Contains(err.Error(), "<database>.<collection>") {
			t.Errorf("parseCollection(%q) = %v", bad, err)
		}
	}
}

func TestWithSuffix(t *testing.T) {
	n := namespace{"shop", "orders"}
	if got := withSuffix(n, "_recovered_20261122"); got != "orders_recovered_20261122" {
		t.Errorf("withSuffix = %q", got)
	}
	// A long name is cut, on a character boundary, so the namespace fits.
	long := namespace{"shop", strings.Repeat("é", 200)}
	got := withSuffix(long, "_recovered_20261122_2")
	if len("shop.")+len(got) > maxNamespace || !strings.HasSuffix(got, "_recovered_20261122_2") || !utf8Valid(got) {
		t.Errorf("withSuffix(long) = %d bytes: %q", len(got), got)
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "?") == s }

func TestPattern(t *testing.T) {
	if got := (namespace{"shop", `a*b$c\d`}).pattern(); got != `shop.a\*b\$c\\d` {
		t.Errorf("pattern = %q", got)
	}
}

func restoreTarget(pw string) engine.Target {
	ref, _ := secrets.ParseRef(pw)
	return engine.Target{Name: "prod-mg", Config: config.Target{
		Engine: "mongodb", URI: "mongodb://db1:27017/?replicaSet=rs0",
		Credentials: config.Credentials{Restore: config.Credential{User: "pentym_restore", Password: ref}},
	}}
}

// TestDumpRestore: for each collection, mongodump reads it from the side
// instance as its superuser and is piped into mongorestore, which renames
// it into production as the restore user; neither password is in an
// argument. The fake mongodump refuses options the real one lacks.
func TestDumpRestore(t *testing.T) {
	canaries := leaktest.New(t, 2)
	e, log := fakeEngine(t, "extract", map[string]string{"RESTORE_PW": string(canaries[1])})
	sc := instance.Conn{Host: "127.0.0.1", Port: 27999, User: "pentym", Password: secrets.New([]byte(canaries[0]))}
	xs := []*extraction{
		{src: namespace{"app", "orders"}, dest: "orders_recovered_20261122"},
		{src: namespace{"app", "users"}, dest: "users_recovered_20261122_2"},
	}
	if err := e.dumpRestore(context.Background(), sc, restoreTarget("env:RESTORE_PW"), restoreTarget("env:RESTORE_PW").Config.Credentials.Restore, xs); err != nil {
		t.Fatal(err)
	}
	for _, x := range xs {
		dump, load := readRecord(t, log+".mongodump."+x.src.coll), readRecord(t, log+".mongorestore."+x.src.String())
		if !slices.Equal(dump.Args[:2], []string{"--uri=mongodb://127.0.0.1:27999/?directConnection=true&authSource=admin", "--username=pentym"}) ||
			!slices.Equal(dump.Args[3:], []string{"--archive", "--db=app", "--collection=" + x.src.coll}) {
			t.Errorf("mongodump args = %q", dump.Args)
		}
		want := []string{"--archive", "--stopOnError", "--nsInclude=" + x.src.String(), "--nsFrom=" + x.src.String(), "--nsTo=app." + x.dest}
		if !slices.Equal(load.Args[:2], []string{"--uri=mongodb://db1:27017/?replicaSet=rs0", "--username=pentym_restore"}) ||
			!strings.HasPrefix(load.Args[2], "--config=") || !slices.Equal(load.Args[3:], want) {
			t.Errorf("mongorestore args = %q", load.Args)
		}
		if !bytes.Equal(load.Stdin, sampleArchive()) || load.Config != `password: "`+string(canaries[1])+`"`+"\n" || dump.Config != `password: "`+string(canaries[0])+`"`+"\n" {
			t.Errorf("mongorestore read %d bytes; configs %q, %q", len(load.Stdin), dump.Config, load.Config)
		}
		leaktest.Scan(t, "tool arguments and environments", canaries,
			strings.Join(dump.Args, " "), strings.Join(load.Args, " "), strings.Join(dump.Env, "\n"), strings.Join(load.Env, "\n"))
	}
	// An option mongodump lacks fails as the real tool does.
	if mongodumpTakes([]string{"--archive", "--nsInclude=app.orders"}) || !mongodumpTakes([]string{"--archive", "--db=app", "--collection=orders"}) {
		t.Error("the fake mongodump's options are wrong")
	}
	if entries, _ := os.ReadDir(e.Runner.SecretDir); len(entries) != 0 {
		t.Errorf("secret files left: %v", entries)
	}

	e, _ = fakeEngine(t, "extract-fail", map[string]string{"RESTORE_PW": "pw"})
	err := e.dumpRestore(context.Background(), sc, restoreTarget("env:RESTORE_PW"), restoreTarget("env:RESTORE_PW").Config.Credentials.Restore, xs)
	var ee *toolrun.ExitError
	if !errors.As(err, &ee) || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("a failing mongorestore = %v", err)
	}
}

// TestExtractRefusals: requests that cannot work are refused before any
// connection.
func TestExtractRefusals(t *testing.T) {
	e, _ := fakeEngine(t, "extract", nil)
	side := &sideInst{conn: instance.Conn{Host: "127.0.0.1", Port: 1, User: "pentym", Password: secrets.New([]byte("pw"))}}
	var me *msg.Error
	noUser := restoreTarget("")
	noUser.Config.Credentials.Restore = config.Credential{}
	if _, err := e.Extract(context.Background(), side, noUser, engine.ExtractRequest{Objects: []string{"app.orders"}, Suffix: "_r"}); !errors.As(err, &me) ||
		me.Code != msg.ExitConfig || !strings.Contains(me.Message.Fact, "credentials.restore.user") {
		t.Errorf("no restore user = %v", err)
	}
	tg := restoreTarget("env:X")
	if _, err := e.Extract(context.Background(), side, tg, engine.ExtractRequest{Objects: []string{"orders"}, Suffix: "_r"}); !errors.As(err, &me) || me.Code != msg.ExitUsage {
		t.Errorf("a collection without its database = %v", err)
	}
	if _, err := e.Extract(context.Background(), side, tg, engine.ExtractRequest{Objects: []string{"app.orders"}}); err == nil {
		t.Error("a safe name without a suffix was accepted")
	}
	if _, err := e.Extract(context.Background(), side, tg, engine.ExtractRequest{Suffix: "_r"}); err == nil {
		t.Error("an extraction of nothing was accepted")
	}
}
