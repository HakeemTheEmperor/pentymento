// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pglogrepl"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/engine/postgres/walrec"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/msg"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

var _ engine.LogEnder = (*Engine)(nil)

// LogEnd tells, from the stored WAL alone, where replaying all of it must
// reach (verify L3): the end of its last complete record, as
// pg_last_wal_replay_lsn() reports it (the next record's start, 8-byte
// aligned, or the next segment's after a WAL switch), and the time of its last commit or abort, as
// pg_last_xact_replay_timestamp() does. It decodes the last two stored
// segments; the time is zero when they hold no transaction's end.
func (*Engine) LogEnd(ctx context.Context, logs engine.LogSource, b engine.BaseBackup) (*engine.Reached, error) {
	size := uint64(max(b.WALSegmentSize, 0)) // #nosec G115 -- not negative
	if size == 0 {
		size = 16 << 20
	}
	start, err := pglogrepl.ParseLSN(string(b.Start))
	if err != nil {
		return nil, fmt.Errorf("the snapshot's start %q: %w", b.Start, err)
	}
	names, err := logs.Names(ctx, b.Start, "")
	if err != nil {
		return nil, err
	}
	var wal []string
	var segnos []uint64
	for _, n := range names {
		file, _ := strings.CutSuffix(n, ".partial")
		if strings.HasSuffix(file, ".history") {
			continue
		}
		segno, ok := segmentNumber(file, size)
		if !ok {
			return nil, fmt.Errorf("%q is not a WAL file name", n)
		}
		wal, segnos = append(wal, n), append(segnos, segno)
	}
	if len(wal) == 0 {
		return nil, errors.New("no WAL is stored after the snapshot")
	}
	first := len(wal) - 1
	if first > 0 && segnos[first-1]+1 == segnos[first] {
		first-- // the last record may start in the segment before
	}
	dec, err := walrec.NewDecoder(segnos[first]*size, size, func(uint8, uint8) bool { return true })
	if err != nil {
		return nil, err
	}
	var last *walrec.Record
	var at time.Time
	for _, n := range wal[first:] {
		data, err := logs.Segment(ctx, n)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", n, err)
		}
		recs, werr := dec.Write(data)
		for i := range recs {
			last = &recs[i]
			// Replay starts at the snapshot's start; a transaction that
			// ended before it is not replayed.
			if t, ok := walrec.XactTime(recs[i]); ok && recs[i].LSN >= uint64(start) {
				at = t
			}
		}
		var dmg *walrec.Damage
		if errors.As(werr, &dmg) {
			break // replay stops at the first record it cannot read, too
		}
		if werr != nil {
			return nil, werr
		}
	}
	sw, switched := dec.Switched()
	var end uint64
	switch {
	case switched && (last == nil || sw > last.LSN):
		// A WAL switch is last: Postgres goes on at the next segment.
		end = (sw/size + 1) * size
	case last == nil:
		return nil, fmt.Errorf("no complete WAL record in %s", wal[len(wal)-1])
	default:
		end = (last.End + 7) &^ 7
	}
	return &engine.Reached{Position: engine.Position(lsnText(end)), Time: at}, nil
}

// segmentNumber reads a WAL file name's segment number.
func segmentNumber(name string, size uint64) (uint64, bool) {
	if len(name) != 24 {
		return 0, false
	}
	log, err1 := strconv.ParseUint(name[8:16], 16, 32)
	seg, err2 := strconv.ParseUint(name[16:], 16, 32)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return log*(0x100000000/size) + seg, true
}

// tableRef is a table of a side instance's database.
type tableRef struct{ db, schema, name string }

// pattern is the table as pg_amcheck matches it: quoted, so any name
// matches only itself.
func (t tableRef) pattern() string { return quoteIdent(t.schema) + "." + quoteIdent(t.name) }

// amcheckBatch bounds the tables named in one pg_amcheck run, so its
// command line stays short.
const amcheckBatch = 100

