// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package dbtest

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/testcontainers/testcontainers-go"
	tcminio "github.com/testcontainers/testcontainers-go/modules/minio"
)

// MinIOImage is MinIO built from upstream source by Chainguard, pinned by
// digest. MinIO no longer publishes images (the minio/minio repositories
// on Docker Hub and quay.io are gone), and the module's default image
// predates conditional writes (If-None-Match). Chainguard's free images
// carry only a moving latest tag, so this pins the build of 2026-11-26.
const MinIOImage = "cgr.dev/chainguard/minio@sha256:b9b1cce81a4a6cc9bf250e68d621cc0b9fb8ed15aefe18fcd1840525eab6a81a"

// MinIO is a running MinIO server with one empty bucket.
type MinIO struct {
	// Endpoint is the server's URL, such as http://127.0.0.1:32768.
	Endpoint string
	Bucket   string
	// AccessKey and SecretKey are the root user's keys.
	AccessKey, SecretKey string

	container testcontainers.Container
}

// InternalAddr is the server's host:port for other containers.
func (m *MinIO) InternalAddr(t testing.TB) string {
	t.Helper()
	return internalAddr(t, m.container, "9000")
}

// StartMinIO starts MinIO with a bucket named pentym and stops it when the
// test finishes.
func StartMinIO(t testing.TB) *MinIO {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	// The image runs as a non-root user, so the data goes under /tmp,
	// which it can write, rather than the module's /data.
	c, err := tcminio.Run(ctx, MinIOImage, tcminio.WithUsername("pentym"), tcminio.WithPassword(randomPassword(t)),
		testcontainers.WithCmd("server", "/tmp/minio"))
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start MinIO: %v", err)
	}
	addr, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("MinIO address: %v", err)
	}
	m := &MinIO{Endpoint: "http://" + addr, Bucket: "pentym", AccessKey: c.Username, SecretKey: c.Password, container: c}
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(m.Endpoint), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(m.AccessKey, m.SecretKey, ""),
	})
	// The container is reported ready once MinIO listens, which can be
	// before it has initialized: until then it answers 503
	// XMinioServerNotInitialized, so creating the bucket is retried.
	var last error
	for ctx.Err() == nil {
		if _, last = client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(m.Bucket)}); last == nil {
			return m
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	t.Fatalf("create the bucket: %v", last)
	return nil
}
