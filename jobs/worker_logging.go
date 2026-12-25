package jobs

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// WorkerOption configures a worker during NewWorker construction.
type WorkerOption func(*Worker) error

// WithWorkerLogger borrows a logger until the worker's Done closes. WorkerModule
// automatically uses the application's configured logger. Standalone NewWorker
// callers can opt in without changing any process-global logger.
func WithWorkerLogger(logger *slog.Logger) WorkerOption {
	return func(worker *Worker) error {
		if logger == nil {
			return safeerror.NewFault(fault.Invalid, "job worker requires a non-nil logger")
		}
		worker.logger.Store(logger)
		return nil
	}
}

// RegisterFailureText adds application error text, bounded to 4 KiB, to the
// failure log record of each job attempt that a worker kernel makes for the
// dispatcher named by key. Inline execution logs no attempts. The text never
// reaches the queue, observations, telemetry or error reporters. The grant's type is internal:
// configured application assembly supplies it for http.failure_text.enabled.
func RegisterFailureText(r *foundation.Registrar, key foundation.Key[*Dispatcher], grant failuretext.Grant) error {
	if r == nil || key.Name() == "" || !grant.Granted() {
		return safeerror.NewFault(fault.Invalid, "job failure text requires a dispatcher and one local-environment grant")
	}
	return contributeOption(r, key, "failure-text", func(worker *Worker) error {
		worker.failureText = true
		return nil
	})
}

// contributedOptions holds the options of every worker kernel and inline
// execution of the dispatcher named by key.
func contributedOptions(key foundation.Key[*Dispatcher]) foundation.Collection[WorkerOption] {
	return foundation.NewCollection[WorkerOption](fmt.Sprintf("jobs.worker-options.%q", key.Name()))
}

func contributeOption(r *foundation.Registrar, key foundation.Key[*Dispatcher], id string, option WorkerOption) error {
	return foundation.Contribute(r, contributedOptions(key), id, func(foundation.Resolver) (WorkerOption, error) { return option, nil })
}

func (w *Worker) logAttempt(ctx context.Context, envelope Envelope, state attemptState, retries uint32, diagnostic fault.Diagnostic) {
	logger := w.logger.Load()
	if logger == nil || !w.config.FailureLog {
		return
	}
	result, applied := state.completion, state.applied
	committed := applied.State != ""
	level := slog.LevelWarn
	message := "job attempt failed"
	if committed && (result.State == Succeeded || result.Reason == RateLimited || result.Reason == CancelRequested || result.Reason == WorkerStopped && result.State != Failed) {
		if applied.State != Failed {
			return
		}
		// The queue failed the job at its lease limit before this attempt's
		// result was confirmed: reason is the queue's, requested_state the attempt's.
		level, message = slog.LevelError, "job completion unconfirmed: queue failed the job at its lease limit"
		result.Reason = applied.Reason
	} else if result.State == Failed || !committed {
		level = slog.LevelError
	}
	if !committed {
		message = "job completion unconfirmed"
	}
	// Only primitive, framework-owned metadata and a redacted diagnostic (type
	// names, fault codes, panic frames) reach custom handlers, and error text only
	// with the grant of a local environment. Logging
	// happens after finalization and never turns a successful effect into a retry.
	// An uncooperative sink still owns its worker slot until it actually exits.
	_ = callback.Isolated("log job attempt", func() error {
		attrs := []slog.Attr{slog.String("job_id", envelope.ID().String()), slog.String("job", string(envelope.Name())),
			slog.Uint64("version", uint64(envelope.Version())), slog.String("queue", string(envelope.Queue())),
			slog.Uint64("attempt", uint64(state.number)), slog.Uint64("max_attempts", uint64(envelope.Policy().Attempts)),
			slog.Uint64("retry", uint64(retries)),
			slog.String("reason", string(result.Reason)), slog.String("requested_state", string(result.State)),
			slog.Duration("retry_delay", result.Delay), slog.Bool("finalized", committed)}
		if !diagnostic.IsZero() {
			attrs = append(attrs, slog.Any("diagnostic", diagnostic))
		}
		if w.failureText && state.failure != nil {
			attrs = append(attrs, slog.String("error_text", failuretext.Text(state.failure)))
		}
		logger.LogAttrs(ctx, level, message, attrs...)
		return nil
	})
}

// logBackendFailure records a queue-authority failure that the worker survives:
// it backs off and keeps running. The diagnostic never contains error text.
func (w *Worker) logBackendFailure(ctx context.Context, operation string, key Key, err error) {
	logger := w.logger.Load()
	if logger == nil || !w.config.FailureLog {
		return
	}
	diagnostic := errordiag.Describe(err)
	_ = callback.Isolated("log worker failure", func() error {
		logger.LogAttrs(ctx, slog.LevelError, "job backend operation failed",
			slog.String("operation", operation), slog.String("queue", string(key.Queue())),
			slog.Any("diagnostic", diagnostic))
		return nil
	})
}

func (w *Worker) logReservationsHeld(ctx context.Context) {
	logger := w.logger.Load()
	if logger == nil {
		return
	}
	_ = callback.Isolated("log job reservations held", func() error {
		logger.LogAttrs(ctx, slog.LevelWarn, "job reservations held by maintenance", slog.Int("queues", len(w.queues)))
		return nil
	})
}

func (w *Worker) logReservationsResumed(ctx context.Context) {
	logger := w.logger.Load()
	if logger == nil {
		return
	}
	_ = callback.Isolated("log job reservations resumed", func() error {
		logger.LogAttrs(ctx, slog.LevelInfo, "job reservations resumed after maintenance", slog.Int("queues", len(w.queues)))
		return nil
	})
}
