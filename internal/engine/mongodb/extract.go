// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// maxNamespace is MongoDB's longest namespace, <database>.<collection>,
// in bytes.
const maxNamespace = 255

// maxSuffixTries bounds the search for a free safe name.
const maxSuffixTries = 100

// namespace is a database and a collection.
type namespace struct{ db, coll string }

func (n namespace) String() string { return n.db + "." + n.coll }

// pattern is the namespace as mongodump and mongorestore match it, with
// their wildcard and variable characters escaped.
func (n namespace) pattern() string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `$`, `\$`).Replace(n.String())
}

// parseCollection reads a collection as given: <database>.<collection>.
// A collection's own name may hold dots; the database's may not.
func parseCollection(s string) (namespace, error) {
	db, coll, ok := strings.Cut(s, ".")
	if !ok || db == "" || coll == "" {
		return namespace{}, fmt.Errorf("%q is not a collection; write it with its database, as <database>.<collection>, such as shop.orders", s)
	}
	return namespace{db, coll}, nil
}

// withSuffix appends a suffix to a collection's name, shortening the name
// so the namespace fits MongoDB's 255 bytes.
func withSuffix(n namespace, suffix string) string {
	keep := maxNamespace - len(n.db) - 1 - len(suffix)
	name := n.coll
	for len(name) > keep && name != "" {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name + suffix
}

// restoreCred returns the credential extraction loads production with,
// or explains it is missing.
func restoreCred(t engine.Target) (config.Credential, error) {
	c := t.Config.Credentials.Restore
	if c.User == "" && !x509(targetURI(t.Config)) {
		return c, &msg.Error{Code: msg.ExitConfig, Message: msg.Message{
			Level: msg.LevelFailed, Target: t.Name,
			Fact: "no restore user configured (credentials.restore.user)",
			Next: "create a user with the built-in restore role, such as pentym_restore, and set targets." + t.Name + ".credentials.restore.user",
		}}
	}
	return c, nil
}

// extraction is one collection to load: where it comes from, the name it
// gets in production, and how many documents it holds.
type extraction struct {
	src  namespace
	dest string
	docs int64
}

func (x extraction) to() namespace { return namespace{x.src.db, x.dest} }

// Extract copies collections from a side instance into production (SDD
// 6.4 step 6): for each, mongodump --archive --db --collection reads it
// from the side instance and is piped straight into mongorestore --archive
// --nsInclude --nsFrom/--nsTo against the target, as its restore user, so
// nothing is written to disk. (mongodump has no --nsInclude; it selects
// one collection at a time.) Each collection is loaded under a safe name, such as
// orders_recovered_20261122 (then _2, _3…), or under its own name with
// InPlace, which it must no longer have in production. Indexes come
// along. If loading fails, the collections it created are dropped again.
func (e *Engine) Extract(ctx context.Context, from instance.Instance, t engine.Target, req engine.ExtractRequest) (*engine.ExtractResult, error) {
	cred, err := restoreCred(t)
	if err != nil {
		return nil, err
	}
	if len(req.Objects) == 0 {
		return nil, errors.New("no collections to extract")
	}
	if !req.InPlace && req.Suffix == "" {
		return nil, errors.New("a safe name needs a suffix")
	}
	var xs []*extraction
	seen := map[namespace]bool{}
	for _, o := range req.Objects {
		n, err := parseCollection(o)
		if err != nil {
			return nil, &msg.Error{Code: msg.ExitUsage, Message: msg.Message{Level: msg.LevelFailed, Target: t.Name, Fact: err.Error(), Next: "pentym restore --help"}}
		}
		if !seen[n] {
			seen[n] = true
			xs = append(xs, &extraction{src: n})
		}
	}
	sc := from.Conn()
	side, err := sideClient(sc)
	if err != nil {
		return nil, fmt.Errorf("connect to the side instance: %w", err)
	}
	defer func() { _ = side.Disconnect(context.WithoutCancel(ctx)) }()
	for _, x := range xs {
		names, err := side.Database(x.src.db).ListCollectionNames(ctx, bson.D{{Key: "name", Value: x.src.coll}})
		if err != nil {
			return nil, fmt.Errorf("read the side instance: %w", err)
		}
		if len(names) == 0 {
			return nil, &msg.Error{Code: msg.ExitNotFound, Message: msg.Message{
				Level: msg.LevelFailed, ID: IDObjectMissing, Target: t.Name,
				Fact:   "collection " + x.src.String() + " did not exist at the restore point",
				Impact: "nothing was loaded into production",
				Next:   "check the collection's database and name, or restore to an earlier point",
			}}
		}
		if x.docs, err = side.Database(x.src.db).Collection(x.src.coll).CountDocuments(ctx, bson.D{}); err != nil {
			return nil, fmt.Errorf("count %s on the side instance: %w", x.src, err)
		}
	}
	prod, err := e.connectAs(ctx, t, cred)
	if err != nil {
		return nil, err
	}
	defer prod.close(ctx)
	if err := chooseNames(ctx, prod.client, t, xs, req); err != nil {
		return nil, err
	}
	if err := e.dumpRestore(ctx, sc, t, cred, xs); err != nil {
		// Drop what was created; none of these names existed before.
		dctx := context.WithoutCancel(ctx)
		for _, x := range xs {
			_ = prod.client.Database(x.src.db).Collection(x.dest).Drop(dctx)
		}
		return nil, err
	}
	res := &engine.ExtractResult{}
	for _, x := range xs {
		res.Objects = append(res.Objects, engine.Extracted{Source: x.src.String(), Name: x.to().String(), Rows: x.docs})
	}
	return res, nil
}

// IDs shared with the other engines.
const (
	IDObjectExists  = engine.IDObjectExists
	IDObjectMissing = engine.IDObjectMissing
)

// chooseNames picks each collection's name in production: its own with
// InPlace, refused if production still has it; otherwise the first free
// safe name, never one another collection of this extraction takes.
func chooseNames(ctx context.Context, prod *mongo.Client, t engine.Target, xs []*extraction, req engine.ExtractRequest) error {
	existing := map[string]map[string]bool{}
	for _, x := range xs {
		if existing[x.src.db] != nil {
			continue
		}
		// Only the collections the user may act on are listed, which is
		// every collection the restore role can create.
		names, err := prod.Database(x.src.db).ListCollectionNames(ctx, bson.D{},
			options.ListCollections().SetNameOnly(true).SetAuthorizedCollections(true))
		if err != nil {
			return fmt.Errorf("list the collections of %s in production: %w", x.src.db, err)
		}
		existing[x.src.db] = map[string]bool{}
		for _, n := range names {
			existing[x.src.db][n] = true
		}
	}
	for _, x := range xs {
		taken := existing[x.src.db]
		if req.InPlace {
			if taken[x.src.coll] {
				return &msg.Error{Code: msg.ExitFailure, Message: msg.Message{
					Level: msg.LevelFailed, ID: IDObjectExists, Target: t.Name,
					Fact:   x.src.String() + " still exists in production, so it cannot be restored in place",
					Impact: "nothing was loaded into production; --in-place restores only collections that no longer exist",
					Next:   "restore without --in-place: it loads the collection under a safe name to compare and copy documents from",
				}}
			}
			x.dest = x.src.coll
		} else {
			for i := 1; ; i++ {
				suffix := req.Suffix
				if i > 1 {
					suffix += "_" + strconv.Itoa(i)
				}
				if name := withSuffix(x.src, suffix); !taken[name] {
					x.dest = name
					break
				}
				if i == maxSuffixTries {
					return fmt.Errorf("no free name for %s: %s through _%d are taken", x.src, withSuffix(x.src, req.Suffix), i)
				}
			}
		}
		taken[x.dest] = true
	}
	return nil
}

// dumpRestore loads each collection in turn.
func (e *Engine) dumpRestore(ctx context.Context, sc instance.Conn, t engine.Target, cred config.Credential, xs []*extraction) error {
	for _, x := range xs {
		if err := e.dumpRestoreOne(ctx, sc, t, cred, x); err != nil {
			return fmt.Errorf("%s: %w", x.src, err)
		}
	}
	return nil
}

// dumpRestoreOne pipes mongodump of one collection from the side instance
// into mongorestore against production, which renames it on the way in.
// mongodump takes the names as they are; mongorestore takes patterns.
func (e *Engine) dumpRestoreOne(ctx context.Context, sc instance.Conn, t engine.Target, cred config.Credential, x *extraction) error {
	dumpArgs := []string{"--archive", "--db=" + x.src.db, "--collection=" + x.src.coll}
	restoreArgs := []string{"--archive", "--stopOnError",
		"--nsInclude=" + x.src.pattern(), "--nsFrom=" + x.src.pattern(), "--nsTo=" + x.to().pattern()}
	dumpCmd, err := e.sideCmd("mongodump", sc, dumpArgs...)
	if err != nil {
		return err
	}
	bin, err := e.findTool("mongorestore")
	if err != nil {
		return err
	}
	restoreCmd, clearPW, err := e.targetCmd(ctx, "mongorestore", bin, t, cred)
	if err != nil {
		return err
	}
	defer clearPW()
	restoreCmd.Args = append(restoreCmd.Args, restoreArgs...)
	pr, pw := io.Pipe()
	dumpCmd.Stdout, restoreCmd.Stdin = pw, pr
	dumped := make(chan error, 1)
	go func() {
		err := e.Runner.Run(ctx, dumpCmd)
		_ = pw.CloseWithError(err)
		dumped <- err
	}()
	rerr := e.Runner.Run(ctx, restoreCmd)
	_ = pr.CloseWithError(rerr)
	derr := <-dumped
	if derr != nil {
		return fmt.Errorf("dump from the side instance: %w", derr)
	}
	if rerr != nil {
		return fmt.Errorf("load into production: %w", rerr)
	}
	return nil
}
