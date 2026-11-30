// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/HakeemTheEmperor/pentymento/internal/cliout"
	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
)

// Deployment setups (PRD 4.3, SDD 11).
const (
	setupSameHost   = "same-host"
	setupSeparate   = "separate-host"
	setupKubernetes = "kubernetes"
)

// Acceptable data loss, which decides the mode.
const (
	lossMinutes = "minutes"
	lossDay     = "day"
)

var (
	setups      = []string{setupSameHost, setupSeparate, setupKubernetes}
	losses      = []string{lossMinutes, lossDay}
	setupLabels = []string{
		"on the database host (all on one host)",
		"on a separate backup host that reaches the database over the network",
		"in Kubernetes, as a Deployment beside the database",
	}
	lossLabels = []string{
		"seconds to minutes: run the agent, which captures changes continuously (point-in-time recovery)",
		"up to a day: take one backup a day from cron, with no agent",
	}
)

// sameHostRate is the max_rate init sets when pentym shares the database
// host, so base backups leave it disk bandwidth (PRD 4.3).
const sameHostRate = "50MB/s"

// firstBackupTime is when the daily backup init schedules runs.
const firstBackupTime = "02:00"

// sizeFactor is the storage a database's snapshots take under init's
// default retention, as a multiple of its size (PRD 7.10): deduplication
// keeps the retained snapshots to about 1.3 times one.
const sizeFactor = 1.3

// estimateTimeout bounds measuring a database for the storage estimate.
const estimateTimeout = 15 * time.Second

// checkSetupFlags validates --setup, --data-loss and --allow-from.
func checkSetupFlags(cmd *cobra.Command, f *initFlags) error {
	if f.setup != "" && !slices.Contains(setups, f.setup) {
		return newUsageError(cmd, fmt.Sprintf("--setup must be %s, not %q", strings.Join(setups, ", "), f.setup))
	}
	if f.dataLoss != "" && !slices.Contains(losses, f.dataLoss) {
		return newUsageError(cmd, fmt.Sprintf("--data-loss must be %s or %s, not %q", lossMinutes, lossDay, f.dataLoss))
	}
	if f.allowFrom != "" {
		if _, err := engine.AllowNetwork(f.allowFrom); err != nil {
			return newUsageError(cmd, "--allow-from: "+err.Error())
		}
	}
	return nil
}

// printRoles prints the minimal roles of one engine (PRD 8.3), with the
// access rules of the setup as comments; it needs no config.
func (a *app) printRoles(cmd *cobra.Command, f *initFlags) error {
	name, comment := "postgres", "-- "
	if f.printMongo {
		name, comment = "mongodb", "// "
	}
	e, err := engine.New(name, engine.Env{})
	if err != nil {
		return err
	}
	rs, ok := e.(engine.RoleScripter)
	if !ok {
		return newUsageError(cmd, "this build cannot print "+name+" roles")
	}
	opts := engine.RoleOptions{Database: f.database, Schema: f.schema, AllowFrom: f.allowFrom,
		Peer: f.setup == setupSameHost && name == "postgres", SystemUsers: systemUsers()}
	if f.setup == setupSeparate && f.allowFrom == "" {
		return newUsageError(cmd, "--setup separate-host needs --allow-from with the address pentym connects from, for the access rules")
	}
	script, err := rs.RoleScript(opts)
	if err != nil {
		return newUsageError(cmd, err.Error())
	}
	out := script
	if opts.Peer || opts.AllowFrom != "" {
		rules, err := rs.AccessRules(opts)
		if err != nil {
			return newUsageError(cmd, err.Error())
		}
		out += "\n" + comment + "Access rules for this setup, for the server's configuration:\n"
		for _, line := range strings.Split(strings.TrimRight(rules, "\n"), "\n") {
			out += strings.TrimRight(comment+line, " ") + "\n"
		}
	}
	if a.opts.json {
		return a.printer.WriteJSON(struct {
			Engine string `json:"engine"`
			Script string `json:"script"`
		}{name, out})
	}
	_, err = fmt.Fprint(a.printer.Stdout, out)
	return err
}

