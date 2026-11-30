// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package telemetry

import (
	"context"
	"log/slog"

	"golang.org/x/sys/windows/svc/eventlog"
)

// Event Log event IDs.
const (
	eventWarning = 2
	eventError   = 3
)

// OpenEventLog returns a handler that also writes warnings and errors to
// the Windows Event Log under source (SDD 10.1), and a function closing
// it. The service installer registers the source; without it Windows
// still records the events, with a note that the source is unknown.
func OpenEventLog(source string) (slog.Handler, func() error, error) {
	l, err := eventlog.Open(source)
	if err != nil {
		return nil, func() error { return nil }, err
	}
	return &eventLogHandler{l: l}, l.Close, nil
}

type eventLogHandler struct {
	l     *eventlog.Log
	attrs []slog.Attr
}

func (h *eventLogHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }

func (h *eventLogHandler) Handle(_ context.Context, r slog.Record) error {
	text := eventText(r, h.attrs)
	if r.Level >= slog.LevelError {
		return h.l.Error(eventError, text)
	}
	return h.l.Warning(eventWarning, text)
}

func (h *eventLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &eventLogHandler{l: h.l, attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...)}
}

// WithGroup keeps attributes flat: the Event Log has no structure.
func (h *eventLogHandler) WithGroup(string) slog.Handler { return h }
