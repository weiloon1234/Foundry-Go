package database

import (
	"bytes"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/startretry"
	"log/slog"
	"strings"
	"testing"
)

func TestStructuredDiagnosticSnapshotsRejectApplicationText(t *testing.T) {
	raw := &Error{operation: "execute", detail: Detail{Code: QueryFailed, SQLState: "password=hunter2", Constraint: "private constraint"}, outcome: NoCommit}
	err := presentFailure(raw)
	before := errordiag.Describe(err)
	raw.operation = "password=hunter2"
	raw.detail.Code = Code("password=hunter2")
	raw.outcome = Outcome("password=hunter2")
	after := errordiag.Describe(err)
	if fmt.Sprint(before.Attributes) != fmt.Sprint(after.Attributes) || strings.Contains(fmt.Sprint(after), "hunter2") || strings.Contains(fmt.Sprint(after), "private constraint") {
		t.Fatal("database attributes were mutable or trusted adapter metadata")
	}
	if _, ok := safeerror.OwnedMessage(err); !ok {
		t.Fatal("missing construction snapshot")
	}
	private := NewError("password=hunter2", Code("password=hunter2"))
	if strings.Contains(fmt.Sprint(errordiag.Describe(private)), "hunter2") {
		t.Fatal("public database error became diagnostic authority")
	}
}

func TestFailureNamesThePublishedCondition(t *testing.T) {
	const want = "[{database_code query_failed} {database_sqlstate 42703} {database_condition undefined_column} {database_operation query}]"
	failure := presentFailure(&Error{operation: "query", detail: Detail{Code: QueryFailed, SQLState: "42703"}})
	if got := fmt.Sprint(errordiag.Describe(failure).Attributes); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	private := presentFailure(&Error{operation: "query", detail: Detail{Code: QueryFailed, SQLState: "MYKEY"}})
	if got := fmt.Sprint(errordiag.Describe(private).Attributes); strings.Contains(got, "MYKEY") || strings.Contains(got, "sqlstate") {
		t.Fatalf("a state that PostgreSQL does not publish was named: %s", got)
	}
}

func TestStartupReportRejectsPrivateAdapterMetadata(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	failure := &Error{operation: "start", detail: Detail{Code: Code("password=hunter2"), SQLState: "MYKEY"}}
	startupLog(t.Context(), logger, PrimaryPool, startretry.Record{State: startretry.Failed, Level: slog.LevelError, Attempt: 1, Err: failure})
	if strings.Contains(output.String(), "hunter2") || strings.Contains(output.String(), "MYKEY") || !strings.Contains(output.String(), "query_failed") {
		t.Fatal("startup log trusted arbitrary adapter classification")
	}
}
