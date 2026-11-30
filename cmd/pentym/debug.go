// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/control"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/repo"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/telemetry"
)

// What a debug bundle takes at most.
const (
	bundleLogBytes = 1 << 20
	bundleJournal  = 7 * 24 * time.Hour
	bundleEntries  = 500
)

func (a *app) debugCommand() *cobra.Command {
	c := group("debug", "Collect diagnostics",
		"Collect a redacted support archive", "pentym debug bundle")
	var output string
	bundle := &cobra.Command{
		Use:   "bundle",
		Short: "Collect a redacted support archive",
		Long: "Write a zip archive for a bug report or support request: version information, doctor's checks, the " +
			"configuration as pentym read it (secret references only, never their values; plaintext secrets as " +
			"[plaintext secret]), the end of log.file, the last week of the journal (at most 500 entries) when the " +
			"repository unlocks without a prompt, and the running agent's live status when it answers. Everything is " +
			"scrubbed of secrets again before it is written. README.txt in the archive lists what is in it and what " +
			"was left out. Read it before you send it.",
		Example: example(
			"Write the archive in the current directory", "pentym debug bundle",
			"Write it to a chosen file", "pentym debug bundle --output /tmp/pentym-debug.zip"),
		Args: args(),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runDebugBundle(cmd.Context(), output) },
	}
	bundle.Flags().StringVarP(&output, "output", "o", "", "the archive to write; default pentym-debug-<host>-<time>.zip here")
	c.AddCommand(bundle)
	return c
}

// bundleFile is one file of the archive, and why one is missing.
type bundleFile struct {
	Name   string `json:"name"`
	Bytes  int    `json:"bytes,omitempty"`
	Missed string `json:"left_out,omitempty"`
}

func (a *app) runDebugBundle(ctx context.Context, output string) error {
	host, _ := os.Hostname()
	now := a.now().UTC()
	if output == "" {
		output = fmt.Sprintf("pentym-debug-%s-%s.zip", keySafeName(host), now.Format("20060102-150405"))
	}
	files := map[string][]byte{}
	var listing []bundleFile
	add := func(name string, b []byte) {
		files[name] = b
		listing = append(listing, bundleFile{Name: name, Bytes: len(b)})
	}
	miss := func(name, why string) { listing = append(listing, bundleFile{Name: name, Missed: why}) }
	asJSON := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }

	add("version.json", asJSON(currentVersion()))
	cfg, err := a.loadConfig(os.Environ())
	if err != nil {
		miss("config.yaml", "the configuration did not load: "+err.Error())
	} else {
		if b, err := yaml.Marshal(cfg); err == nil {
			add("config.yaml", b)
		}
		if checks, err := a.doctorChecks(ctx, cfg, ""); err == nil {
			add("doctor.json", asJSON(checks))
		} else {
			miss("doctor.json", err.Error())
		}
		a.bundleLogs(cfg, add, miss)
		a.bundleJournal(ctx, cfg, now, asJSON, add, miss)
		a.bundleAgent(ctx, cfg, asJSON, add, miss)
	}
	add("README.txt", bundleReadme(now, listing))

	known := a.knownSecrets(ctx, cfg)
	if err := writeBundle(output, files, known); err != nil {
		return &msg.Error{Code: msg.ExitFailure, Err: err, Message: msg.Message{
			Level: msg.LevelFailed, Fact: "cannot write " + output, Cause: err.Error(), Next: "choose another file with --output",
		}}
	}
	if a.opts.json {
		return a.printer.WriteJSON(struct {
			Path  string       `json:"path"`
			Files []bundleFile `json:"files"`
		}{output, listing})
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: fmt.Sprintf("wrote %s (%d files)", output, len(files)),
		Next: "read README.txt in it before you send it"})
	return nil
}

func (a *app) bundleLogs(cfg *config.Config, add func(string, []byte), miss func(string, string)) {
	if cfg.Log.File == "" {
		miss("agent.log", "no log.file is configured; the agent logs to stdout (journalctl -u pentym, docker logs, kubectl logs)")
		return
	}
	b, err := telemetry.Tail(cfg.Log.File, bundleLogBytes)
	if err != nil {
		miss("agent.log", "cannot read "+cfg.Log.File+": "+err.Error())
		return
	}
	add("agent.log", b)
}

