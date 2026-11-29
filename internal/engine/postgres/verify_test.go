// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

func tarOf(t *testing.T, files ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		data := strings.Repeat(f, 300)
		if err := tw.WriteHeader(&tar.Header{Name: f, Mode: 0o600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestCheckStream: verify L1 accepts a complete base backup's streams and
// refuses cut, incomplete or malformed ones.
func TestCheckStream(t *testing.T) {
	e := &Engine{}
	base := tarOf(t, "backup_label", "PG_VERSION", "base/5/1259", "global/pg_control")
	manifest := `{"PostgreSQL-Backup-Manifest-Version": 2, "Files": [{"Path": "PG_VERSION", "Size": 3}], "Manifest-Checksum": "x"}`
	for _, ok := range []struct{ name, data string }{
		{BaseArchive, string(base)},
		{"16384.tar", string(tarOf(t, "PG_17_202406281/5/16385"))},
		{ManifestArchive, manifest},
	} {
		if err := e.CheckStream(ok.name, strings.NewReader(ok.data)); err != nil {
			t.Errorf("%s: %v", ok.name, err)
		}
	}
	for _, bad := range []struct{ name, data, want string }{
		{BaseArchive, string(base[:len(base)/2]), "does not read"},
		{BaseArchive, string(tarOf(t, "backup_label", "PG_VERSION", "base/5/1259")), "lacks global/pg_control"},
		{BaseArchive, "not a tar archive at all, but long enough to be read as a header block" + strings.Repeat("!", 600), "does not read"},
		{ManifestArchive, manifest[:40], "not JSON"},
		{ManifestArchive, `{"Files": []}`, "no version"},
		{ManifestArchive, manifest + `{}`, "more after its end"},
		{"pg_wal.tar", string(base), "not a stream"},
	} {
		err := e.CheckStream(bad.name, strings.NewReader(bad.data))
		if err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s (%.20q): %v, want %q", bad.name, bad.data, err, bad.want)
		}
	}
}