// systemUsers are the system users that run pentym on this host: the
// agent's service user and the user running init.
func systemUsers() []string {
	out := []string{"pentym"}
	if runtime.GOOS == "darwin" {
		out[0] = "_pentym"
	}
	if u, err := user.Current(); err == nil && u.Username != "" && !strings.Contains(u.Username, `\`) && u.Username != out[0] {
		out = append(out, u.Username)
	}
	return out
}

// wizard is what init's questions decided, when there is no config yet.
type wizard struct {
	setup, loss string
	repoPath    string
	s3          config.S3
	engine      string
	name        string
	// Postgres.
	host        string
	port        int
	database    string
	sslRootCert string
	// MongoDB.
	uri string
	// keyRef is repository.key; keyFile, when set, is where init saves
	// the agent slot's passphrase that keyRef names.
	keyRef  string
	keyFile string
	// secretDir holds the roles' password files; empty with environment
	// references (Kubernetes) or peer authentication.
	secretDir string
}

// defaultRepository is where the wizard suggests keeping backups.
func defaultRepository() string {
	switch runtime.GOOS {
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "pentym", "repository")
	case "darwin":
		return "/usr/local/var/pentym/repository"
	}
	return "/var/lib/pentym/repository"
}

// firstExisting is the first path that exists, or def.
func firstExisting(def string, paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return def
}

// ask wraps the printer's questions so each error stops the wizard.
type asker struct {
	p   *cliout.Printer
	err error
}

func (q *asker) ask(question, def string) string {
	if q.err != nil {
		return def
	}
	var s string
	s, q.err = q.p.Ask(question, def)
	return strings.TrimSpace(s)
}

func (q *asker) choose(question string, options []string, def int) int {
	if q.err != nil {
		return def
	}
	var n int
	n, q.err = q.p.Choose(question, options, def)
	return n
}

// askWizard asks what a first config needs (PRD 4.3): where pentym runs,
// where backups go, the database and how to reach it, and how much data
// may be lost.
func (a *app) askWizard(cmd *cobra.Command, f *initFlags, configPath string) (*wizard, error) {
	q := &asker{p: a.printer}
	_, _ = fmt.Fprintf(a.printer.Stderr, "No config at %s yet: a few questions write one, then create the repository.\n\n", configPath)
	w := &wizard{setup: f.setup, loss: f.dataLoss}
	if w.setup == "" {
		w.setup = setups[q.choose("Where does pentym run?", setupLabels, 0)]
	}
	for q.err == nil {
		loc := q.ask("Where should backups be kept? An absolute directory, or s3://bucket/prefix", defaultRepository())
		if rest, ok := strings.CutPrefix(loc, "s3://"); ok {
			w.s3.Bucket, w.s3.Prefix, _ = strings.Cut(rest, "/")
			w.s3.Region = q.ask("The bucket's region", "us-east-1")
			w.s3.Endpoint = q.ask("The endpoint of an S3-compatible service, such as R2 or MinIO (empty for AWS)", "")
			break
		}
		if filepath.IsAbs(loc) {
			w.repoPath = loc
			break
		}
		_, _ = fmt.Fprintf(a.printer.Stderr, "%q is neither an absolute directory nor s3://bucket\n", loc)
	}
	w.engine = []string{"postgres", "mongodb"}[q.choose("Which database?", []string{"Postgres", "MongoDB"}, 0)]
	for q.err == nil {
		w.name = q.ask("A name for it in pentym", map[string]string{"postgres": "main-pg", "mongodb": "main-mg"}[w.engine])
		if config.ValidTargetName(w.name) {
			break
		}
		_, _ = fmt.Fprintln(a.printer.Stderr, "a name is lowercase letters, digits, - and _, starting with a letter or digit")
	}
	remote := w.setup != setupSameHost
	switch w.engine {
	case "postgres":
		if remote {
			w.host = q.ask("The database server's host name", "")
			w.port, _ = strconv.Atoi(q.ask("Its port", "5432"))
			w.sslRootCert = q.ask("The CA certificate that signed its server certificate, an absolute path (empty for the system's CAs)", "")
		} else {
			w.host = firstExisting("localhost", "/var/run/postgresql", "/tmp/.s.PGSQL.5432")
			if w.host == "/tmp/.s.PGSQL.5432" {
				w.host = "/tmp"
			}
		}
		w.database = q.ask("The database restores load tables into", "postgres")
	case "mongodb":
		def := "mongodb://localhost:27017"
		if remote {
			def = ""
		} else if _, err := os.Stat("/tmp/mongodb-27017.sock"); err == nil {
			def = "mongodb://%2Ftmp%2Fmongodb-27017.sock/?directConnection=true"
		}
		if remote {
			hosts := q.ask("The replica set members, as host:port, separated by commas", "")
			rs := q.ask("The replica set's name (empty for a standalone server)", "rs0")
			w.uri = "mongodb://" + hosts + "/?tls=true"
			if rs != "" {
				w.uri += "&replicaSet=" + rs
			}
		} else {
			w.uri = q.ask("The connection string, without a user or password", def)
		}
	}
	if w.loss == "" {
		w.loss = losses[q.choose("How much recent data could you afford to lose?", lossLabels, 0)]
	}
	dir := filepath.Dir(configPath)
	if w.setup == setupKubernetes {
		w.keyRef = "env:PENTYM_AGENT_KEY"
	} else if f.agentKey == "" {
		keyFile := filepath.Join(dir, "agent.key")
		if q.choose("Save the agent slot's passphrase in "+keyFile+", readable only by its owner, so the agent and scheduled backups can unlock the repository?",
			[]string{"yes", "no: I will set repository.key myself"}, 0) == 0 {
			w.keyFile = keyFile
			w.keyRef = "file:" + keyFile
		}
	} else {
		w.keyRef = f.agentKey
	}
	if w.setup != setupKubernetes && !w.peer() {
		w.secretDir = filepath.Join(dir, "secrets")
	}
	if q.err != nil {
		return nil, q.err
	}
	if (w.engine == "postgres" && remote && w.host == "") || (w.engine == "mongodb" && strings.HasPrefix(w.uri, "mongodb:///")) {
		return nil, newUsageError(cmd, "the database's address is needed")
	}
	return w, nil
}

// yamlString quotes s for YAML: a JSON string is a valid YAML one.
func yamlString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// secretRef is the reference a role's password is read from.
func (w *wizard) secretRef(role string) string {
	if w.secretDir == "" {
		return "env:PENTYM_" + strings.ToUpper(strings.TrimPrefix(role, "pentym_")) + "_PASSWORD"
	}
	return "file:" + filepath.Join(w.secretDir, role)
}

// peer reports whether the roles log in by peer authentication, with no
// password: Postgres on the same host.
func (w *wizard) peer() bool { return w.engine == "postgres" && w.setup == setupSameHost }

// render writes the config the answers describe.
func (w *wizard) render(now time.Time) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("# pentym config, written by pentym init on %s.", now.UTC().Format("2006-01-02"))
	line("# Every key is described in docs/reference/config.md. Secrets are only")
	line("# references (env:, file:), never values.")
	line("")
	line("repository:")
	if w.repoPath != "" {
		line("  path: %s", yamlString(w.repoPath))
	} else {
		line("  s3:")
		line("    bucket: %s", yamlString(w.s3.Bucket))
		if w.s3.Prefix != "" {
			line("    prefix: %s", yamlString(w.s3.Prefix))
		}
		line("    region: %s", yamlString(w.s3.Region))
		if w.s3.Endpoint != "" {
			line("    endpoint: %s", yamlString(w.s3.Endpoint))
		}
		line("    # No credentials: the AWS default chain (environment, instance role,")
		line("    # IRSA). Or set credentials.access_key_id and .secret_access_key as references.")
	}
	if w.keyRef != "" {
		line("  # What unlocks the agent key slot without a terminal: it can write backups")
		line("  # but never read them.")
		line("  key: %s", yamlString(w.keyRef))
	}
	line("")
	line("targets:")
	line("  %s:", w.name)
	line("    engine: %s", w.engine)
	if w.engine == "postgres" {
		line("    host: %s", yamlString(w.host))
		if w.port != 0 && w.port != 5432 {
			line("    port: %d", w.port)
		}
		line("    database: %s", yamlString(w.database))
		if w.setup == setupSameHost {
			line("    # The Unix socket: peer authentication, so no passwords.")
		} else {
			line("    # Another host: TLS required, and the server's certificate checked.")
			line("    sslmode: verify-full")
			if w.sslRootCert != "" {
				line("    sslrootcert: %s", yamlString(w.sslRootCert))
			}
		}
	} else {
		line("    uri: %s", yamlString(w.uri))
	}
	if w.setup == setupSameHost {
		line("    # On the database host: base backups read at most this fast, leaving the")
		line("    # database disk bandwidth.")
		line("    max_rate: %s", sameHostRate)
	}
	line("    credentials:")
	roles := []struct{ key, user string }{{"backup", engine.BackupRole}, {"replication", engine.ReplicationRole}, {"restore", engine.RestoreRole}}
	if w.engine == "mongodb" {
		roles = []struct{ key, user string }{{"backup", engine.BackupRole}, {"restore", engine.RestoreRole}}
	}
	for _, r := range roles {
		line("      %s:", r.key)
		line("        user: %s", r.user)
		if !w.peer() {
			line("        password: %s", w.secretRef(r.user))
		}
	}
	if w.loss == lossMinutes {
		line("    # The agent captures changes continuously and takes a base backup daily.")
		line("    schedule:")
		line("      backup: daily %s", firstBackupTime)
	}
	line("")
	line("# init's retention: point-in-time recovery for 7 days, and snapshots kept by")
	line("# age (prune applies it).")
	line("retention:")
	line("  pitr_window: 7d")
	line("  snapshots:")
	line("    keep_last: 3")
	line("    keep_daily: 7")
	line("    keep_weekly: 4")
	line("    keep_monthly: 6")
	return b.String()
}

// writeNew writes a new file readable only by its owner, refusing to
// replace one, and creates its directory.
func writeNew(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the operator's config path
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeWizardConfig writes the config and checks it loads.
func (a *app) writeWizardConfig(w *wizard, path string) error {
	text := w.render(time.Now())
	if err := writeNew(path, []byte(text)); err != nil {
		return &msg.Error{Code: msg.ExitConfig, Err: err, Message: msg.Message{
			Level: msg.LevelFailed, Fact: "cannot write the config " + path, Cause: err.Error(),
			Next: "run pentym init as a user that may write there, or give --config with another path",
		}}
	}
	if _, err := config.Load(path, nil); err != nil {
		return fmt.Errorf("the config init wrote does not load: %w", err)
	}
	a.printer.Message(msg.Message{Level: msg.LevelOK, Fact: "wrote the config " + path})
	return nil
}

// targetAdvice is the setup advice for one target.
type targetAdvice struct {
	Target string `json:"target"`
	// Estimate is the storage the target's backups need, in words;
	// EstimateBytes is it in bytes when the database could be measured.
	Estimate      string   `json:"storage_estimate"`
	EstimateBytes int64    `json:"storage_estimate_bytes,omitempty"`
	AccessRules   string   `json:"access_rules,omitempty"`
	Notes         []string `json:"notes,omitempty"`
}

// setupAdvice is what init recommends for the deployment setup and the
// acceptable data loss (PRD 4.3, 7.15): the mode, the storage estimate,
// the access rules and the next steps.
type setupAdvice struct {
	Setup   string         `json:"setup"`
	Mode    string         `json:"mode"` // agent or cron
	Targets []targetAdvice `json:"targets"`
	Roles   []string       `json:"roles"`
	Next    []string       `json:"next"`
}

// advise works out the advice for the config's targets.
func (a *app) advise(ctx context.Context, cfg *config.Config, setup, loss, allowFrom string) *setupAdvice {
	adv := &setupAdvice{Setup: setup, Mode: "agent"}
	if loss == lossDay {
		adv.Mode = "cron"
	}
	names := make([]string, 0, len(cfg.Targets))
	for n := range cfg.Targets {
		names = append(names, n)
	}
	sort.Strings(names)
	engines := map[string]bool{}
	standalone := false
	for _, n := range names {
		t := cfg.Targets[n]
		engines[t.Engine] = true
		ta := targetAdvice{Target: n}
		var e engine.Engine
		if eng, err := a.newEngine(cfg, t); err == nil {
			e = eng
		}
		ta.Estimate, ta.EstimateBytes = a.estimate(ctx, e, n, t, cfg.Retention.Window(), adv.Mode == "agent")
		if e != nil && t.Engine == "mongodb" && adv.Mode == "agent" {
			cctx, cancel := context.WithTimeout(ctx, estimateTimeout)
			if r, err := e.Check(cctx, engine.Target{Name: n, Config: t}); err == nil {
				for _, f := range r.Findings {
					if f.ID == "PTM-2011" {
						standalone = true
						ta.Notes = append(ta.Notes, "a standalone server has no oplog, so no point-in-time recovery: a daily backup is all it can have; run it as a single-node replica set to get more")
					}
				}
			}
			cancel()
		}
		tr := t.Transport()
		switch {
		case setup == setupSameHost && t.Rate() == 0:
			ta.Notes = append(ta.Notes, "set max_rate: "+sameHostRate+" on it, so base backups leave the database disk bandwidth")
		case setup != setupSameHost && !tr.Local && !tr.Verified:
			ta.Notes = append(ta.Notes, "it is on another host: require TLS and verify the server ("+tlsFix(t)+")")
		}
		if adv.Mode == "agent" && t.Schedule.Backup == "" {
			ta.Notes = append(ta.Notes, "set schedule.backup: daily "+firstBackupTime+", so the agent takes a base backup each day")
		}
		if e != nil {
			ta.AccessRules = accessRules(e, t, setup, allowFrom)
		}
		adv.Targets = append(adv.Targets, ta)
	}
	for _, eng := range []string{"postgres", "mongodb"} {
		if engines[eng] || len(engines) == 0 {
			flag := map[string]string{"postgres": "--print-sql", "mongodb": "--print-mongo"}[eng]
			cmd := "pentym init " + flag + " --setup " + setup
			if setup == setupSeparate {
				cmd += " --allow-from <this host's address>"
				if allowFrom != "" {
					cmd = strings.Replace(cmd, "<this host's address>", allowFrom, 1)
				}
			}
			adv.Roles = append(adv.Roles, cmd)
		}
	}
	adv.Next = a.nextSteps(names, setup, adv.Mode, standalone)
	return adv
}

func tlsFix(t config.Target) string {
	if t.Engine == "mongodb" {
		return "tls=true in uri"
	}
	return "sslmode: verify-full"
}

// accessRules are the server-side lines for a target in the setup.
func accessRules(e engine.Engine, t config.Target, setup, allowFrom string) string {
	rs, ok := e.(engine.RoleScripter)
	if !ok || setup == setupKubernetes {
		return ""
	}
	opts := engine.RoleOptions{Peer: setup == setupSameHost && t.Engine == "postgres", SystemUsers: systemUsers()}
	if setup == setupSeparate {
		opts.AllowFrom = allowFrom
		if opts.AllowFrom == "" {
			opts.AllowFrom = localAddressTowards(t)
		}
		if opts.AllowFrom == "" {
			return ""
		}
	}
	if setup == setupSameHost && t.Engine == "mongodb" {
		opts.Peer = true
	}
	rules, err := rs.AccessRules(opts)
	if err != nil {
		return ""
	}
	return rules
}

// localAddressTowards is this host's address on the route to the
// target's server, as the server sees it; empty when unknown. Nothing is
// sent: a UDP socket only picks the route.
func localAddressTowards(t config.Target) string {
	host, port := t.Host, strconv.Itoa(t.Port)
	if t.Port == 0 {
		port = "5432"
	}
	if t.Engine == "mongodb" {
		rest := strings.TrimPrefix(strings.TrimPrefix(t.URI, "mongodb://"), "mongodb+srv://")
		if i := strings.IndexAny(rest, "/?,"); i >= 0 {
			rest = rest[:i]
		}
		var err error
		if host, port, err = net.SplitHostPort(rest); err != nil {
			host, port = rest, "27017"
		}
	}
	if host == "" || strings.HasPrefix(host, "/") {
		return ""
	}
	conn, err := net.Dial("udp", net.JoinHostPort(host, port))
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	if a, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}

// estimate is the storage a target's backups need under init's
// retention (PRD 7.10): about 1.3 times the database, plus the PITR
// window of log when the agent captures it.
func (a *app) estimate(ctx context.Context, e engine.Engine, name string, t config.Target, window time.Duration, agent bool) (string, int64) {
	logName := map[string]string{"postgres": "WAL", "mongodb": "oplog"}[t.Engine]
	plusLog := ""
	if agent {
		plusLog = ", plus " + windowText(window) + " of " + logName
	}
	why := "this build cannot measure it"
	if sz, ok := e.(engine.Sizer); ok && e != nil {
		cctx, cancel := context.WithTimeout(ctx, estimateTimeout)
		n, err := sz.Size(cctx, engine.Target{Name: name, Config: t})
		cancel()
		if err == nil {
			total := int64(float64(n) * sizeFactor)
			return fmt.Sprintf("about %s: %.1f × the database's %s%s", cliout.Bytes(total), sizeFactor, cliout.Bytes(n), plusLog), total
		}
		why = "pentym could not reach the database to measure it: " + errText(err)
	}
	return fmt.Sprintf("about %.1f × the database's size%s (%s)", sizeFactor, plusLog, why), 0
}

// nextSteps are the commands that take the setup to a first backup and
// keep backups coming.
func (a *app) nextSteps(names []string, setup, mode string, standalone bool) []string {
	pentym := "pentym"
	if a.opts.config != "" {
		pentym += " --config " + a.opts.config
	}
	sudo := "sudo "
	if runtime.GOOS == "windows" {
		sudo = ""
	}
	var out []string
	if len(names) == 0 {
		out = append(out, "add a target under targets: in the config (docs/reference/config.md), then run "+pentym+" doctor")
		return out
	}
	out = append(out, "create the roles with the commands under Roles, on the database server, and add the access rules shown")
	out = append(out, pentym+" doctor, to check everything is in place")
	switch {
	case setup == setupKubernetes:
		out = append(out, "put this config in the ConfigMap of deploy/kubernetes and its secrets in the Secret, then kubectl apply -k deploy/kubernetes")
	case mode == "agent":
		if runtime.GOOS == "windows" {
			out = append(out, pentym+" agent install, then "+pentym+" agent start, as an administrator")
		} else {
			out = append(out, sudo+pentym+" agent install && "+sudo+pentym+" agent start")
		}
	default:
		for _, n := range names {
			if runtime.GOOS == "windows" {
				out = append(out, fmt.Sprintf(`schtasks /Create /SC DAILY /ST %s /TN "pentym backup %s" /TR "pentym backup %s"`, firstBackupTime, n, n))
			} else {
				h, m, _ := strings.Cut(firstBackupTime, ":")
				hour, _ := strconv.Atoi(h)
				minute, _ := strconv.Atoi(m)
				out = append(out, fmt.Sprintf("in crontab -e: %d %d * * * %s backup %s", minute, hour, pentym, n))
			}
		}
	}
	if mode == "agent" && standalone {
		out = append(out, "for a standalone MongoDB server the agent only runs the daily backup")
	}
	out = append(out, fmt.Sprintf("%s backup %s, for a first snapshot now", pentym, names[0]))
	out = append(out, "prune and verify read backups, so run them where a full key slot unlocks: "+pentym+" prune --yes, and "+pentym+" verify <target>, from cron or CI")
	return out
}

// printAdvice prints the advice after init's result.
func (a *app) printAdvice(adv *setupAdvice) {
	w := a.printer.Stdout
	label := map[string]string{setupSameHost: setupLabels[0], setupSeparate: setupLabels[1], setupKubernetes: setupLabels[2]}[adv.Setup]
	mode := map[string]string{"agent": "the agent, continuously", "cron": "a daily backup from cron"}[adv.Mode]
	_, _ = fmt.Fprintf(w, "\nSetup: pentym runs %s; backups by %s.\n", label, mode)
	for _, t := range adv.Targets {
		_, _ = fmt.Fprintf(w, "\n%s: storage needed: %s\n", t.Target, t.Estimate)
		for _, n := range t.Notes {
			_, _ = fmt.Fprintf(w, "  - %s\n", n)
		}
		if t.AccessRules != "" {
			_, _ = fmt.Fprintf(w, "  Access rules on the database server:\n")
			for _, l := range strings.Split(strings.TrimRight(t.AccessRules, "\n"), "\n") {
				_, _ = fmt.Fprintf(w, "    %s\n", l)
			}
		}
	}
	_, _ = fmt.Fprintln(w, "\nRoles (minimal, least privilege):")
	for _, r := range adv.Roles {
		_, _ = fmt.Fprintf(w, "  %s\n", r)
	}
	_, _ = fmt.Fprintln(w, "\nNext:")
	for i, n := range adv.Next {
		_, _ = fmt.Fprintf(w, "  %d. %s\n", i+1, n)
	}
}

// saveAgentKey writes the agent slot's passphrase where the wizard's
// config references it, readable only by its owner.
func saveAgentKey(path string, pass []byte) error {
	data := append(append([]byte(nil), pass...), '\n')
	defer clear(data)
	if err := writeNew(path, data); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s already exists; init does not replace it", path)
		}
		return err
	}
	return nil
}

// setupFor is the advice once the repository exists: for the wizard's
// answers, the flags, or, in a terminal, two questions; nil when none of
// them says the setup.
func (a *app) setupFor(ctx context.Context, cfg *config.Config, f *initFlags, wiz *wizard) *setupAdvice {
	setup, loss := f.setup, f.dataLoss
	if wiz != nil {
		setup, loss = wiz.setup, wiz.loss
	}
	if wiz == nil && (setup == "" || loss == "") && a.printer.Interactive && !a.opts.json {
		q := &asker{p: a.printer}
		if setup == "" {
			setup = setups[q.choose("Where does pentym run?", setupLabels, 0)]
		}
		if loss == "" {
			loss = losses[q.choose("How much recent data could you afford to lose?", lossLabels, 0)]
		}
		if q.err != nil {
			return nil
		}
	}
	if setup == "" && loss == "" {
		return nil
	}
	if setup == "" {
		setup = setupSameHost
	}
	if loss == "" {
		loss = lossMinutes
	}
	return a.advise(ctx, cfg, setup, loss, f.allowFrom)
}

// windowText is a retention window in words: "7 days", or "1d 12h".
func windowText(d time.Duration) string {
	if d > 0 && d%(24*time.Hour) == 0 {
		n := int(d / (24 * time.Hour))
		return fmt.Sprintf("%d %s", n, plural(n, "day", "days"))
	}
	return cliout.Duration(d)
}
