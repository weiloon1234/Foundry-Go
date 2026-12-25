package application

import (
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
)

// StatementDetectorSettings enables N+1 warnings for one kind of work: HTTP
// requests (http), job attempts (worker) or scheduled runs (scheduler). Disabled
// installs nothing. Outside the "development" namespace, AllowNonDevelopment is
// required.
// Example: settings.HTTP.StatementDetector.Enabled = true.
type StatementDetectorSettings struct {
	// Enabled turns detection on. The section that holds it, worker or scheduler, must be enabled too; a process
	// without HTTP ignores it for http.
	Enabled bool
	// AllowNonDevelopment permits detection when the namespace environment is not "development", "testing"
	// included.
	AllowNonDevelopment bool
	// Limits sets how often one statement shape may run in a scope (default 10) and how many shapes it counts
	// (default 128).
	Limits database.StatementDetectorConfig
}

// kernelDetectors are nil where detection is disabled.
type kernelDetectors struct{ worker, scheduler *database.StatementDetector }

// prepareStatementDetector creates at most one installed detector; every other
// section records its scopes for it under its own limits.
func prepareStatementDetector(s Settings, logger *slog.Logger) ([]infrastructure.Option, []http.Middleware, kernelDetectors, error) {
	var installed *database.StatementDetector
	var kernels kernelDetectors
	var middleware []http.Middleware
	prepare := func(key string, available bool, c StatementDetectorSettings) (*database.StatementDetector, error) {
		if !c.Enabled {
			return nil, nil
		}
		if !available {
			return nil, safeerror.NewFault(fault.Invalid, key+".statement_detector requires "+key+" to be enabled")
		}
		if s.Services.Namespace.Environment != "development" && !c.AllowNonDevelopment {
			return nil, safeerror.NewFault(fault.Invalid, key+".statement_detector outside development requires explicit AllowNonDevelopment")
		}
		if installed != nil {
			return installed.WithLimits(c.Limits)
		}
		d, err := database.NewStatementDetector(c.Limits)
		installed = d
		return d, err
	}
	requests, err := prepare("http", true, s.HTTP.StatementDetector)
	if err != nil {
		return nil, nil, kernels, err
	}
	if !s.HTTP.Enabled {
		// A worker and a scheduler read the same configuration and run without HTTP: its section is
		// checked there and installs nothing.
		installed = nil
	} else if requests != nil {
		middleware = []http.Middleware{http.StatementDetector(requests, logger)}
	}
	if kernels.worker, err = prepare("worker", s.Worker.Enabled, s.Worker.StatementDetector); err != nil {
		return nil, nil, kernels, err
	}
	if kernels.scheduler, err = prepare("scheduler", s.Scheduler.Enabled, s.Scheduler.StatementDetector); err != nil {
		return nil, nil, kernels, err
	}
	if installed == nil {
		return nil, nil, kernels, nil
	}
	return []infrastructure.Option{infrastructure.WithStatementDetector(installed)}, middleware, kernels, nil
}
