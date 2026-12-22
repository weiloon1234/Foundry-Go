package database_test

import (
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestStatementDetectorWithLimitsSharesTheInstalledScope(t *testing.T) {
	installed, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 4})
	if err != nil {
		t.Fatal(err)
	}
	relaxed, err := installed.WithLimits(database.StatementDetectorConfig{Threshold: 3, MaxShapes: 4})
	if err != nil {
		t.Fatal(err)
	}
	ctx, scope := relaxed.Begin(t.Context())
	for range 3 {
		// Pools observe through the installed detector.
		installed.Observe(ctx, database.QueryEvent{Statement: "select loop"})
	}
	if report := scope.Report(); len(report.Violations) != 0 {
		t.Fatal(report)
	}
	installed.Observe(ctx, database.QueryEvent{Statement: "select loop"})
	if report := scope.Report(); len(report.Violations) != 1 || report.Violations[0].Threshold != 3 {
		t.Fatal(report)
	}
	if _, err := installed.WithLimits(database.StatementDetectorConfig{}); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	var missing *database.StatementDetector
	if _, err := missing.WithLimits(database.DefaultStatementDetectorConfig()); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
}
