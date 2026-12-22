package statementlog

import (
	"context"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
)

// Report logs the violations and incomplete observation of one finished scope,
// adding attrs to every record. A clean scope logs nothing. Logger panics and
// Goexit are contained.
// Example: statementlog.Report(ctx, logger, scope, slog.String("job", name)).
func Report(ctx context.Context, logger *slog.Logger, scope *database.StatementScope, attrs ...slog.Attr) {
	report := scope.Report()
	if len(report.Violations) == 0 && !report.Overflow && !report.CallSiteOverflow {
		return
	}
	_ = callback.Isolated("statement detector logger", func() error {
		ctx := context.WithoutCancel(ctx)
		for _, v := range report.Violations {
			logger.LogAttrs(ctx, slog.LevelWarn, Repeated, append([]slog.Attr{slog.String("shape", v.Shape), slog.Int("count", v.Count), slog.Int("threshold", v.Threshold), slog.Any("call_sites", v.CallSites), slog.Bool("call_sites_truncated", v.CallSiteOverflow)}, attrs...)...)
		}
		if report.Overflow || report.CallSiteOverflow {
			logger.LogAttrs(ctx, slog.LevelWarn, Incomplete, append([]slog.Attr{slog.Bool("shape_capacity_exceeded", report.Overflow), slog.Bool("call_sites_truncated", report.CallSiteOverflow)}, attrs...)...)
		}
		return nil
	})
}
