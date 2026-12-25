package application

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/logging"
)

// lifecycleHandler directs foundation records to stderr while the configured
// channel set is outside its open lifetime.
type lifecycleHandler struct {
	configured, bootstrap slog.Handler
	open                  *atomic.Bool
}

func lifecycleLogger(configured *slog.Logger, zone *time.Location, open *atomic.Bool) *slog.Logger {
	bootstrap := logging.JSON(os.Stderr, logging.Options{Location: zone})
	return slog.New(lifecycleHandler{configured.Handler(), bootstrap.Handler(), open})
}

func (h lifecycleHandler) target() slog.Handler {
	if h.open.Load() {
		return h.configured
	}
	return h.bootstrap
}

// Enabled reports whether the active handler accepts the level.
func (h lifecycleHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.target().Enabled(ctx, level)
}

// Handle sends the record to the active handler if that handler accepts its level.
func (h lifecycleHandler) Handle(ctx context.Context, record slog.Record) error {
	target := h.target()
	if !target.Enabled(ctx, record.Level) {
		return nil
	}
	return target.Handle(ctx, record)
}

// WithAttrs returns a lifecycle handler with the attributes applied to both targets.
func (h lifecycleHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.bootstrap = h.bootstrap.WithAttrs(append([]slog.Attr(nil), attrs...))
	h.configured = h.configured.WithAttrs(attrs)
	return h
}

// WithGroup returns a lifecycle handler with the group applied to both targets.
func (h lifecycleHandler) WithGroup(name string) slog.Handler {
	h.bootstrap = h.bootstrap.WithGroup(name)
	h.configured = h.configured.WithGroup(name)
	return h
}
