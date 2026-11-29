// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"bytes"
	"strings"
	"testing"
)

// TestCheckStream: verify L1 accepts a whole archive and refuses a cut
// one, or a stream a MongoDB snapshot does not have.
func TestCheckStream(t *testing.T) {
	e := &Engine{}
	full := sampleArchive()
	if err := e.CheckStream(ArchiveName, bytes.NewReader(full)); err != nil {
		t.Errorf("a whole archive: %v", err)
	}
	if err := e.CheckStream(ArchiveName, bytes.NewReader(full[:len(full)/2])); err == nil {
		t.Error("half an archive was accepted")
	}
	if err := e.CheckStream("base.tar", bytes.NewReader(full)); err == nil || !strings.Contains(err.Error(), "not a stream") {
		t.Errorf("another stream: %v", err)
	}
}
