// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
)

var _ engine.Canarist = (*Engine)(nil)

// The canary (PRD 7.11): one row in pentym.canary, in the target's
// database.
const (
	canaryCreate = `CREATE SCHEMA IF NOT EXISTS pentym;
CREATE TABLE IF NOT EXISTS pentym.canary (
	id int PRIMARY KEY CHECK (id = 1),
	seq bigint NOT NULL,
	at timestamptz NOT NULL
)`
	canaryUpdate = `INSERT INTO pentym.canary (id, seq, at) VALUES (1, 1, clock_timestamp())
ON CONFLICT (id) DO UPDATE SET seq = pentym.canary.seq + 1, at = clock_timestamp()
RETURNING seq, ` + canaryAt
	canaryRead = `SELECT seq, ` + canaryAt + ` FROM pentym.canary WHERE id = 1`
	canaryAt   = `to_char(at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`
)

// missingRelation reports whether err is Postgres saying a table or
// schema does not exist.
func missingRelation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// WriteCanary updates the canary as credentials.canary, in the target's
// database, creating the schema and table when they are missing (which
// needs CREATE on the database once).
func (e *Engine) WriteCanary(ctx context.Context, t engine.Target) (*engine.CanaryValue, error) {
	cred := t.Config.Credentials.Canary
	if cred.User == "" {
		return nil, errors.New("credentials.canary.user is not set")
	}
	conn, err := e.connectAs(ctx, t, cred, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := query(ctx, conn, canaryUpdate)
	if missingRelation(err) {
		if _, cerr := conn.Exec(ctx, canaryCreate).ReadAll(); cerr != nil {
			return nil, fmt.Errorf("create pentym.canary: %w", cerr)
		}
		rows, err = query(ctx, conn, canaryUpdate)
	}
	if err != nil {
		return nil, fmt.Errorf("update pentym.canary: %w", err)
	}
	return canaryValue(rows)
}

// ReadCanary reads the canary from a side instance, in the target's
// database; nil when it has none.
func (*Engine) ReadCanary(ctx context.Context, inst instance.Instance, t engine.Target) (*engine.CanaryValue, error) {
	db := t.Config.Database
	if db == "" {
		db = "postgres"
	}
	c := inst.Conn()
	conn, err := sideConnectDB(ctx, c, c.User, c.Password, db)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := query(ctx, conn, canaryRead)
	switch {
	case missingRelation(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read pentym.canary: %w", err)
	case len(rows) == 0:
		return nil, nil
	}
	return canaryValue(rows)
}

func canaryValue(rows [][]string) (*engine.CanaryValue, error) {
	if len(rows) != 1 || len(rows[0]) != 2 {
		return nil, errors.New("pentym.canary did not answer with one row")
	}
	seq, err := strconv.ParseInt(rows[0][0], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("pentym.canary's seq: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, rows[0][1])
	if err != nil {
		return nil, fmt.Errorf("pentym.canary's at: %w", err)
	}
	return &engine.CanaryValue{Seq: seq, Time: at}, nil
}
