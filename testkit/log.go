package testkit

import (
	"log/slog"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/logging"
)

// LogHandler returns a handler that writes redacted JSON lines, info level and
// above, to the test's output, so they appear with a failing test or under
// "go test -v". After test cleanup it writes nothing, so work that outlives the
// test cannot panic. Call it before starting the application: cleanups run in
// reverse order, so shutdown logs are still written.
// Example: application.WithLogger(slog.New(testkit.LogHandler(t))).
func LogHandler(t testing.TB) slog.Handler {
	t.Helper()
	output := &testOutput{t: t}
	t.Cleanup(output.detach)
	return logging.JSON(output, logging.Options{}).Handler()
}

type testOutput struct {
	mu sync.Mutex
	t  testing.TB
}

// Write sends one log line to the running test, or discards it after cleanup.
func (o *testOutput) Write(line []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.t == nil {
		return len(line), nil
	}
	return o.t.Output().Write(line)
}

func (o *testOutput) detach() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.t = nil
}
