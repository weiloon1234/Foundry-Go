package foundation

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestStartupDeadlineBeforeTimerCallback(t *testing.T) {
	var app *App
	var output bytes.Buffer
	handler := slog.NewJSONHandler(&output, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.MessageKey && attr.Value.String() == "application ready" {
				// Model the clock passing the deadline while the timer callback
				// is still queued, without depending on scheduler timing.
				app.mu.Lock()
				app.startupDeadline = time.Now().Add(-time.Second)
				app.mu.Unlock()
			}
			return attr
		},
	})
	var err error
	app, err = NewBuilder(WithLogger(slog.New(handler)), WithStartupTimeout(time.Hour)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); !errors.Is(err, fault.Timeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start returned %v after its deadline", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); !errors.Is(err, fault.Timeout) {
		t.Fatalf("Shutdown lost the startup timeout: %v", err)
	}
	if !strings.Contains(output.String(), "application startup failed") {
		t.Error("startup deadline was not logged as a failure")
	}
}