// VerifyContents is verify L4 on a side instance: every database the
// inventory recorded at backup time is there, with its user tables and
// estimated rows within tolerance (engine.WithinTolerance), and pg_amcheck
// finds no corruption in a sample of the tables, with their B-tree
// indexes (all of them with opts.Sample 1). The amcheck extension is
// created in the side instance where it is missing.
func (e *Engine) VerifyContents(ctx context.Context, inst instance.Instance, inventory json.RawMessage, opts engine.ContentsOptions) ([]engine.Finding, error) {
	c := inst.Conn()
	conn, err := sideConnect(ctx, c, c.User, c.Password)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := query(ctx, conn, `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY datname`)
	if err != nil {
		return nil, fmt.Errorf("list the side instance's databases: %w", err)
	}
	var out []engine.Finding
	failed := func(format string, a ...any) {
		out = append(out, engine.Finding{Level: msg.LevelFailed, Fact: fmt.Sprintf(format, a...)})
	}
	got := map[string]DatabaseSummary{}
	var tables []tableRef
	for _, r := range rows {
		db := r[0]
		dc, err := sideConnectDB(ctx, c, c.User, c.Password, db)
		if err != nil {
			return nil, fmt.Errorf("connect to database %s: %w", db, err)
		}
		s := DatabaseSummary{Name: db}
		err = summarizeConn(ctx, dc, &s)
		var ts [][]string
		if err == nil {
			ts, err = query(ctx, dc, `SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE c.relkind IN ('r', 'm') AND c.relpersistence = 'p'
				AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
				ORDER BY 1, 2`)
		}
		_ = dc.Close(context.WithoutCancel(ctx))
		if err != nil {
			return nil, fmt.Errorf("read database %s: %w", db, err)
		}
		got[db] = s
		for _, t := range ts {
			tables = append(tables, tableRef{db, t[0], t[1]})
		}
	}
	if len(inventory) > 0 {
		var inv Inventory
		if err := json.Unmarshal(inventory, &inv); err != nil {
			return nil, fmt.Errorf("the snapshot's inventory is not understood: %w", err)
		}
		for _, want := range inv.Databases {
			if want.Error != "" {
				continue // not read at backup time
			}
			s, ok := got[want.Name]
			switch {
			case !ok:
				failed("database %s, in the inventory recorded at backup time, is missing", want.Name)
				continue
			case !engine.WithinTolerance(int64(s.Tables), int64(want.Tables), 1):
				failed("database %s has %d user tables; %d at backup time", want.Name, s.Tables, want.Tables)
			}
			if !engine.WithinTolerance(s.EstimatedRows, want.EstimatedRows, engine.ContentsSlack) {
				failed("database %s holds about %d rows; about %d at backup time", want.Name, s.EstimatedRows, want.EstimatedRows)
			}
		}
	}
	picked := sample(tables, opts)
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].db < picked[j].db })
	findings, err := e.amcheck(ctx, c, picked)
	if err != nil {
		return nil, err
	}
	return append(out, findings...), nil
}

// sample picks opts.Sample of the tables, at least one.
func sample[T any](all []T, opts engine.ContentsOptions) []T {
	if opts.Sample >= 1 || len(all) == 0 {
		return all
	}
	n := max(1, int(math.Ceil(opts.Sample*float64(len(all)))))
	perm := rand.Perm(len(all)) // #nosec G404 -- a sample, not a secret
	if opts.Rand != nil {
		perm = opts.Rand.Perm(len(all))
	}
	out := make([]T, 0, n)
	for _, i := range perm[:n] {
		out = append(out, all[i])
	}
	return out
}

// amcheck runs pg_amcheck on the tables, a database and a batch at a
// time, and returns the corruption it reports.
func (e *Engine) amcheck(ctx context.Context, c instance.Conn, tables []tableRef) ([]engine.Finding, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	tool, err := e.findTool("pg_amcheck")
	if err != nil {
		return nil, err
	}
	side, err := sideConnect(ctx, c, c.User, c.Password)
	if err != nil {
		return nil, err
	}
	err = e.checkToolVersion(ctx, "pg_amcheck", tool, side)
	_ = side.Close(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	pass, err := toolrun.WriteSecretFile(e.Runner.SecretDir, ".pgpass", toolrun.PGPass(toolrun.PGPassEntry{
		Host: c.Host, Port: strconv.Itoa(c.Port), Database: "*", User: c.User, Password: c.Password}))
	if err != nil {
		return nil, err
	}
	defer func() { _ = pass.Remove() }()
	var out []engine.Finding
	for len(tables) > 0 {
		db := tables[0].db
		n := 0
		for n < len(tables) && n < amcheckBatch && tables[n].db == db {
			n++
		}
		args := []string{"--host=" + c.Host, "--port=" + strconv.Itoa(c.Port), "--username=" + c.User, "--no-password",
			"--install-missing", "--database=" + quoteIdent(db)}
		for _, t := range tables[:n] {
			args = append(args, "--table="+t.pattern())
		}
		tables = tables[n:]
		var stdout bytes.Buffer
		err := e.Runner.Run(ctx, &toolrun.Cmd{Tool: "pg_amcheck", Path: tool, RunID: e.RunID, Args: args,
			Env: []string{"PGPASSFILE=" + pass.Path}, Secrets: []secrets.Secret{c.Password}, Stdout: &stdout})
		var ee *toolrun.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee) && ee.Code == 2 && stdout.Len() > 0:
			// Exit status 2: corruption found, reported on stdout.
			sc := bufio.NewScanner(&stdout)
			for sc.Scan() {
				if line := strings.TrimSpace(sc.Text()); line != "" {
					out = append(out, engine.Finding{Level: msg.LevelFailed, Fact: "pg_amcheck, database " + db + ": " + line})
				}
			}
		default:
			return nil, fmt.Errorf("pg_amcheck on database %s: %w", db, err)
		}
	}
	return out, nil
}
