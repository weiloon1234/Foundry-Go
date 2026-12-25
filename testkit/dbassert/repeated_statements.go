package dbassert

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/statementlog"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// RepeatedStatements returns a log handler that fails t when a statement detector
// (HTTP, worker or scheduler) reports a repeated shape, or more shapes than it can
// count. Enable the detectors in the application settings and use this handler for
// the application logger. Records are forwarded to next; nil forwards them to
// testkit.LogHandler(t), so a failing test shows the log of its application, such as
// the cause of a 500, and a passing one stays quiet. Pass slog.DiscardHandler to drop
// them. After test cleanup, records only forward.
// Example: logger := slog.New(dbassert.RepeatedStatements(t, nil)).
func RepeatedStatements(t testing.TB, next slog.Handler) slog.Handler {
	t.Helper()
	if next == nil {
		next = testkit.LogHandler(t)
	}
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
}

func repeatedStatements(t statementReporter, next slog.Handler) slog.Handler {
	t.Helper()
	state := &statementLogState{t: t}
	t.Cleanup(func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.t = nil
	})
	return &statementLogHandler{state: state, next: next}
}

// Enabled accepts warnings, the detector's level, whatever next is configured for.
func (h *statementLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level == slog.LevelWarn || h.next.Enabled(ctx, level)
}

// Handle reports detector records to the test and forwards records next accepts.
func (h *statementLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == statementlog.Repeated || r.Message == statementlog.Incomplete {
		h.state.report(statementFindings(r))
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs keeps detection and adds attrs to the forwarded handler.
func (h *statementLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &statementLogHandler{state: h.state, next: h.next.WithAttrs(attrs)}
}

// WithGroup keeps detection and opens a group on the forwarded handler.
func (h *statementLogHandler) WithGroup(name string) slog.Handler {
	return &statementLogHandler{state: h.state, next: h.next.WithGroup(name)}
}

func (s *statementLogState) report(findings []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.t == nil {
		return
	}
	s.t.Helper()
	for _, finding := range findings {
		s.t.Errorf("%s", finding)
	}
}

// statementFindings reads only the detector's own record attributes, which hold
// plain values, so no other attribute's LogValuer runs here.
func statementFindings(r slog.Record) []string {
	fields := make(map[string]slog.Value, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value; return true })
	if r.Message == statementlog.Repeated {
		return []string{fmt.Sprintf("database shape %s ran %v times (threshold %v), call sites %v", fields["shape"], fields["count"], fields["threshold"], fields["call_sites"])}
	}
	// Counts stay exact when only call sites are truncated; a full shape table
	// means some statements were never counted.
	if isTrue(fields["shape_capacity_exceeded"]) {
		return []string{"database statement shape capacity exceeded; observation incomplete"}
	}
	return nil
}

func isTrue(v slog.Value) bool { return v.Kind() == slog.KindBool && v.Bool() }
