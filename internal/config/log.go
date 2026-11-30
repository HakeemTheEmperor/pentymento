// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"fmt"
	"path/filepath"
)

// Log file defaults.
const (
	DefaultLogMaxSizeMB = 50
	DefaultLogMaxFiles  = 5
)

// Log configures the agent's optional log file (SDD 10.1).
type Log struct {
	// File, an absolute path, receives a copy of the agent's log as JSON;
	// empty means none.
	File string `yaml:"file"`
	// MaxSizeMB is the size, in MiB, at which the file is rotated; zero
	// means DefaultLogMaxSizeMB.
	MaxSizeMB int `yaml:"max_size_mb"`
	// MaxFiles is how many rotated files are kept; zero means
	// DefaultLogMaxFiles.
	MaxFiles int `yaml:"max_files"`
}

// MaxSize is the rotation size in bytes.
func (l Log) MaxSize() int64 {
	if l.MaxSizeMB == 0 {
		return DefaultLogMaxSizeMB << 20
	}
	return int64(l.MaxSizeMB) << 20
}

// Keep is how many rotated files are kept.
func (l Log) Keep() int {
	if l.MaxFiles == 0 {
		return DefaultLogMaxFiles
	}
	return l.MaxFiles
}

func (l Log) validate() error {
	if l.File != "" && !filepath.IsAbs(l.File) {
		return fmt.Errorf("log.file must be an absolute path, not %q", l.File)
	}
	if l.MaxSizeMB < 0 || l.MaxFiles < 0 {
		return fmt.Errorf("log.max_size_mb and log.max_files must be 0 or more")
	}
	return nil
}
