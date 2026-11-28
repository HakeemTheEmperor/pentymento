// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// sideClient connects to a side instance as its superuser.
func sideClient(c instance.Conn) (*mongo.Client, error) {
	return mongo.Connect(options.Client().
		SetHosts([]string{net.JoinHostPort(c.Host, strconv.Itoa(c.Port))}).
		SetDirect(true).
		SetAppName("pentym").
		SetAuth(options.Credential{Username: c.User, Password: string(c.Password.Expose()), AuthSource: "admin"}))
}

// Rewind restores the whole deployment to req.Point into req.DataDir
// (PRD 7.5, --mode=rewind): the same restore and replay as a side
// instance, then pentym's side superuser is dropped and the server shut
// down, leaving a standalone server's data directory to replace a
// member's. It never stops or writes to production.
func (e *Engine) Rewind(ctx context.Context, t engine.Target, req engine.RestoreRequest, start engine.StartFunc) (*engine.Reached, error) {
	if req.Point == (engine.Point{}) {
		return nil, errors.New("a rewind needs a point to restore to")
	}
	inst, reached, err := e.Restore(ctx, req, start)
	if err != nil {
		return nil, err
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = inst.Stop(context.WithoutCancel(ctx))
		}
	}()
	if err := dropSideUser(ctx, inst.Conn()); err != nil {
		return nil, fmt.Errorf("target %s: %w", t.Name, err)
	}
	if err := inst.Stop(ctx); err != nil {
		return nil, fmt.Errorf("stop the rewound server: %w", err)
	}
	stopped = true
	return reached, nil
}

// dropSideUser drops the superuser the side instance was created with,
// so the rewound data holds only the deployment's own users. Everything is
// flushed to disk first. The server forgets the user's login once it is
// dropped, so the shutdown asked for next on the same connection may be
// refused; stopping the instance then ends the server.
func dropSideUser(ctx context.Context, c instance.Conn) error {
	cl, err := sideClient(c)
	if err != nil {
		return err
	}
	defer func() { _ = cl.Disconnect(context.WithoutCancel(ctx)) }()
	admin := cl.Database("admin")
	if err := admin.RunCommand(ctx, bson.D{{Key: "fsync", Value: 1}}).Err(); err != nil {
		return fmt.Errorf("flush the rewound data: %w", secrets.ScrubError(err, c.Password))
	}
	err = admin.RunCommand(ctx, bson.D{
		{Key: "dropUser", Value: c.User},
		{Key: "writeConcern", Value: bson.D{{Key: "w", Value: 1}, {Key: "j", Value: true}}},
	}).Err()
	if err != nil {
		return fmt.Errorf("drop pentym's side user %s: %w", c.User, secrets.ScrubError(err, c.Password))
	}
	_ = admin.RunCommand(ctx, bson.D{{Key: "shutdown", Value: 1}}).Err() // the connection drops
	return nil
}
