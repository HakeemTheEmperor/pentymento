// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// The generated dataset: YCSB's usertable, ten 100-byte fields per
// document, keyed user<n>.
const (
	mongoDB     = "ycsb"
	mongoColl   = "usertable"
	mongoFields = 10
	fieldLen    = 100
)

func mongoClient(sec Secrets) (*mongo.Client, error) {
	pw, err := sec.read(sec.RootDir, "mongo-root")
	if err != nil {
		return nil, err
	}
	return mongo.Connect(options.Client().ApplyURI(mongoRootURI(pw)).SetMaxPoolSize(256))
}

// userKey is document n's _id.
func userKey(n int) string { return fmt.Sprintf("user%010d", n) }

// fieldValue is a seeded field: the same seed, document, field and day
// always give the same 100 bytes.
func fieldValue(r *rand.Rand) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, fieldLen)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

func document(n, day int) bson.D {
	r := rand.New(rand.NewPCG(uint64(n), uint64(day))) // #nosec G404 G115 -- seeded test data from small non-negative numbers
	d := bson.D{{Key: "_id", Value: userKey(n)}}
	for f := range mongoFields {
		d = append(d, bson.E{Key: "field" + strconv.Itoa(f), Value: fieldValue(r)})
	}
	return d
}

// createMongoDataset recreates ycsb.usertable with about gb of documents,
// and returns its data size in bytes.
func createMongoDataset(ctx context.Context, cl *mongo.Client, gb float64) (int, int64, error) {
	n := mongoDocs(gb)
	logf("creating a %g GB MongoDB dataset (%d documents)", gb, n)
	db := cl.Database(mongoDB)
	if err := db.Drop(ctx); err != nil {
		return 0, 0, err
	}
	coll := db.Collection(mongoColl)
	const batch, workers = 1000, 8
	var next atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				from := int(next.Add(batch)) - batch
				if from >= n {
					return
				}
				docs := make([]any, 0, batch)
				for i := from; i < min(from+batch, n); i++ {
					docs = append(docs, document(i, 0))
				}
				if _, err := coll.InsertMany(ctx, docs, options.InsertMany().SetOrdered(false)); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return 0, 0, err
	}
	size, err := mongoDataSize(ctx, cl)
	return n, size, err
}

func mongoDataSize(ctx context.Context, cl *mongo.Client) (int64, error) {
	var st struct {
		DataSize float64 `bson:"dataSize"`
	}
	err := cl.Database(mongoDB).RunCommand(ctx, bson.D{{Key: "dbStats", Value: 1}}).Decode(&st)
	return int64(st.DataSize), err
}

// churnMongo rewrites a day's share of the documents, the same ones every
// run, as churnPG does.
func churnMongo(ctx context.Context, cl *mongo.Client, n, day int) error {
	coll := cl.Database(mongoDB).Collection(mongoColl)
	share := churnShare(day)
	var models []mongo.WriteModel
	flush := func() error {
		if len(models) == 0 {
			return nil
		}
		_, err := coll.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
		models = models[:0]
		return err
	}
	r := rand.New(rand.NewPCG(uint64(day), 0x9e3779b97f4a7c15)) // #nosec G404 G115 -- seeded test data from a small non-negative day
	for i := range n {
		if r.IntN(10000) >= share {
			continue
		}
		d := document(i, day)
		models = append(models, mongo.NewReplaceOneModel().SetFilter(bson.D{{Key: "_id", Value: userKey(i)}}).SetReplacement(d))
		if len(models) == 1000 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// mongoWorkload runs YCSB workload A (half reads, half updates) for d with
// clients, or only updates when writeOnly, at rate operations per second
// in total when rate > 0, and reports throughput and latency.
func mongoWorkload(ctx context.Context, cl *mongo.Client, n int, d time.Duration, clients, rate int, writeOnly bool) (Load, error) {
	coll := cl.Database(mongoDB).Collection(mongoColl)
	// window ends the loop; the operations run on ctx. The driver turns a
	// context's deadline into the server's maxTimeMS, so an operation sent
	// just before the window closes would fail at the server, before the
	// window's context reports it is done, and count as an error.
	window, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	var mu sync.Mutex
	var lat []float64
	var ops atomic.Int64
	// The first error, of whatever type; guarded by mu.
	var firstErr error
	var wg sync.WaitGroup
	begin := time.Now()
	for c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(c), uint64(begin.UnixNano()))) // #nosec G404 G115 -- workload keys; c and the time are non-negative
			var mine []float64
			var tick *time.Ticker
			if rate > 0 {
				tick = time.NewTicker(time.Duration(float64(time.Second) * float64(clients) / float64(rate)))
				defer tick.Stop()
			}
			for window.Err() == nil {
				if tick != nil {
					select {
					case <-window.Done():
					case <-tick.C:
					}
					if window.Err() != nil {
						break
					}
				}
				id := userKey(r.IntN(n))
				t0 := time.Now()
				var err error
				if writeOnly || r.IntN(2) == 0 {
					_, err = coll.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}},
						bson.D{{Key: "$set", Value: bson.D{{Key: "field" + strconv.Itoa(r.IntN(mongoFields)), Value: fieldValue(r)}}}})
				} else {
					err = coll.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Err()
				}
				if ctx.Err() != nil {
					break
				}
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					continue
				}
				mine = append(mine, float64(time.Since(t0).Microseconds()))
				ops.Add(1)
			}
			mu.Lock()
			lat = append(lat, mine...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Load{}, err
	}
	if firstErr != nil {
		return Load{}, fmt.Errorf("the workload: %w", firstErr)
	}
	secs := time.Since(begin).Seconds()
	return Load{TPS: float64(ops.Load()) / secs, P50MS: percentile(lat, 50) / 1000, P99MS: percentile(lat, 99) / 1000}, nil
}

// oplogNewest is the newest entry's timestamp in the server's oplog, in
// seconds.
func oplogNewest(ctx context.Context, cl *mongo.Client) (uint32, error) {
	var e struct {
		TS bson.Timestamp `bson:"ts"`
	}
	err := cl.Database("local").Collection("oplog.rs").FindOne(ctx, bson.D{},
		options.FindOne().SetSort(bson.D{{Key: "$natural", Value: -1}})).Decode(&e)
	return e.TS.T, err
}

// oplogKeySeconds reads the last entry's seconds from an oplog batch's
// key, oplog/<target-id>/<first>-<last>.zst.enc with each position
// written <seconds>.<increment>.
func oplogKeySeconds(key string) (uint32, bool) {
	name := key[strings.LastIndex(key, "/")+1:]
	name = strings.TrimSuffix(name, ".zst.enc")
	_, last, ok := strings.Cut(name, "-")
	if !ok {
		return 0, false
	}
	sec, _, _ := strings.Cut(last, ".")
	v, err := strconv.ParseUint(sec, 10, 32)
	return uint32(v), err == nil
}