func (a *app) bundleJournal(ctx context.Context, cfg *config.Config, now time.Time, asJSON func(any) []byte,
	add func(string, []byte), miss func(string, string)) {
	if !cfg.Repository.Configured() || cfg.Repository.Key.IsZero() {
		miss("journal.json", "the repository cannot be unlocked without a prompt (no repository.key)")
		return
	}
	_, r, err := a.openRepo(ctx)
	if err == nil {
		_, err = a.unlock(ctx, cfg, r, repo.UnlockOptions{})
	}
	if err != nil {
		miss("journal.json", "the repository did not open: "+err.Error())
		return
	}
	entries, err := r.Journal(ctx, now.Add(-bundleJournal), "")
	if err != nil {
		miss("journal.json", err.Error())
		return
	}
	if len(entries) > bundleEntries {
		entries = entries[len(entries)-bundleEntries:]
	}
	add("journal.json", asJSON(entries))
}

func (a *app) bundleAgent(ctx context.Context, cfg *config.Config, asJSON func(any) []byte,
	add func(string, []byte), miss func(string, string)) {
	sock, err := cfg.AgentSocket()
	if err != nil {
		miss("agent-status.json", err.Error())
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := control.NewClient(sock).Status(sctx)
	if err != nil {
		miss("agent-status.json", "no agent answered on "+sock)
		return
	}
	add("agent-status.json", asJSON(st))
	if m, err := control.NewClient(sock).Metrics(sctx); err == nil {
		add("metrics.txt", []byte(m))
	}
}

// knownSecrets resolves the config's secret references that resolve
// without a prompt, so their values can be scrubbed from the archive
// should any have slipped into a log or error.
func (a *app) knownSecrets(ctx context.Context, cfg *config.Config) []secrets.Secret {
	if cfg == nil {
		return nil
	}
	refs := []secrets.Ref{cfg.Repository.Key, cfg.Repository.S3.Credentials.AccessKeyID, cfg.Repository.S3.Credentials.SecretAccessKey}
	for _, t := range cfg.Targets {
		c := t.Credentials
		refs = append(refs, c.Backup.Password, c.Replication.Password, c.Restore.Password, c.Canary.Password)
	}
	for _, ch := range cfg.Notify.Channels {
		refs = append(refs, ch.URL, ch.Secret)
	}
	var out []secrets.Secret
	for _, ref := range refs {
		if ref.IsZero() || ref.Scheme() == secrets.SchemeCmd || ref.Scheme() == secrets.SchemeKeychain {
			continue // never run helpers or prompt for a bundle
		}
		if s, err := a.resolver().Resolve(ctx, "", ref); err == nil && !s.IsEmpty() {
			out = append(out, s)
		}
	}
	return out
}

// writeBundle writes the archive, every file scrubbed of the known
// secrets and of anything that looks like one.
func writeBundle(path string, files map[string][]byte, known []secrets.Secret) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- the path the user chose
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	z := zip.NewWriter(f)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		w, err := z.Create(filepath.ToSlash(n))
		if err != nil {
			return err
		}
		if _, err := w.Write([]byte(secrets.Scrub(string(files[n]), known...))); err != nil {
			return err
		}
	}
	return z.Close()
}

func bundleReadme(now time.Time, listing []bundleFile) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "pentym debug bundle, written %s\n\n", now.Format(time.RFC3339))
	b.WriteString("Secret values never appear here: the configuration holds only references such as env:PGPASSWORD,\n")
	b.WriteString("plaintext secrets show as [plaintext secret], and every file was scrubbed of the secrets pentym could\n")
	b.WriteString("resolve. Journal entries and logs name targets, hosts, users, tables and times: read them before you\n")
	b.WriteString("send this archive.\n\n")
	for _, f := range listing {
		if f.Missed != "" {
			fmt.Fprintf(&b, "- %s: left out: %s\n", f.Name, f.Missed)
		} else {
			fmt.Fprintf(&b, "- %s (%d bytes)\n", f.Name, f.Bytes)
		}
	}
	return []byte(b.String())
}

// keySafeName keeps a host name to letters, digits, - and _.
func keySafeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
}
