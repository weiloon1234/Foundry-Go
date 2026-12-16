package dbassert

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/statementlog"
)

// RepeatedStatements returns a log handler that fails t when the HTTP statement
// detector reports repeated shapes or incomplete observations. Enable the detector
// in the application settings and use this handler for its logger. Records are
// forwarded to next; nil discards them. After test cleanup, records only forward.
// Example: logger := slog.New(dbassert.RepeatedStatements(t, nil)).
func RepeatedStatements(t testing.TB, next slog.Handler) slog.Handler {
	t.Helper()
	return repeatedStatements(t, next)
}

type statementReporter interface {
	Helper()
	Errorf(string, ...any)
	Cleanup(func())
}

type statementLogState struct {
	mu sync.Mutex
	t  statementReporter
}

type statementLogHandler struct {
	state *statementLogState
	next  slog.Handler
	attrs []slog.Attr
}

func repeatedStatements(t statementReporter, next slog.Handler) slog.Handler {
	if next == nil {
		next = slog.NewTextHandler(io.Discard, nil)
	}
	state := &statementLogState{t: t}
	t.Cleanup(func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.t = nil
	})
	return &statementLogHandler{state: state, next: next}
}

// Enabled accepts every level so detector records are never filtered out.
func (h *statementLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level == slog.LevelWarn || h.next.Enabled(ctx, level)
}

// Handle reports detector records to the test and forwards every record.
func (h *statementLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == statementlog.Repeated || r.Message == statementlog.Incomplete {
		h.report(r)
	}
	return h.next.Handle(ctx, r)
}

func (h *statementLogHandler) report(r slog.Record) {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	t := h.state.t
	if t == nil {
		return
	}
	t.Helper()
	var shape string
	var count, threshold int64
	var sites any
	var capacity, truncated bool
	var read func(slog.Attr)
	read = func(a slog.Attr) {
		v := a.Value.Resolve()
		if v.Kind() == slog.KindGroup {
			for _, child := range v.Group() {
				read(child)
			}
			return
		}
		switch a.Key {
		case "shape":
			if v.Kind() == slog.KindString {
				shape = v.String()
			}
		case "count":
			if v.Kind() == slog.KindInt64 {
				count = v.Int64()
			}
		case "threshold":
			if v.Kind() == slog.KindInt64 {
				threshold = v.Int64()
			}
		case "call_sites":
			sites = v.Any()
		case "shape_capacity_exceeded":
			if v.Kind() == slog.KindBool {
				capacity = v.Bool()
			}
		case "call_sites_truncated":
			if v.Kind() == slog.KindBool {
				truncated = v.Bool()
			}
		}
	}
	for _, a := range h.attrs {
		read(a)
	}
	r.Attrs(func(a slog.Attr) bool { read(a); return true })
	if r.Message == statementlog.Repeated {
		t.Errorf("database shape %s ran %d times (threshold %d), call sites %v", shape, count, threshold, sites)
	} else {
		if capacity {
			t.Errorf("database statement shape capacity exceeded; observation incomplete")
		}
		if truncated {
			t.Errorf("database statement call-site capacity exceeded; observation incomplete")
		}
		if !capacity && !truncated {
			t.Errorf("database statement shape observation incomplete")
		}
	}
}

// WithAttrs keeps detection and adds attrs to the forwarded handler.
func (h *statementLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	owned := append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &statementLogHandler{state: h.state, next: h.next.WithAttrs(attrs), attrs: owned}
}

// WithGroup keeps detection and opens a group on the forwarded handler.
func (h *statementLogHandler) WithGroup(name string) slog.Handler {
	return &statementLogHandler{state: h.state, next: h.next.WithGroup(name), attrs: h.attrs}
}
