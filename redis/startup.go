package redis

import (
	"context"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/startretry"
)

// transientStartFailure reports whether Start can succeed a moment later.
func transientStartFailure(err error) bool {
	if safeerror.HasCode(err, fault.Timeout) || callback.ErrorIs(err, context.DeadlineExceeded) {
		return true
	}
	_, passing := failureCause(err)
	return passing
}

// startupLog reports a start that has to wait. A start at the first attempt logs nothing,
// and the final failure reaches the application, which logs it.
func startupLog(ctx context.Context, logger *slog.Logger) func(startretry.Record) {
	return func(record startretry.Record) {
		if logger == nil || record.State != startretry.Retry && (record.State != startretry.Ready || record.Attempt == 1) {
			return
		}
		attributes := []slog.Attr{slog.Int("attempt", record.Attempt), slog.Duration("elapsed", record.Elapsed)}
		if record.Err != nil {
			attributes = append(attributes, slog.Duration("retry_delay", record.Wait), slog.Any("diagnostic", errordiag.Describe(record.Err)))
		}
		// A custom log handler must not prevent Start from releasing its ownership.
		_ = callback.Isolated("Redis startup logger", func() error {
			logger.LogAttrs(context.WithoutCancel(ctx), record.Level, "Redis startup "+string(record.State), attributes...)
			return nil
		})
	}
}
