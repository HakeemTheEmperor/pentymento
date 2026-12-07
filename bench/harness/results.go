// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Record is one measurement, a line of raw.jsonl. Values hold the
// numbers, named with their unit, such as peak_rss_bytes or tps.
type Record struct {
	Metric  string             `json:"metric"`
	Engine  string             `json:"engine"`
	Tool    string             `json:"tool"`
	Case    string             `json:"case,omitempty"`
	SizeGB  float64            `json:"size_gb,omitempty"`
	Run     int                `json:"run"`
	Time    time.Time          `json:"time"`
	Values  map[string]float64 `json:"values"`
	Failure string             `json:"failure,omitempty"`
}

// Metric names, as raw.jsonl records them.
const (
	mPeakMemory = "peak_memory"     // 1
	mStorage    = "storage_30_days" // 2
	mUndo       = "undo_drop"       // 3
	mOverhead   = "overhead"        // 4
	mLag        = "capture_lag"     // 5
)

// Recorder appends records to raw.jsonl as they are measured, so a run
// that stops part-way keeps what it measured.
type Recorder struct {
	mu sync.Mutex
	f  *os.File
}

func newRecorder(dir string) (*Recorder, error) {
	f, err := os.OpenFile(filepath.Join(dir, "raw.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644) // #nosec G302 G304 -- results are published
	if err != nil {
		return nil, err
	}
	return &Recorder{f: f}, nil
}

func (r *Recorder) add(rec Record) {
	if rec.Time.IsZero() {
		rec.Time = time.Now().UTC()
	}
	b, _ := json.Marshal(rec)
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = r.f.Write(append(b, '\n'))
	var parts []string
	for k, v := range rec.Values {
		parts = append(parts, fmt.Sprintf("%s=%g", k, v))
	}
	status := strings.Join(parts, " ")
	if rec.Failure != "" {
		status = "FAILED: " + rec.Failure
	}
	logf("  %s %s %s %s %gGB run %d: %s", rec.Metric, rec.Engine, rec.Tool, rec.Case, rec.SizeGB, rec.Run, status)
}

func (r *Recorder) close() error { return r.f.Close() }

// readRecords reads a run's raw.jsonl.
func readRecords(path string) ([]Record, error) {
	f, err := os.Open(path) // #nosec G304 -- a results file named by the user
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// Environment describes the machine and software a run measured, saved
// as environment.json beside the results (PRD 10.3: documented hardware).
type Environment struct {
	Scale        string            `json:"scale"`
	Runs         int               `json:"runs"`
	Start        time.Time         `json:"start"`
	InstanceType string            `json:"instance_type"`
	Region       string            `json:"region"`
	CPU          string            `json:"cpu"`
	CPUs         int               `json:"cpus"`
	MemoryBytes  int64             `json:"memory_bytes"`
	Disk         string            `json:"disk"`
	Kernel       string            `json:"kernel"`
	Versions     map[string]string `json:"versions"`
	S3           string            `json:"s3"`
}

// describe collects the environment. Everything is best effort: a value
// it cannot read stays empty, and the README says so.
func describe(ctx context.Context, c *Config) Environment {
	e := Environment{Scale: c.Scale.Name, Runs: c.Runs, Start: time.Now().UTC(), Versions: map[string]string{}}
	out := func(name string, args ...string) string {
		s, err := must(ctx, Cmd{Name: name, Args: args})
		if err != nil {
			return ""
		}
		return s
	}
	// The instance type from EC2's metadata service, with IMDSv2.
	if tok := out("curl", "-sf", "-m", "2", "-X", "PUT", "-H", "X-aws-ec2-metadata-token-ttl-seconds: 60", "http://169.254.169.254/latest/api/token"); tok != "" {
		h := "X-aws-ec2-metadata-token: " + tok
		e.InstanceType = out("curl", "-sf", "-m", "2", "-H", h, "http://169.254.169.254/latest/meta-data/instance-type")
		e.Region = out("curl", "-sf", "-m", "2", "-H", h, "http://169.254.169.254/latest/meta-data/placement/region")
	}
	for _, line := range strings.Split(out("lscpu"), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "Model name" {
			e.CPU = strings.TrimSpace(v)
		}
	}
	e.CPUs, _ = strconv.Atoi(out("nproc"))
	for _, line := range strings.Split(out("cat", "/proc/meminfo"), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			e.MemoryBytes = kb * 1024
		}
	}
	e.Disk = out("bash", "-c", "findmnt -no SOURCE "+c.Data+" | xargs -r lsblk -dno MODEL,SIZE 2>/dev/null || true")
	e.Kernel = out("uname", "-r")
	for name, args := range map[string][]string{
		"pentym": {c.Pentym, "--version"}, "postgres": {c.PGBin + "/postgres", "--version"},
		"mongod": {"mongod", "--version"}, "mongodump": {"mongodump", "--version"},
		"pgbackrest": {"pgbackrest", "version"}, "wal-g": {"wal-g", "--version"}, "pbm": {"pbm", "version", "--short"},
	} {
		if v := out(args[0], args[1:]...); v != "" {
			e.Versions[name] = strings.SplitN(v, "\n", 2)[0]
		}
	}
	// The region, not the bucket: its name is the operator's own, and
	// these results are published.
	e.S3 = c.S3.Region
	if c.S3.Endpoint != "" {
		e.S3 += " at " + c.S3.Endpoint
	}
	return e
}
