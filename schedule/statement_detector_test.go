package schedule_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

func TestScheduledRunStatementScope(t *testing.T) {
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 2, MaxShapes: 4})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	loop := 2
	f := configuredFixture(t, func(config *schedule.Config) {
		config.StatementDetector = detector
		config.Logger = slog.New(slog.NewJSONHandler(&output, nil))
	}, every(t, "statements.rollup", func(ctx context.Context, _ schedule.Invocation) error {
		for range loop {
			detector.Observe(ctx, database.QueryEvent{Statement: "select loop"})
		}
		return nil
	}))
	// Each run owns its scope, so two runs at the threshold stay quiet.
	for range 2 {
		if _, err := f.scheduler.RunNow(t.Context(), "statements.rollup"); err != nil {
			t.Fatal(err)
		}
	}
	if output.Len() != 0 {
		t.Fatal(output.String())
	}
	loop = 3
	if _, err := f.scheduler.RunNow(t.Context(), "statements.rollup"); err != nil {
		t.Fatal(err)
	}
	if text := output.String(); !strings.Contains(text, `"msg":"repeated database statement shape"`) || !strings.Contains(text, `"schedule":"statements.rollup"`) || !strings.Contains(text, `"count":3`) {
		t.Fatal(text)
	}
}
