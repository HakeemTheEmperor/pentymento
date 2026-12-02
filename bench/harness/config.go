// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Scale sets the size of a run. full is the published configuration
// (PRD 10.3); small runs every scenario quickly, to check the harness.
type Scale struct {
	Name string
	// SizesGB are the datasets for peak memory (metric 1) and undo time
	// (metric 3).
	SizesGB []float64
	// ChurnGB and Days are the dataset and the number of daily snapshots
	// for storage (metric 2).
	ChurnGB float64
	Days    int
	// LoadGB is the dataset for overhead (metric 4) and capture lag
	// (metric 5), and Duration how long each load runs.
	LoadGB   float64
	Duration time.Duration
	// Clients is the number of concurrent clients of a load.
	Clients int
	// Rates are the transaction or operation rates capture lag is
	// measured at.
	Rates []int
	// Settle is how long a load runs before a drop, and after it (metric 3).
	Settle time.Duration
	// ReadyLimit is how long a tool may take, after a drop, to be able to
	// restore to before it (metric 3) before the harness records a
	// failure.
	ReadyLimit time.Duration
	// UndoLimit is how long one tool's undo may take (metric 3).
	UndoLimit time.Duration
}

var scales = map[string]Scale{
	"full": {Name: "full", SizesGB: []float64{10, 50, 100}, ChurnGB: 10, Days: 30, LoadGB: 50,
		Duration: 5 * time.Minute, Clients: 16, Rates: []int{500, 2000, 8000}, Settle: 2 * time.Minute, ReadyLimit: 30 * time.Minute, UndoLimit: 6 * time.Hour},
	"small": {Name: "small", SizesGB: []float64{0.1}, ChurnGB: 0.1, Days: 3, LoadGB: 0.1,
		Duration: 20 * time.Second, Clients: 4, Rates: []int{50, 200}, Settle: 15 * time.Second, ReadyLimit: 5 * time.Minute, UndoLimit: 10 * time.Minute},
}

// Engines and tools the harness knows.
var (
	allEngines = []string{"postgres", "mongodb"}
	allTools   = []string{"pentym", "baseline", "pgbackrest", "walg", "pbm"}
	// toolEngines are the engines each tool backs up.
	toolEngines = map[string][]string{
		"pentym": {"postgres", "mongodb"}, "baseline": {"postgres", "mongodb"},
		"pgbackrest": {"postgres"}, "walg": {"postgres"}, "pbm": {"mongodb"},
	}
)

// Config is a run's settings: flags, and the machine's environment
// (bench/bench.env).
type Config struct {
	Scale   Scale
	Runs    int
	Metrics []int
	Engines []string
	Tools   []string
	Out     string
	// Data is the data disk, as bootstrap.sh mounted it.
	Data string
	// Pentym is the pentym binary; Self is this harness's.
	Pentym, Self string
	// PGBin holds the Postgres binaries.
	PGBin string
	S3    S3Config
	// RunID names this run's prefix in the bucket.
	RunID string
}

// S3Config is the bucket every tool writes to, each under its own prefix.
type S3Config struct {
	Bucket, Region, Endpoint string
	PathStyle                bool
}

// usesTool reports whether a run includes tool for engine.
func (c *Config) usesTool(tool, engine string) bool {
	return contains(c.Tools, tool) && contains(c.Engines, engine) && contains(toolEngines[tool], engine)
}

func (c *Config) usesMetric(m int) bool {
	for _, x := range c.Metrics {
		if x == m {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// splitList parses a comma-separated flag against the allowed values.
func splitList(s string, allowed []string) ([]string, error) {
	var out []string
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !contains(allowed, f) {
			return nil, fmt.Errorf("%q is not one of %s", f, strings.Join(allowed, ", "))
		}
		out = append(out, f)
	}
	return out, nil
}

func parseMetrics(s string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n < 1 || n > 5 {
			return nil, fmt.Errorf("metric %q is not 1 to 5", f)
		}
		out = append(out, n)
	}
	return out, nil
}

// envConfig reads the machine's settings from the environment.
func envConfig() (S3Config, string, string, error) {
	s3 := S3Config{
		Bucket: os.Getenv("BENCH_S3_BUCKET"), Region: os.Getenv("BENCH_S3_REGION"),
		Endpoint: os.Getenv("BENCH_S3_ENDPOINT"), PathStyle: os.Getenv("BENCH_S3_PATH_STYLE") == "true",
	}
	if s3.Bucket == "" || s3.Region == "" {
		return s3, "", "", fmt.Errorf("set BENCH_S3_BUCKET and BENCH_S3_REGION (bench/bench.env)")
	}
	data := os.Getenv("BENCH_DATA")
	if data == "" {
		data = "/mnt/nvme"
	}
	pentym := os.Getenv("BENCH_PENTYM")
	if pentym == "" {
		pentym = filepath.Join(data, "bench", "pentym")
	}
	return s3, data, pentym, nil
}

// pgbenchScale is the pgbench scale factor for about gb of data: a scale
// unit is about 15 MiB with its indexes.
func pgbenchScale(gb float64) int {
	s := int(gb*1e9/(15.2*1024*1024) + 0.5)
	return max(s, 1)
}

// mongoDocs is the number of generated documents for about gb of data:
// each holds ten 100-byte fields and an _id, about 1.1 kB as BSON.
func mongoDocs(gb float64) int {
	return max(int(gb*1e9/1100), 1000)
}
