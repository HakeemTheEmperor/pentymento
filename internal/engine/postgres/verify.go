// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package postgres

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

var _ engine.StreamChecker = (*Engine)(nil)

// baseRequired are the files every base archive holds. Postgres sends
// global/pg_control last, so an archive that has it was sent in full.
var baseRequired = []string{"PG_VERSION", "backup_label", "global/pg_control"}

// CheckStream checks one of a base backup's streams for verify L1: the
// base archive and tablespace archives are tar archives that read to
// their end, the base archive holding what every cluster has, and the
// manifest is a backup manifest.
func (*Engine) CheckStream(name string, r io.Reader) error {
	switch {
	case name == BaseArchive:
		return checkTar(r, baseRequired)
	case tablespaceArchiveRE.MatchString(name):
		return checkTar(r, nil)
	case name == ManifestArchive:
		return checkManifest(r)
	}
	return fmt.Errorf("%s is not a stream a Postgres base backup has", name)
}

// checkTar reads a tar archive to its end, every member's content
// included, and checks it holds the required files.
func checkTar(r io.Reader, required []string) error {
	tr := tar.NewReader(r)
	need := map[string]bool{}
	for _, f := range required {
		need[f] = true
	}
	members := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the archive does not read after %d members: %w", members, err)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil { // #nosec G110 -- nothing is decompressed: the stored stream is read as it is
			return fmt.Errorf("member %s does not read: %w", h.Name, err)
		}
		delete(need, strings.TrimPrefix(h.Name, "./"))
		members++
	}
	if len(need) > 0 {
		missing := make([]string, 0, len(need))
		for f := range need {
			missing = append(missing, f)
		}
		sort.Strings(missing)
		return fmt.Errorf("the archive (%d members) lacks %s, so it is not a complete base backup", members, strings.Join(missing, ", "))
	}
	return nil
}

// checkManifest reads a backup manifest: JSON with a version and the
// files backed up.
func checkManifest(r io.Reader) error {
	var m struct {
		Version *int              `json:"PostgreSQL-Backup-Manifest-Version"`
		Files   []json.RawMessage `json:"Files"`
	}
	dec := json.NewDecoder(r)
	if err := dec.Decode(&m); err != nil {
		return fmt.Errorf("the backup manifest is not JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the backup manifest has more after its end")
	}
	if m.Version == nil || len(m.Files) == 0 {
		return errors.New("the backup manifest has no version or lists no files")
	}
	return nil
}
