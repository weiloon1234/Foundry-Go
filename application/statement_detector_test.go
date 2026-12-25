package application

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestStatementDetectorConfiguration(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := DefaultSettings()
	opts, middleware, _, err := prepareStatementDetector(s, logger)
	if err != nil || len(opts) != 0 || len(middleware) != 0 {
		t.Fatal("disabled installed work", err)
	}
	s.HTTP.StatementDetector.Enabled = true
	opts, middleware, _, err = prepareStatementDetector(s, logger)
	if err != nil || len(opts) != 1 || len(middleware) != 1 {
		t.Fatal("development detector absent", err)
	}
	s.Services.Namespace.Environment = "production"
	if _, _, _, err = prepareStatementDetector(s, logger); err == nil {
		t.Fatal("production enabled without explicit permission")
	}
	s.HTTP.StatementDetector.AllowNonDevelopment = true
	if _, _, _, err = prepareStatementDetector(s, logger); err != nil {
		t.Fatal(err)
	}
	s.HTTP.StatementDetector.Limits.MaxShapes = 0
	if _, _, _, err = prepareStatementDetector(s, logger); err == nil {
		t.Fatal("invalid limits accepted")
	}
	s.HTTP.StatementDetector.Limits.MaxShapes = 1
	s.HTTP.Enabled = false
	opts, middleware, _, err = prepareStatementDetector(s, logger)
	if err != nil || len(opts) != 0 || len(middleware) != 0 {
		t.Fatal("the setting of the HTTP server stops a worker", err)
	}
	s.HTTP.StatementDetector.AllowNonDevelopment = false
	if _, _, _, err = prepareStatementDetector(s, logger); err == nil {
		t.Fatal("a worker accepted the setting in production")
	}
}

func TestKernelStatementDetectorConfiguration(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := DefaultSettings()
	s.HTTP.Enabled = false
	s.Worker.Enabled, s.Scheduler.Enabled = true, true
	s.Worker.StatementDetector.Enabled = true
	s.Scheduler.StatementDetector.Enabled = true
	opts, middleware, kernels, err := prepareStatementDetector(s, logger)
	if err != nil || len(opts) != 1 || len(middleware) != 0 || kernels.worker == nil || kernels.scheduler == nil {
		t.Fatal("kernel detectors absent", err)
	}
	s.Services.Namespace.Environment = "production"
	if _, _, _, err = prepareStatementDetector(s, logger); err == nil || !strings.Contains(err.Error(), "worker.statement_detector") {
		t.Fatal("production enabled without explicit permission", err)
	}
	s.Worker.StatementDetector.AllowNonDevelopment = true
	s.Scheduler.StatementDetector.AllowNonDevelopment = true
	s.Scheduler.StatementDetector.Limits.Threshold = 0
	if _, _, _, err = prepareStatementDetector(s, logger); err == nil {
		t.Fatal("invalid limits accepted")
	}
	s.Scheduler.StatementDetector.Enabled = false
	s.Worker.Enabled = false
	if _, _, _, err = prepareStatementDetector(s, logger); err == nil {
		t.Fatal("job detector without a worker")
	}
}
