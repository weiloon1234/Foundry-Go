package database

import (
	"context"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/startretry"
)

// WithStartupLog supplies diagnostics for direct Open/Prepare callers. Modules
// inherit their application's logger by default. Logs contain pool role,
// attempt, elapsed time, retry delay and classification, never connection
// strings or driver error text. This option does not enable query timing.
func WithStartupLog(logger *slog.Logger) Option {
	return func(settings *poolSettings) error {
		if logger == nil || settings.startupLogger != nil {
			return safeerror.NewFault(fault.Invalid, "database startup logging requires one non-nil logger")
		}
		settings.startupLogger = logger
		return nil
	}
}

func startupLog(ctx context.Context, logger *slog.Logger, role PoolRole, record startretry.Record) {
	if logger == nil {
		return
	}
	// A custom log handler must not prevent Start from releasing its ownership
	// by panicking or calling Goexit. Wait for actual handler exit; no detached
	// logging work or recursive fallback logger is created.
	_ = callback.Isolated("database startup logger", func() error {
		attributes := []slog.Attr{
			slog.String("role", string(role)), slog.Int("attempt", record.Attempt),
			slog.Duration("elapsed", record.Elapsed), slog.Duration("retry_delay", record.Wait),
		}
		if classified, ok := safeerror.UnwrapOwned(record.Err).(*Error); ok && classified != nil {
			attributes = append(attributes, slog.String("code", diagnosticCode(classified.Code())), slog.String("sqlstate", diagnosticState(classified.SQLState())))
		}
		logger.LogAttrs(context.WithoutCancel(ctx), record.Level, "database startup "+string(record.State), attributes...)
		return nil
	})
}
