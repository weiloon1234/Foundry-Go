package tooling

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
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

func requestWithKnownRepeats(request *http.Request) *http.Request {
	// doc-example:begin bounded-repeated-statements
	// The import writes each of its at most forty lines with its own statement.
	request = request.WithContext(database.AllowRepeatedStatements(request.Context(), 40))
	// doc-example:end bounded-repeated-statements
	return request
}

func TestKnownRepeatsCoverOneRequest(t *testing.T) {
	detector, err := database.NewStatementDetector(database.DefaultStatementDetectorConfig())
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/imports", nil)
	for _, test := range []struct {
		request *http.Request
		repeats int
		found   int
	}{{request, 11, 1}, {requestWithKnownRepeats(request), 40, 0}, {requestWithKnownRepeats(request), 41, 1}} {
		ctx, scope := detector.Begin(test.request.Context())
		for range test.repeats {
			detector.Observe(ctx, database.QueryEvent{Statement: "insert into lines values ($1)"})
		}
		if report := scope.Report(); len(report.Violations) != test.found {
			t.Fatalf("%d repeats: %+v", test.repeats, report)
		}
	}
}
