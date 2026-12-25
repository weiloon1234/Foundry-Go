package schedule

import (
	"context"
	"log/slog"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/statementlog"
)

// coordinationReminder is the shortest time between two records of refused elections.
const coordinationReminder = time.Minute

// reportElection logs the end of a term, and a refused election at most once in each
// reminder interval, also when only some of the attempts fail. An election that
// finds another leader is an ordinary standby and logs nothing.
func (s *Scheduler) reportElection(ctx context.Context, led bool, err error) {
	if err == nil || !led && time.Since(s.troubled) < coordinationReminder {
		return
	}
	message := "scheduler coordination failed"
	if led {
		message = "scheduler leadership lost"
	}
	s.troubled = time.Now()
	s.log(ctx, slog.LevelError, message, slog.String("group", string(s.config.Group)), slog.Any("diagnostic", errordiag.Describe(err)))
}

// reportLeading ends the trouble that reportElection logged.
func (s *Scheduler) reportLeading(ctx context.Context) {
	if !s.troubled.IsZero() {
		s.log(ctx, slog.LevelInfo, "scheduler leadership restored", slog.String("group", string(s.config.Group)))
	}
	s.troubled = time.Time{}
}

// reportClock logs a clock that went back and the time that is left out for it.
func (s *Scheduler) reportClock(ctx context.Context, back time.Duration) {
	if back == 0 {
		return
	}
	s.log(ctx, slog.LevelWarn, "scheduler clock moved back", slog.String("group", string(s.config.Group)),
		slog.Duration("moved_back", back), slog.Time("passed_from", s.passage.from), slog.Time("passed_until", s.passage.to))
}

// reportCursors names each schedule with catch-up that waits for a cursor ahead of now.
func (s *Scheduler) reportCursors(ctx context.Context, now time.Time) {
	for i, d := range s.registry.entries {
		s.mu.Lock()
		cursor, catchUp := s.progress[i].cursor(), s.status[i].Enabled && d.options.CatchUp.Window != 0
		s.mu.Unlock()
		if catchUp && cursor.Sub(now) >= clockStep {
			s.log(ctx, slog.LevelWarn, "schedule cursor is ahead of the clock",
				slog.String("schedule", string(d.id)), slog.Time("cursor", cursor))
		}
	}
}

// reportSkipped logs occurrences the scheduler decided not to run. It runs
// outside the scheduler mutex so a slow sink cannot stall admission.
func (s *Scheduler) reportSkipped(ctx context.Context, records []Record) {
	for _, record := range records {
		s.log(ctx, slog.LevelWarn, "schedule occurrence skipped",
			slog.String("schedule", string(record.Invocation.Schedule)),
			slog.String("occurrence_id", record.Invocation.Occurrence.String()),
			slog.Time("intended_at", record.Invocation.IntendedAt),
			slog.String("reason", string(record.Reason)))
	}
}

// reportFinished logs failed, cancelled and overlap-skipped invocations with a
// redacted diagnostic: type names, fault codes and panic frames, never payloads,
// and error text only with Config.FailureText. Successful invocations are not logged.
func (s *Scheduler) reportFinished(ctx context.Context, d Declaration, invocation Invocation, state State, reason Reason, diagnostic fault.Diagnostic, failure error) {
	level, message := slog.LevelError, "schedule invocation failed"
	attrs := []slog.Attr{slog.String("schedule", string(invocation.Schedule)),
		slog.String("occurrence_id", invocation.Occurrence.String()),
		slog.Time("intended_at", invocation.IntendedAt),
		slog.String("state", string(state)), slog.String("reason", string(reason))}
	switch state {
	case Failed:
	case Cancelled:
		level, message = slog.LevelWarn, "schedule invocation cancelled"
		attrs = append(attrs, slog.Bool("catch_up", d.options.CatchUp.Window != 0))
	case Skipped:
		// A declined When predicate is a deliberate decision, not a problem.
		if reason == Filtered {
			return
		}
		level, message = slog.LevelWarn, "schedule occurrence skipped"
	default:
		return
	}
	if !diagnostic.IsZero() {
		attrs = append(attrs, slog.Any("diagnostic", diagnostic))
	}
	if s.config.FailureText.Granted() && failure != nil {
		attrs = append(attrs, slog.String("error_text", failuretext.Text(failure)))
	}
	s.log(ctx, level, message, attrs...)
}

// reportStatements logs one run's statement scope with the identity of its schedule.
func (s *Scheduler) reportStatements(ctx context.Context, scope *database.StatementScope, invocation Invocation) {
	s.mu.Lock()
	logger := s.logger
	s.mu.Unlock()
	if logger == nil {
		return
	}
	statementlog.Report(ctx, logger, scope, slog.String("schedule", string(invocation.Schedule)),
		slog.String("occurrence_id", invocation.Occurrence.String()))
}

func (s *Scheduler) logFailure(ctx context.Context, id ID, message string, err error) {
	s.log(ctx, slog.LevelError, message, slog.String("schedule", string(id)), slog.Any("diagnostic", errordiag.Describe(err)))
}

func (s *Scheduler) log(ctx context.Context, level slog.Level, message string, attrs ...slog.Attr) {
	s.mu.Lock()
	logger := s.logger
	s.mu.Unlock()
	if logger == nil {
		return
	}
	_ = callback.Isolated("log schedule outcome", func() error {
		logger.LogAttrs(context.WithoutCancel(ctx), level, message, attrs...)
		return nil
	})
}
