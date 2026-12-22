package testkit

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
)

type recordingOutput struct {
	testing.TB
	output  bytes.Buffer
	cleanup []func()
}

func (r *recordingOutput) Helper()           {}
func (r *recordingOutput) Cleanup(f func())  { r.cleanup = append(r.cleanup, f) }
func (r *recordingOutput) Output() io.Writer { return &r.output }

func TestLogHandlerWritesRedactedLinesAndDetaches(t *testing.T) {
	recorder := &recordingOutput{TB: t}
	logger := slog.New(LogHandler(recorder))
	logger.Info("kept line", "password", "hunter2", "route_id", "members.show")
	logger.Debug("debug line")
	written := recorder.output.String()
	if !strings.Contains(written, "kept line") || !strings.Contains(written, "members.show") || strings.Contains(written, "hunter2") || strings.Contains(written, "debug line") {
		t.Fatal("unexpected test log", written)
	}
	for _, cleanup := range recorder.cleanup {
		cleanup()
	}
	logger.Error("after the test")
	if recorder.output.String() != written {
		t.Fatal("handler wrote after cleanup")
	}
}
