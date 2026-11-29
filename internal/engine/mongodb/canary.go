// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
)

var _ engine.Canarist = (*Engine)(nil)

// The canary (PRD 7.11): one document in the pentym database's canary
// collection, which appears with the first update.
const (
	canaryDB   = "pentym"
	canaryColl = "canary"
)

// canaryDoc is the canary document.
type canaryDoc struct {
	Seq int64     `bson:"seq"`
	At  time.Time `bson:"at"`
}

// WriteCanary updates the canary as credentials.canary (or with the
// client certificate): its number grows by one, and its time is the
// server's clock.
func (e *Engine) WriteCanary(ctx context.Context, t engine.Target) (*engine.CanaryValue, error) {
	s, err := e.connectAs(ctx, t, t.Config.Credentials.Canary)
	if err != nil {
		return nil, err
	}
	defer s.close(ctx)
	var d canaryDoc
	err = s.client.Database(canaryDB).Collection(canaryColl).FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: 1}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: "seq", Value: int64(1)}}}, {Key: "$currentDate", Value: bson.D{{Key: "at", Value: true}}}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&d)
	if err != nil {
		return nil, fmt.Errorf("update pentym.canary: %w", err)
	}
	return &engine.CanaryValue{Seq: d.Seq, Time: d.At.UTC()}, nil
}

// ReadCanary reads the canary from a side instance; nil when it has none.
func (*Engine) ReadCanary(ctx context.Context, inst instance.Instance, _ engine.Target) (*engine.CanaryValue, error) {
	cl, err := sideClient(inst.Conn())
	if err != nil {
		return nil, err
	}
	defer func() { _ = cl.Disconnect(context.WithoutCancel(ctx)) }()
	var d canaryDoc
	err = cl.Database(canaryDB).Collection(canaryColl).FindOne(ctx, bson.D{{Key: "_id", Value: 1}}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pentym.canary: %w", err)
	}
	return &engine.CanaryValue{Seq: d.Seq, Time: d.At.UTC()}, nil
}
