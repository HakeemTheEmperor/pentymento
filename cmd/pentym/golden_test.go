// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
)

// goldenDir holds one directory per release whose repositories every later
// pentym must read (PRD 10.1). testdata/golden/README.md describes them.
var goldenDir = filepath.Join("..", "..", "testdata", "golden")

// goldenKeys are the golden repositories' secrets, by the names the tests'
// configs give them: two full key slots and an agent slot. They protect
// nothing: the databases were made up for these tests.
var goldenKeys = map[string]string{
	"K1": "golden passphrase one", "K2": "golden passphrase two", "KA": "golden agent passphrase",
}

// goldenContents is what commands said about a golden repository when it
// was made (expected.json).
type goldenContents struct {
	// Snapshots are the snapshots list shows, by target.
	Snapshots map[string][]goldenSnapshot `json:"snapshots"`
	// Events are the events of each target.
	Events map[string][]goldenEvent `json:"events"`
	// Check is check --full's report.
	Check repo.CheckReport `json:"check"`
}

type goldenSnapshot struct {
	ID            string `json:"id"`
	EngineVersion string `json:"engine_version"`
	Size          int64  `json:"size"`
	EndPosition   string `json:"end_position"`
	Pinned        bool   `json:"pinned"`
}

type goldenEvent struct {
	Type     string `json:"type"`
	Object   string `json:"object"`
	Position string `json:"position"`
}

var goldenTargets = []string{"demo-mg", "demo-pg"}

// goldenReleases lists the releases with a golden repository.
func goldenReleases(t *testing.T) []string {
	t.Helper()
	tars, err := filepath.Glob(filepath.Join(goldenDir, "*", "repo.tar"))
	if err != nil || len(tars) == 0 {
		t.Fatalf("no golden repositories in %s: %v", goldenDir, err)
	}
	var out []string
	for _, p := range tars {
		out = append(out, filepath.Base(filepath.Dir(p)))
	}
	return out
}

// unpackGolden unpacks a release's repository into dir with the files'
// modification times, which say when each log segment was stored.
func unpackGolden(t *testing.T, release, dir string) {
	t.Helper()
	f, err := os.Open(filepath.Join(goldenDir, release, "repo.tar")) // #nosec G304 -- the repository's own test data
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.FromSlash(h.Name)
		if h.Typeflag == tar.TypeDir {
			if err := root.MkdirAll(name, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		out, err := root.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(out, tr) // #nosec G110 -- the repository's own test data
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = root.Chtimes(name, h.ModTime, h.ModTime)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// readGolden reads what commands say about a repository, through run,
// which returns a command's JSON.
func readGolden(t *testing.T, run func(args ...string) []byte) goldenContents {
	t.Helper()
	decode := func(v any, args ...string) {
		t.Helper()
		if out := run(append([]string{"--json"}, args...)...); json.Unmarshal(out, v) != nil {
			t.Fatalf("%v: not JSON:\n%s", args, out)
		}
	}
	c := goldenContents{Snapshots: map[string][]goldenSnapshot{}, Events: map[string][]goldenEvent{}}
	var list struct {
		Snapshots []snapshotInfo `json:"snapshots"`
	}
	decode(&list, "list")
	for _, s := range list.Snapshots {
		c.Snapshots[s.Target] = append(c.Snapshots[s.Target],
			goldenSnapshot{ID: s.ID, EngineVersion: s.EngineVersion, Size: s.Size, EndPosition: s.EndPosition, Pinned: s.Pinned})
	}
	for _, name := range goldenTargets {
		var events struct {
			Events []eventReport `json:"events"`
		}
		decode(&events, "events", name)
		for _, e := range events.Events {
			c.Events[name] = append(c.Events[name], goldenEvent{Type: e.Type, Object: e.Object, Position: e.Position})
		}
	}
	decode(&c.Check, "check", "--full")
	return c
}

// TestGoldenRepositories: this pentym opens the repositories of every
// earlier release with each of their key slots, reads every byte of them,
// and finds in them what that release did.
func TestGoldenRepositories(t *testing.T) {
	for _, release := range goldenReleases(t) {
		t.Run(release, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join(goldenDir, release, "expected.json")) // #nosec G304 -- the repository's own test data
			if err != nil {
				t.Fatal(err)
			}
			var want goldenContents
			if err := json.Unmarshal(b, &want); err != nil {
				t.Fatal(err)
			}
			c := newCLIEnv(t, "env:K1")
			for k, v := range goldenKeys {
				c.env[k] = v
			}
			useKey := func(key string) {
				cfg := "repository:\n  path: '" + c.repoDir + "'\n  key: " + key + "\n" +
					"targets:\n  demo-pg: {engine: postgres}\n  demo-mg: {engine: mongodb, uri: 'mongodb://localhost'}\n"
				if err := os.WriteFile(c.config, []byte(cfg), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			useKey("env:K1")
			unpackGolden(t, release, filepath.Dir(c.repoDir))
			run := func(args ...string) []byte {
				t.Helper()
				r := c.pentym(args...)
				if r.code != msg.ExitOK {
					t.Fatalf("pentym %v: exit code %d\n%s\n%s", args, r.code, r.stdout, r.stderr)
				}
				return []byte(r.stdout)
			}
			got := readGolden(t, run)
			if !reflect.DeepEqual(got, want) {
				g, _ := json.MarshalIndent(got, "", "  ")
				t.Errorf("read:\n%s\nwant:\n%s", g, b)
			}
			var st statusReport
			if err := json.Unmarshal(run("--json", "status"), &st); err != nil {
				t.Fatal(err)
			}
			for _, ts := range st.Targets {
				if !ts.Window.PITR || ts.Window.Break != "" || len(ts.Gaps) != 0 {
					t.Errorf("%s: window %+v, gaps %+v; want an unbroken window", ts.Name, ts.Window, ts.Gaps)
				}
			}
			if len(st.Targets) != len(goldenTargets) {
				t.Errorf("status shows %d targets, want %d", len(st.Targets), len(goldenTargets))
			}
			for _, key := range []string{"env:K2", "env:KA"} {
				useKey(key)
				run("--json", "list")
			}
		})
	}
}
