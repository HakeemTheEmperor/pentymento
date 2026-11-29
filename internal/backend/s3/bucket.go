// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package s3

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/HakeemTheEmperor/pentymento/internal/backend"
)

var _ backend.BucketInspector = (*Backend)(nil)

// BucketSettings reads the bucket's default Object Lock retention and its
// lifecycle rules (PRD 7.10, for doctor). A bucket without either is not
// an error.
func (b *Backend) BucketSettings(ctx context.Context) (backend.BucketSettings, error) {
	var out backend.BucketSettings
	bucket := aws.String(b.opts.Bucket)
	lock, err := b.client.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: bucket})
	switch {
	case isCode(err, "ObjectLockConfigurationNotFoundError"):
	case err != nil:
		return out, fmt.Errorf("read the bucket's Object Lock configuration: %w", err)
	case lock.ObjectLockConfiguration != nil && lock.ObjectLockConfiguration.Rule != nil && lock.ObjectLockConfiguration.Rule.DefaultRetention != nil:
		r := lock.ObjectLockConfiguration.Rule.DefaultRetention
		out.LockMode = string(r.Mode)
		if r.Days != nil {
			out.LockRetention = time.Duration(*r.Days) * 24 * time.Hour
		}
		if r.Years != nil {
			out.LockRetention = time.Duration(*r.Years) * 365 * 24 * time.Hour
		}
	}
	lc, err := b.client.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: bucket})
	switch {
	case isCode(err, "NoSuchLifecycleConfiguration"):
	case err != nil:
		return out, fmt.Errorf("read the bucket's lifecycle rules: %w", err)
	default:
		for _, r := range lc.Rules {
			if d := b.lifecycleRisk(r); d != "" {
				out.Lifecycle = append(out.Lifecycle, d)
			}
		}
	}
	return out, nil
}

// lifecycleRisk describes what an enabled rule does to the repository's
// objects: expire them, or move them to a storage class pentym cannot
// read straight away. Rules for other prefixes, for tagged objects only
// (pentym tags nothing), or that only clean up incomplete uploads,
// delete markers or old versions, are no risk: "".
func (b *Backend) lifecycleRisk(r types.LifecycleRule) string {
	if r.Status != types.ExpirationStatusEnabled {
		return ""
	}
	//lint:ignore SA1019 rules written before filters existed still use the deprecated field
	prefix := aws.ToString(r.Prefix) //nolint:staticcheck // as above
	if f := r.Filter; f != nil {
		switch {
		case f.Tag != nil:
			return ""
		case f.And != nil:
			if len(f.And.Tags) > 0 {
				return ""
			}
			prefix = aws.ToString(f.And.Prefix)
		case f.Prefix != nil:
			prefix = aws.ToString(f.Prefix)
		}
	}
	if prefix != "" && !strings.HasPrefix(b.root, prefix) && !strings.HasPrefix(prefix, b.root) {
		return ""
	}
	var does []string
	if e := r.Expiration; e != nil && (e.Days != nil || e.Date != nil) {
		if e.Days != nil {
			does = append(does, fmt.Sprintf("expires objects after %d days", *e.Days))
		} else {
			does = append(does, "expires objects on "+e.Date.UTC().Format("2006-01-02"))
		}
	}
	for _, t := range r.Transitions {
		does = append(does, fmt.Sprintf("moves objects to %s", t.StorageClass))
	}
	if len(does) == 0 {
		return ""
	}
	id := aws.ToString(r.ID)
	if id == "" {
		id = "(unnamed)"
	}
	return "rule " + id + ": " + strings.Join(does, ", ")
}

// isCode reports whether err is an S3 error with the code.
func isCode(err error, code string) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && ae.ErrorCode() == code
}
