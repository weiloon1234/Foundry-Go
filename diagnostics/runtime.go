// Package diagnostics exposes bounded, payload-free operational views through
// ordinary Foundry routes: authenticated diagnostics routes and, for liveness and
// readiness only, public probes. It owns no listeners or dependencies.
package diagnostics

import (
	"context"
	"sync"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// Config bounds diagnostics requests. Profiling additionally enables the
// Profile endpoint; it stays disabled unless explicitly configured.
type Config struct {
	// MaxConcurrent is how many Route requests one Runtime serves at once; a further one gets 503. Public probes
	// do not count. It must be 1..64: zero is refused, and DefaultConfig uses 8.
	MaxConcurrent int
	// Profiling allows Route to bind the Profile endpoint. While it is false, that route registration fails.
	Profiling bool
}

// DefaultConfig returns a diagnostics concurrency limit of eight.
func DefaultConfig() Config { return Config{MaxConcurrent: 8} }

// Validate checks that diagnostic concurrency is between one and 64.
func (c Config) Validate() error {
	if c.MaxConcurrent < 1 || c.MaxConcurrent > 64 {
		return safeerror.NewFault(fault.Invalid, "invalid diagnostics concurrency limit")
	}
	return nil
}

// Runtime borrows its application recorder and readiness registry. Their owners
// must outlive admitted diagnostics requests. Do not copy a Runtime.
type Runtime struct {
	mu        sync.Mutex
	state     func() foundation.State
	recorder  *observability.Recorder
	lifetime  context.Context
	gate      *maintenance.Gate
	probes    *health.Registry
	slots     chan struct{}
	profiling bool
	profile   chan struct{}
}

func prepare(config Config, probes *health.Registry) (*Runtime, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if probes == nil {
		return nil, safeerror.NewFault(fault.Invalid, "diagnostics requires an explicit readiness registry")
	}
	return &Runtime{probes: probes, slots: make(chan struct{}, config.MaxConcurrent), profiling: config.Profiling, profile: make(chan struct{}, 1)}, nil
}

// New binds an already built app. Module supports ordinary service resolution
// while the app is still being assembled, binding its lifecycle at boot.
func New(app *foundation.App, probes *health.Registry, config Config) (*Runtime, error) {
	if app == nil {
		return nil, safeerror.NewFault(fault.Invalid, "diagnostics requires an application")
	}
	runtime, err := prepare(config, probes)
	if err != nil {
		return nil, err
	}
	if err := runtime.bind(app.Services(), app.State, app.Observability(), app.Maintenance()); err != nil {
		return nil, err
	}
	return runtime, nil
}

func (r *Runtime) bind(services foundation.Resolver, state func() foundation.State, recorder *observability.Recorder, gate *maintenance.Gate) error {
	stopping, err := foundation.Resolve(services, foundation.NewKey[lifecycle.Stopping](lifecycle.StoppingKey))
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != nil {
		return safeerror.NewFault(fault.Conflict, "diagnostics already belongs to an application")
	}
	r.state, r.recorder, r.gate, r.lifetime = state, recorder, gate, stopping.Context
	return nil
}

func (r *Runtime) readinessLifetime() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lifetime
}

func (r *Runtime) source() (foundation.State, *observability.Recorder, *maintenance.Gate) {
	r.mu.Lock()
	state, recorder, gate := r.state, r.recorder, r.gate
	r.mu.Unlock()
	if gate == nil {
		gate = recorder.Gate()
	}
	if state == nil {
		return foundation.Prepared, recorder, gate
	}
	return state(), recorder, gate
}

// LivenessReport reports application liveness and lifecycle state.
type LivenessReport struct {
	Live  bool             `json:"live"`
	State foundation.State `json:"state"`
}

// ReadinessReport reports readiness, lifecycle state, maintenance mode, and dependency health.
type ReadinessReport struct {
	Ready        bool             `json:"ready"`
	State        foundation.State `json:"state"`
	Mode         maintenance.Mode `json:"mode"`
	Dependencies health.Report    `json:"dependencies"`
}

// Snapshot contains application state and observability data.
type Snapshot struct {
	State        foundation.State       `json:"state"`
	Observations observability.Snapshot `json:"observations"`
}

// Liveness reads lifecycle state only. Dependency failures and reversible
// maintenance never cause a restart signal. A stopped app is no longer live.
func (r *Runtime) Liveness() LivenessReport {
	state, _, _ := r.source()
	return LivenessReport{Live: state != foundation.Stopped, State: state}
}

// Readiness checks dependencies only while the app can admit new work. A
// shutdown/maintenance transition during the check is reflected in the result.
func (r *Runtime) Readiness(ctx context.Context) (ReadinessReport, error) {
	report, _, err := r.checkReadiness(ctx)
	return report, err
}

// checkReadiness reports whether a dependency check ran. Public probes cache
// its dependency result only when the check was admitted.
func (r *Runtime) checkReadiness(ctx context.Context) (ReadinessReport, bool, error) {
	state, _, gate := r.source()
	report := ReadinessReport{State: state, Mode: gate.Mode(), Dependencies: health.Report{Results: []health.Result{}}}
	if ctx == nil {
		return report, false, safeerror.NewFault(fault.Invalid, "readiness requires a context")
	}
	if err := ctx.Err(); err != nil {
		return report, false, err
	}
	if state != foundation.Running || report.Mode != maintenance.Serving {
		return report, false, nil
	}
	dependencies, err := r.probes.Check(ctx)
	report.Dependencies = dependencies
	report.State, _, gate = r.source()
	report.Mode = gate.Mode()
	report.Ready = err == nil && dependencies.Ready && report.State == foundation.Running && report.Mode == maintenance.Serving
	return report, true, err
}

// Snapshot returns application state and observations, including the application's maintenance
// mode.
func (r *Runtime) Snapshot() Snapshot {
	state, recorder, gate := r.source()
	observations := recorder.Snapshot()
	// Report the application's gate even when observability is disabled.
	observations.Mode = gate.Mode()
	return Snapshot{State: state, Observations: observations}
}
