// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package s3

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
	"github.com/HakeemTheEmperor/pentymento/internal/backend/backendtest"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// The release pipeline runs the conformance suite against real storage
// (PRD 10.2): AWS S3 and Cloudflare R2. Each is configured by
// PENTYM_TEST_<NAME>_BUCKET, _REGION, _ENDPOINT, _ACCESS_KEY_ID and
// _SECRET_ACCESS_KEY, where NAME is S3 or R2, and _PATH_STYLE=true for
// storage that needs the bucket in the path (a local MinIO, to try the
// test for free); a storage without a bucket is skipped, unless
// envRealStorage lists it.
const (
	// envRealStorage lists the storage that must be tested (s3,r2): a
	// listed storage that is not configured fails instead of skipping.
	// The release pipeline sets it.
	envRealStorage = "PENTYM_TEST_REAL_STORAGE"
)

// realStorage returns options for the real storage name (s3 or r2) from
// the environment, or skips the test when it is not configured.
func realStorage(t *testing.T, name string) Options {
	t.Helper()
	env := func(key string) string {
		return strings.TrimSpace(os.Getenv("PENTYM_TEST_" + strings.ToUpper(name) + "_" + key))
	}
	o := Options{
		Bucket: env("BUCKET"), Region: env("REGION"), Endpoint: env("ENDPOINT"),
		AccessKeyID: env("ACCESS_KEY_ID"), SecretAccessKey: secrets.New([]byte(env("SECRET_ACCESS_KEY"))),
		PathStyle: env("PATH_STYLE") == "true",
	}
	required := slices.Contains(strings.Split(os.Getenv(envRealStorage), ","), name)
	if o.Bucket == "" || o.AccessKeyID == "" {
		if required {
			t.Fatalf("%s is in %s, but PENTYM_TEST_%s_BUCKET or _ACCESS_KEY_ID is not set",
				name, envRealStorage, strings.ToUpper(name))
		}
		t.Skipf("PENTYM_TEST_%s_BUCKET is not set", strings.ToUpper(name))
	}
	switch {
	case o.Region == "" && o.Endpoint == "":
		// AWS: without its region the client would try a host that does
		// not exist.
		t.Fatalf("PENTYM_TEST_%s_REGION is not set; AWS S3 needs the bucket's region", strings.ToUpper(name))
	case o.Region == "":
		o.Region = "auto" // R2's region
	}
	return o
}

// underCleaned is under, and deletes every object under the new prefix
// when the test ends, so runs leave nothing behind in a real bucket.
func underCleaned(t *testing.T, o Options) *Backend {
	t.Helper()
	b := under(t, o)
	t.Cleanup(func() { removeAll(t, b) })
	return b
}

// removeAll deletes every object of b, eight at a time.
func removeAll(t *testing.T, b *Backend) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var keys []string
	if err := b.List(ctx, "", func(oi backend.ObjectInfo) error {
		keys = append(keys, oi.Key)
		return nil
	}); err != nil {
		t.Errorf("list the test's objects to delete them: %v", err)
		return
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs int
		sem  = make(chan struct{}, 8)
	)
	for _, k := range keys {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			if err := b.Delete(ctx, k); err != nil {
				mu.Lock()
				errs++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if errs > 0 {
		t.Errorf("%d of %d test objects were not deleted; the bucket's lifecycle rule removes them", errs, len(keys))
	}
}

func TestRealStorage(t *testing.T) {
	for _, name := range []string{"s3", "r2"} {
		t.Run(name, func(t *testing.T) {
			o := realStorage(t, name)
			// Every backend the suite creates must keep conditional
			// create: a storage that refused If-None-Match would pass the
			// suite through the fallback, hiding that locks and leases
			// lost their atomic create there.
			var (
				mu       sync.Mutex
				backends []*Backend
			)
			t.Run("conformance", func(t *testing.T) {
				backendtest.Run(t, func(t *testing.T) backend.Backend {
					b := underCleaned(t, o)
					mu.Lock()
					backends = append(backends, b)
					mu.Unlock()
					return b
				})
			})
			for _, b := range backends {
				if !b.Capabilities().ConditionalCreate {
					t.Errorf("%s refused conditional create (If-None-Match)", name)
					break
				}
			}
			t.Run("multipart", func(t *testing.T) {
				testMultipartAndReadAhead(t, o, underCleaned)
			})
		})
	}
}
