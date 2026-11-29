// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"fmt"
	"io"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

var _ engine.StreamChecker = (*Engine)(nil)

// CheckStream checks a snapshot's mongodump archive for verify L1: it
// parses to its end, every namespace complete (see ReadArchive).
func (*Engine) CheckStream(name string, r io.Reader) error {
	if name != ArchiveName {
		return fmt.Errorf("%s is not a stream a MongoDB snapshot has", name)
	}
	_, err := ReadArchive(r)
	return err
}
