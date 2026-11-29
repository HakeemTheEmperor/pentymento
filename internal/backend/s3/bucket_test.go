// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package s3

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend/s3/s3test"
)

func TestBucketSettings(t *testing.T) {
	ctx := context.Background()
	b, _ := newFake(t, "", nil) // the repository is under repo/
	got, err := b.BucketSettings(ctx)
	if err != nil || got.LockMode != "" || got.LockRetention != 0 || len(got.Lifecycle) != 0 {
		t.Fatalf("a plain bucket = %+v, %v", got, err)
	}

	b, f := newFake(t, "", nil)
	f.SetBucket(`<Mode>COMPLIANCE</Mode><Days>30</Days>`, `
<Rule><ID>everything</ID><Status>Enabled</Status><Filter><Prefix></Prefix></Filter><Expiration><Days>90</Days></Expiration></Rule>
<Rule><ID>repo-cold</ID><Status>Enabled</Status><Filter><Prefix>repo/data/</Prefix></Filter><Transition><Days>30</Days><StorageClass>GLACIER</StorageClass></Transition></Rule>
<Rule><ID>other</ID><Status>Enabled</Status><Filter><Prefix>logs/</Prefix></Filter><Expiration><Days>7</Days></Expiration></Rule>
<Rule><ID>off</ID><Status>Disabled</Status><Filter><Prefix></Prefix></Filter><Expiration><Days>1</Days></Expiration></Rule>
<Rule><ID>tagged</ID><Status>Enabled</Status><Filter><Tag><Key>tmp</Key><Value>1</Value></Tag></Filter><Expiration><Days>1</Days></Expiration></Rule>
<Rule><ID>uploads</ID><Status>Enabled</Status><Filter><Prefix></Prefix></Filter><AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload></Rule>
<Rule><ID>versions</ID><Status>Enabled</Status><Filter><Prefix>repo/</Prefix></Filter><NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration></Rule>
`)
	got, err = b.BucketSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.LockMode != "COMPLIANCE" || got.LockRetention != 30*24*time.Hour {
		t.Errorf("lock = %s %s", got.LockMode, got.LockRetention)
	}
	want := []string{"rule everything: expires objects after 90 days", "rule repo-cold: moves objects to GLACIER"}
	if !slices.Equal(got.Lifecycle, want) {
		t.Errorf("lifecycle = %q, want %q", got.Lifecycle, want)
	}

	b, f = newFake(t, "", nil)
	f.Fault = func(w http.ResponseWriter, _ *http.Request) bool {
		s3test.Error(w, 403, "AccessDenied")
		return true
	}
	if _, err := b.BucketSettings(ctx); err == nil {
		t.Error("access denied was not reported")
	}
}
