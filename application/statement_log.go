package application

import (
	"context"
	"log/slog"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// StatementLogSettings logs each completed database statement at INFO with its
// SQL text, duration, row count and outcome, for local diagnosis. Argument values
// are never logged; literals an application writes into raw SQL are part of the
// text. Build refuses it unless the namespace environment is exactly
// "development" or "testing".
// Example: settings.Log.Statements.Enabled = true.
type StatementLogSettings struct {
	// Enabled logs every statement's SQL text; only a development or testing environment accepts it.
	Enabled bool
}

// maxStatementLogBytes bounds the SQL text of one record.
const maxStatementLogBytes = 4096

const statementLogMessage = "database statement"

// prepareStatementLog returns next unchanged when disabled. Otherwise the
// returned observer logs each statement and then calls next.
func prepareStatementLog(s Settings, logger *slog.Logger, next database.QueryObserver) (database.QueryObserver, error) {
	if !s.Log.Statements.Enabled {
		return next, nil
	}
	if !failuretext.LocalEnvironment(s.Services.Namespace.Environment) {
		return nil, safeerror.NewFault(fault.Invalid, `log.statements.enabled is allowed only in the "development" or "testing" environment`)
	}
	return func(ctx context.Context, event database.QueryEvent) {
		// Isolated so a failing log handler never keeps the event from next.
		_ = callback.Isolated("database statement log", func() error {
			logStatement(ctx, logger, event)
			return nil
		})
		if next != nil {
			next(ctx, event)
		}
	}, nil
}

func logStatement(ctx context.Context, logger *slog.Logger, event database.QueryEvent) {
	if !logger.Enabled(ctx, slog.LevelInfo) {
		return
	}
	sql, truncated := boundedStatement(event.Statement)
	outcome := "ok"
	if event.Code != "" {
		outcome = string(event.Code)
	}
	attrs := []slog.Attr{slog.String("sql", sql), slog.Duration("duration", event.Duration),
		slog.Int64("rows", event.Rows), slog.String("outcome", outcome),
		slog.String("operation", event.Operation), slog.String("role", string(event.Role))}
	if truncated {
		attrs = append(attrs, slog.Bool("sql_truncated", true))
	}
	if event.SQLState != "" {
		attrs = append(attrs, slog.String("sqlstate", event.SQLState))
	}
	// The request and trace identities are added by the logger's correlation.
	if attempt, ok := jobs.Current(ctx); ok {
		attrs = append(attrs, slog.String("job", string(attempt.Name)), slog.String("job_id", attempt.ID.String()), slog.Uint64("attempt", uint64(attempt.Number)))
	}
	if invocation, ok := schedule.Current(ctx); ok {
		attrs = append(attrs, slog.String("schedule", string(invocation.Schedule)), slog.String("occurrence_id", invocation.Occurrence.String()))
	}
	logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelInfo, statementLogMessage, attrs...)
}

// boundedStatement cuts sql at a UTF-8 boundary within maxStatementLogBytes.
func boundedStatement(sql string) (string, bool) {
	if len(sql) <= maxStatementLogBytes {
		return sql, false
	}
	end := maxStatementLogBytes
	for end > 0 && !utf8.RuneStart(sql[end]) {
		end--
	}
	return sql[:end], true
}
