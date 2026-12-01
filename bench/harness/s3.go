// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// s3Client is a client for the run's bucket, with the default credential
// chain (an instance role on EC2).
func s3Client(ctx context.Context, c S3Config) (*s3.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.Region))
	if err != nil {
		return nil, err
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		if c.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.Endpoint)
		}
		o.UsePathStyle = c.PathStyle
	}), nil
}

// prefixBytes is the total size of the objects under prefix, every
// version included when the bucket keeps them.
func prefixBytes(ctx context.Context, cl *s3.Client, bucket, prefix string) (int64, int, error) {
	var total int64
	n := 0
	p := s3.NewListObjectsV2Paginator(cl, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return 0, 0, err
		}
		for _, o := range page.Contents {
			total += aws.ToInt64(o.Size)
			n++
		}
	}
	return total, n, nil
}

// deletePrefix removes every object under prefix.
func deletePrefix(ctx context.Context, cl *s3.Client, bucket, prefix string) error {
	if prefix == "" || !strings.HasSuffix(prefix, "/") {
		return fmt.Errorf("refusing to delete prefix %q: it must end in /", prefix)
	}
	p := s3.NewListObjectsV2Paginator(cl, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		if len(page.Contents) == 0 {
			continue
		}
		var ids []types.ObjectIdentifier
		for _, o := range page.Contents {
			ids = append(ids, types.ObjectIdentifier{Key: o.Key})
		}
		if _, err := cl.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(bucket),
			Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)}}); err != nil {
			return err
		}
	}
	return nil
}

// newestKey is the last key under prefix in key order, or "".
func newestKey(ctx context.Context, cl *s3.Client, bucket, prefix, after string) (string, error) {
	last := after
	in := &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)}
	if after != "" {
		in.StartAfter = aws.String(after)
	}
	p := s3.NewListObjectsV2Paginator(cl, in)
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return "", err
		}
		for _, o := range page.Contents {
			last = aws.ToString(o.Key)
		}
	}
	return last, nil
}

// transferFlags reads upload's and download's flags: the object key, and
// the bucket from the environment.
func transferFlags(name string, args []string) (S3Config, string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	key := fs.String("key", "", "the object's key")
	if err := fs.Parse(args); err != nil {
		return S3Config{}, "", err
	}
	if *key == "" {
		return S3Config{}, "", errors.New(name + " needs -key")
	}
	s3c, _, _, err := envConfig()
	return s3c, *key, err
}

// cmdUpload streams stdin to an object in 16 MiB parts, as the baseline's
// `aws s3 cp - s3://…` would.
func cmdUpload(ctx context.Context, args []string) error {
	c, key, err := transferFlags("upload", args)
	if err != nil {
		return err
	}
	cl, err := s3Client(ctx, c)
	if err != nil {
		return err
	}
	return uploadStream(ctx, cl, c.Bucket, key, os.Stdin)
}

// partSize is the upload's part size; one buffer of it is the upload's
// memory.
const partSize = 16 << 20

// uploadStream uploads r as one object: in one request when it fits a
// part, otherwise as a multipart upload of partSize parts, one at a time.
func uploadStream(ctx context.Context, cl *s3.Client, bucket, key string, r io.Reader) error {
	buf := make([]byte, partSize)
	n, err := io.ReadFull(r, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		_, err = cl.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(buf[:n])})
		return err
	}
	if err != nil {
		return err
	}
	mu, err := cl.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return err
	}
	abort := func(cause error) error {
		_, _ = cl.AbortMultipartUpload(context.WithoutCancel(ctx), &s3.AbortMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: mu.UploadId})
		return cause
	}
	var parts []types.CompletedPart
	for part := int32(1); n > 0; part++ {
		out, err := cl.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: mu.UploadId,
			PartNumber: aws.Int32(part), Body: bytes.NewReader(buf[:n])})
		if err != nil {
			return abort(err)
		}
		parts = append(parts, types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(part)})
		n, err = io.ReadFull(r, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return abort(err)
		}
	}
	_, err = cl.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key),
		UploadId: mu.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
	if err != nil {
		return abort(err)
	}
	return nil
}

// cmdDownload streams an object to stdout.
func cmdDownload(ctx context.Context, args []string) error {
	c, key, err := transferFlags("download", args)
	if err != nil {
		return err
	}
	cl, err := s3Client(ctx, c)
	if err != nil {
		return err
	}
	out, err := cl.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key)})
	if err != nil {
		return err
	}
	defer func() { _ = out.Body.Close() }()
	_, err = copyBuffer(os.Stdout, out.Body)
	return err
}

// copyBuffer copies with a 4 MiB buffer, so a download's memory stays
// small and fixed.
func copyBuffer(dst io.Writer, src io.Reader) (int64, error) {
	return io.CopyBuffer(dst, src, make([]byte, 4<<20))
}

// cmdMakeBucket creates the run's bucket, for smoke runs against a local
// S3-compatible server.
func cmdMakeBucket(ctx context.Context, _ []string) error {
	c, _, _, err := envConfig()
	if err != nil {
		return err
	}
	cl, err := s3Client(ctx, c)
	if err != nil {
		return err
	}
	_, err = cl.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(c.Bucket)})
	var owned *types.BucketAlreadyOwnedByYou
	if errors.As(err, &owned) {
		return nil
	}
	return err
}
