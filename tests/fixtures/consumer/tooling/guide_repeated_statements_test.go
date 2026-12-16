package tooling

import (
	"log/slog"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/testkit/dbassert"
)

func httpStatementTestBuilder(t *testing.T, settings application.Settings, next slog.Handler) *application.Builder {
	t.Helper()
	// doc-example:begin fail-on-repeated-statements
	settings.HTTP.StatementDetector.Enabled = true
	settings.HTTP.StatementDetector.AllowNonDevelopment = true
	logger := slog.New(dbassert.RepeatedStatements(t, next))
	builder := application.New(settings, application.WithLogger(logger))
	// doc-example:end fail-on-repeated-statements
	return builder
}

func boundedStatementHTTPTestBuilder(t *testing.T, settings application.Settings) *application.Builder {
	t.Helper()
	// doc-example:begin bounded-repeated-statements
	// This test deliberately repeats one bounded statement twenty times.
	settings.HTTP.StatementDetector.Limits.Threshold = 20
	builder := httpStatementTestBuilder(t, settings, nil)
	// doc-example:end bounded-repeated-statements
	return builder
}
