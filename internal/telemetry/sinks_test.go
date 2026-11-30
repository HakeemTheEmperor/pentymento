// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package telemetry

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTeeLogger(t *testing.T) {
	var out, file bytes.Buffer
	log, err := NewTeeLogger(slog.LevelInfo, []Sink{
		{W: &out, Format: FormatText}, {W: &file, Format: FormatJSON, Level: slog.LevelWarn},
	})
	if err != nil {
		t.Fatal(err)
	}
	log.With("target", "prod-pg").Info("capture started")
	log.Warn("slot retains 12 GiB", "component", "agent")
	if n := strings.Count(out.String(), "\n"); n != 2 {
		t.Errorf("text sink got %d lines:\n%s", n, out.String())
	}
	lines := strings.Split(strings.TrimSpace(file.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("the warn-only sink got %d lines:\n%s", len(lines), file.String())
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	for _, k := range baseKeys {
		if _, ok := rec[k]; !ok {
			t.Errorf("line lacks %s: %s", k, lines[0])
		}
	}
	if _, err := NewTeeLogger(slog.LevelInfo, []Sink{{W: &out, Format: "xml"}}); err == nil {
		t.Error("a bad format was accepted")
	}
}

func TestRotatingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "agent.log")
	r, err := OpenRotatingFile(path, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 39) + "\n") // 40 bytes
	for range 9 {
		if _, err := r.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	// 9 lines of 40 bytes, 2 per 100-byte file: the current file and two
	// rotated ones are kept, the oldest dropped.
	for _, p := range []string{path, path + ".1", path + ".2"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if info.Size() > 100 || info.Size()%40 != 0 {
			t.Errorf("%s holds %d bytes: lines were split or the size passed", p, info.Size())
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Errorf("a third rotated file was kept: %v", err)
	}
	// Reopening appends.
	r, err = OpenRotatingFile(path, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = r.Write([]byte("tail line\n"))
	_ = r.Close()
	tail, err := Tail(path, 70)
	if err != nil || !strings.HasSuffix(string(tail), "tail line\n") || strings.HasPrefix(string(tail), "x") && len(tail) > 70 {
		t.Errorf("tail = %q, %v", tail, err)
	}
	if b, err := Tail(filepath.Join(t.TempDir(), "none.log"), 10); err != nil || len(b) != 0 {
		t.Errorf("tail of a missing log = %q, %v", b, err)
	}
}

func TestEventText(t *testing.T) {
	r := slog.NewRecord(time.Now(), slog.LevelWarn, "slot retains 12 GiB", 0)
	r.AddAttrs(slog.String("target", "prod-pg"), slog.String("job", ""), slog.Int("bytes", 12))
	got := eventText(r, []slog.Attr{slog.String("component", "agent")})
	if got != "slot retains 12 GiB component=agent target=prod-pg bytes=12" {
		t.Errorf("event text = %q", got)
	}
	h, closeFn, err := OpenEventLog("pentym-test")
	if err != nil {
		t.Skipf("no event log here: %v", err)
	}
	defer func() { _ = closeFn() }()
	if h != nil && h.Enabled(t.Context(), slog.LevelInfo) {
		t.Error("the event log takes info lines")
	}
}
