package dbassert

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/statementlog"
)

type logTest struct {
	shapeTest
	cleanup func()
}

func (t *logTest) Cleanup(fn func()) { t.cleanup = fn }

func TestRepeatedStatements(t *testing.T) {
	for _, message := range []string{statementlog.Repeated, statementlog.Incomplete, "unrelated warning"} {
		t.Run(message, func(t *testing.T) {
			reporter := &logTest{}
			var output bytes.Buffer
			handler := repeatedStatements(reporter, slog.NewJSONHandler(&output, nil))
			logger := slog.New(handler).With("service", "api").WithGroup("request").With("request_id", "r1")
			logger.Warn(message, "shape", "SELECT id", "count", 2, "threshold", 1, "call_sites", []string{"handler.go:42"}, "shape_capacity_exceeded", true)
			want := 1
			if message == "unrelated warning" {
				want = 0
			}
			if len(reporter.errors) != want {
				t.Fatal(reporter.errors)
			}
			if message == statementlog.Repeated && !strings.Contains(reporter.errors[0], "SELECT id ran 2 times (threshold 1), call sites [handler.go:42]") {
				t.Fatal(reporter.errors)
			}
			if !strings.Contains(output.String(), message) || !strings.Contains(output.String(), "request") {
				t.Fatal(output.String())
			}
			reporter.cleanup()
			logger.Warn(message)
			if len(reporter.errors) != want {
				t.Fatal("reported after cleanup")
			}
			if strings.Count(output.String(), message) != 2 {
				t.Fatal("late record not forwarded")
			}
		})
	}
}

func TestRepeatedStatementsConcurrentCleanup(t *testing.T) {
	reporter := &logTest{}
	logger := slog.New(repeatedStatements(reporter, slog.DiscardHandler))
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 20 {
				logger.Warn(statementlog.Repeated)
			}
		})
	}
	reporter.cleanup()
	wg.Wait()
	before := len(reporter.errors)
	logger.Warn(statementlog.Repeated)
	if len(reporter.errors) != before {
		t.Fatal("reported after cleanup")
	}
}

func TestRepeatedStatementsMiddleware(t *testing.T) {
	reporter := &logTest{}
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := foundryhttp.ApplyMiddleware(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		for range 2 {
			detector.Observe(r.Context(), database.QueryEvent{Statement: "SELECT 1"})
		}
		detector.Observe(r.Context(), database.QueryEvent{Statement: "SELECT id FROM records"})
		w.WriteHeader(204)
	}), foundryhttp.StatementDetector(detector, slog.New(repeatedStatements(reporter, slog.DiscardHandler))))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), "GET", "/", nil))
	if response.Code != 204 || len(reporter.errors) != 2 {
		t.Fatalf("status %d, errors %v", response.Code, reporter.errors)
	}
	reporter.cleanup()
}

func TestRepeatedStatementsAfterTestCompletion(t *testing.T) {
	var logger *slog.Logger
	t.Run("owner", func(t *testing.T) { logger = slog.New(RepeatedStatements(t, nil)) })
	logger.Warn(statementlog.Repeated)
}

type countingValue struct{ calls *int }

func (v countingValue) LogValue() slog.Value { *v.calls++; return slog.IntValue(*v.calls) }

func TestRepeatedStatementsLeavesDownstreamOutputUnchanged(t *testing.T) {
	reporter := &logTest{}
	var output bytes.Buffer
	errorsOnly := slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelError})
	logger := slog.New(repeatedStatements(reporter, errorsOnly))
	logger.Warn("ordinary warning")
	logger.Warn(statementlog.Repeated, "shape", "SELECT id", "count", 2)
	if output.Len() != 0 || len(reporter.errors) != 1 {
		t.Fatalf("output %q, errors %v", output.String(), reporter.errors)
	}
	calls := 0
	slog.New(repeatedStatements(reporter, slog.NewTextHandler(&output, nil))).Warn(statementlog.Repeated, "shape", "SELECT id", "extra", countingValue{&calls})
	if calls != 1 || !strings.Contains(output.String(), "extra=1") {
		t.Fatalf("value resolved %d times: %s", calls, output.String())
	}
}

func TestRepeatedStatementsIgnoresTruncatedCallSites(t *testing.T) {
	reporter := &logTest{}
	slog.New(repeatedStatements(reporter, slog.DiscardHandler)).Warn(statementlog.Incomplete, "shape_capacity_exceeded", false, "call_sites_truncated", true)
	if len(reporter.errors) != 0 {
		t.Fatal(reporter.errors)
	}
}

type outputTest struct {
	testing.TB
	output bytes.Buffer
}

func (t *outputTest) Output() io.Writer { return &t.output }

// Without a handler of its own a test still shows the log of its application.
func TestRepeatedStatementsWritesToTheTestOutputByDefault(t *testing.T) {
	reporter := &outputTest{TB: t}
	logger := slog.New(RepeatedStatements(reporter, nil))
	logger.Error("request failed", "route_id", "members.show", "password", "hunter2")
	if output := reporter.output.String(); !strings.Contains(output, "request failed") || !strings.Contains(output, "members.show") || strings.Contains(output, "hunter2") {
		t.Fatal("unexpected test log", output)
	}
	reporter.output.Reset()
	slog.New(RepeatedStatements(reporter, slog.DiscardHandler)).Error("request failed")
	if reporter.output.Len() != 0 {
		t.Fatal("a silenced log was written", reporter.output.String())
	}
}
