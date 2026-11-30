// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Sink is one place log lines go.
type Sink struct {
	W io.Writer
	// Format is FormatText or FormatJSON, or "" for text on a terminal
	// (TTY) and JSON otherwise.
	Format string
	TTY    bool
	// Level is the least level written; nil means the logger's level.
	Level slog.Leveler
}

// NewTeeLogger returns a logger writing each line to every sink, and to
// extra handlers (such as the Windows Event Log) as they choose. Every
// line carries target, job, run_id and component.
func NewTeeLogger(level slog.Leveler, sinks []Sink, extra ...slog.Handler) (*slog.Logger, error) {
	var hs []slog.Handler
	for _, s := range sinks {
		lv := s.Level
		if lv == nil {
			lv = level
		}
		h, err := newHandler(s.W, s.Format, s.TTY, lv)
		if err != nil {
			return nil, err
		}
		hs = append(hs, h)
	}
	for _, h := range extra {
		if h != nil {
			hs = append(hs, h)
		}
	}
	var h slog.Handler = multiHandler(hs)
	if len(hs) == 1 {
		h = hs[0]
	}
	return slog.New(&baseFieldsHandler{h: h, have: map[string]bool{}}), nil
}

func newHandler(w io.Writer, format string, tty bool, level slog.Leveler) (slog.Handler, error) {
	if format == "" {
		format = FormatJSON
		if tty {
			format = FormatText
		}
	}
	opts := &slog.HandlerOptions{Level: level}
	switch format {
	case FormatText:
		return slog.NewTextHandler(w, opts), nil
	case FormatJSON:
		return slog.NewJSONHandler(w, opts), nil
	}
	return nil, fmt.Errorf("log format must be text or json, not %q", format)
}

// multiHandler sends each record to every handler that wants it.
type multiHandler []slog.Handler

func (m multiHandler) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range m {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (m multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range m {
		if h.Enabled(ctx, r.Level) {
			errs = append(errs, h.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}

func (m multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(multiHandler, len(m))
	for i, h := range m {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (m multiHandler) WithGroup(name string) slog.Handler {
	out := make(multiHandler, len(m))
	for i, h := range m {
		out[i] = h.WithGroup(name)
	}
	return out
}

// RotatingFile is a log file that is rotated when it reaches a size:
// <file> becomes <file>.1, <file>.1 becomes <file>.2, and so on, keeping a
// number of old files. It is safe for concurrent use; each Write (one log
// line) lands whole in one file.
type RotatingFile struct {
	path    string
	maxSize int64
	keep    int

	mu   sync.Mutex
	f    *os.File
	size int64
}

// OpenRotatingFile opens path for appending, creating it (and its
// directory) readable by the owner only.
func OpenRotatingFile(path string, maxSize int64, keep int) (*RotatingFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	r := &RotatingFile{path: path, maxSize: maxSize, keep: keep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *RotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- the configured log file
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	r.f, r.size = f, info.Size()
	return nil
}

// Write appends p, rotating first if it would take the file past its
// size.
func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.maxSize {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *RotatingFile) rotate() error {
	if err := r.f.Close(); err != nil {
		return err
	}
	r.f = nil
	_ = os.Remove(fmt.Sprintf("%s.%d", r.path, r.keep))
	for i := r.keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
	}
	if r.keep > 0 {
		if err := os.Rename(r.path, r.path+".1"); err != nil {
			return err
		}
	} else if err := os.Remove(r.path); err != nil {
		return err
	}
	return r.open()
}

// Close closes the file.
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// Tail returns about the last n bytes of the log, from the current file
// and, when it is shorter, the newest rotated one, starting at a whole
// line.
func Tail(path string, n int64) ([]byte, error) {
	var out []byte
	for _, p := range []string{path + ".1", path} {
		b, err := os.ReadFile(p) // #nosec G304 -- the configured log file
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	if int64(len(out)) > n {
		out = out[int64(len(out))-n:]
		if i := strings.IndexByte(string(out), '\n'); i >= 0 {
			out = out[i+1:]
		}
	}
	return out, nil
}

// eventText writes a record for the Event Log: the message, then its
// attributes as key=value.
func eventText(r slog.Record, attrs []slog.Attr) string {
	var b strings.Builder
	b.WriteString(r.Message)
	add := func(a slog.Attr) {
		if a.Value.String() == "" {
			return
		}
		fmt.Fprintf(&b, " %s=%s", a.Key, a.Value.String())
	}
	for _, a := range attrs {
		add(a)
	}
	r.Attrs(func(a slog.Attr) bool { add(a); return true })
	return b.String()
}
