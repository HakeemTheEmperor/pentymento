// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRate(t *testing.T) {
	for in, want := range map[string]int64{
		"": 0, "50MB/s": 50 << 20, "512kB/s": 512 << 10, "1GB/s": 1 << 30, " 32kB/s ": 32 << 10, "1024MB/s": 1 << 30,
	} {
		if got, err := ParseRate(in); err != nil || got != want {
			t.Errorf("ParseRate(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"50", "50MB", "50mb/s", "-1MB/s", "0MB/s", "1.5MB/s", "16kB/s", "2GB/s", "1025MB/s", "MB/s"} {
		if _, err := ParseRate(in); err == nil {
			t.Errorf("ParseRate(%q) passed", in)
		}
	}
}

func TestMaxRateConfig(t *testing.T) {
	path := filepath.Join(files(t, map[string]string{"config.yaml": "targets:\n  db:\n    engine: postgres\n    max_rate: 50MB/s\n"}), "config.yaml")
	c, err := Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Targets["db"].Rate() != 50<<20 {
		t.Errorf("rate = %d", c.Targets["db"].Rate())
	}
	path = filepath.Join(files(t, map[string]string{"config.yaml": "targets:\n  db:\n    engine: postgres\n    max_rate: fast\n"}), "config.yaml")
	if _, err := Load(path, nil); err == nil || !strings.Contains(err.Error(), "max_rate") {
		t.Errorf("a bad rate loaded: %v", err)
	}
}
