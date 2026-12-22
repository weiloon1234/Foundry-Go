// Package health owns bounded dependency readiness checks. Process liveness and
// application lifecycle remain distinct from the availability of dependencies.
package health

import (
	"context"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ProbeID identifies a readiness probe.
type ProbeID string

// Probe describes one dependency check. Check must honor its context, perform
// bounded read-only work and avoid side effects. Error text and unwrapped causes
// never enter readiness reports; use the dependency's explicit diagnostics when
// deeper inspection is authorized.
type Probe struct {
	// ID names the probe in reports and is unique within a registry: 1 to 128
	// lowercase letters, digits, '_', '.' or '-', starting with a letter or digit.
	ID ProbeID
	// Check is called by Registry.Check, on its own goroutine, with a context that
	// ends at the probe deadline. A nil result means Up and an error means Down.
	// Check itself is required.
	Check func(context.Context) error
}

// Config configures probe counts, concurrency, and timeouts.
type Config struct {
	// MaxProbes is the most probes NewRegistry accepts, from 1 to 256.
	// DefaultConfig uses 64; zero is refused.
	MaxProbes int
	// MaxConcurrent is the most Check callbacks running at once across all
	// readiness requests, from 1 to 64. DefaultConfig uses 8; zero is refused.
	MaxConcurrent int
	// CheckTimeout bounds one whole Registry.Check call. It must be above zero and
	// at most one minute. DefaultConfig uses 3 seconds.
	CheckTimeout time.Duration
	// ProbeTimeout bounds each probe, including its wait for a MaxConcurrent slot.
	// It must be above zero and at most CheckTimeout. DefaultConfig uses 1 second.
	ProbeTimeout time.Duration
}

// DefaultConfig returns default probe limits and timeouts.
func DefaultConfig() Config {
	return Config{MaxProbes: 64, MaxConcurrent: 8, CheckTimeout: 3 * time.Second, ProbeTimeout: time.Second}
}

// Validate checks probe counts, concurrency, and timeout bounds.
func (c Config) Validate() error {
	if c.MaxProbes < 1 || c.MaxProbes > 256 || c.MaxConcurrent < 1 || c.MaxConcurrent > 64 || c.CheckTimeout <= 0 || c.CheckTimeout > time.Minute || c.ProbeTimeout <= 0 || c.ProbeTimeout > c.CheckTimeout {
		return safeerror.NewFault(fault.Invalid, "invalid readiness probe resource bounds")
	}
	return nil
}

// State is a health probe state.
type State string

const (
	// Up is reported when Check returned nil before its deadline.
	Up State = "up"
	// Down is reported when Check returned an error before its deadline.
	Down State = "down"
	// TimedOut is reported when the probe or whole-check deadline passed first,
	// including while the probe waited for a concurrency slot.
	TimedOut State = "timed_out"
	// Cancelled is reported when the caller's context was cancelled first.
	Cancelled State = "cancelled"
	// CallbackFailed is reported when Check panicked or called runtime.Goexit.
	CallbackFailed State = "callback_failed"
	// Closed is reported when Registry.Close sealed the registry before the probe
	// could start, so Check was not called.
	Closed State = "closed"
)

// Result reports a probe's identifier, state, and elapsed duration.
type Result struct {
	ID       ProbeID       `json:"id"`
	State    State         `json:"state"`
	Duration time.Duration `json:"duration_ns"`
}

// Report owns its result slice, in declaration order. Every configured probe
// contributes a result even after cancellation. Ready requires every result Up.
type Report struct {
	Ready    bool          `json:"ready"`
	Results  []Result      `json:"results"`
	Duration time.Duration `json:"duration_ns"`
}

// Registry owns callback admission across all concurrent readiness requests.
// Checks within one request run concurrently, each under its own ProbeTimeout
// and all under one CheckTimeout; results keep declaration order.
// A callback ignoring cancellation retains its slot and shutdown ownership until
// it actually returns. This prevents repeated health requests leaking goroutines.
// Construction performs no I/O and starts no goroutines. Do not copy a Registry.
type Registry struct {
	config  Config
	probes  []Probe
	slots   chan struct{}
	mu      sync.Mutex
	closing bool
	active  int
	sealed  chan struct{}
	done    chan struct{}
}

// NewRegistry validates and copies probe declarations, rejecting duplicate identifiers and
// excessive probe counts.
func NewRegistry(config Config, probes ...Probe) (*Registry, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if len(probes) > config.MaxProbes {
		return nil, safeerror.NewFault(fault.Invalid, "readiness probe count exceeds its bound")
	}
	seen := make(map[ProbeID]bool, len(probes))
	for _, probe := range probes {
		if len(probe.ID) > 128 || !identifier.Semantic(string(probe.ID)) || probe.Check == nil {
			return nil, safeerror.NewFault(fault.Invalid, "readiness probe requires an ID and callback")
		}
		if seen[probe.ID] {
			return nil, safeerror.NewFault(fault.Duplicate, "duplicate readiness probe ID")
		}
		seen[probe.ID] = true
	}
	return &Registry{config: config, probes: append([]Probe(nil), probes...), slots: make(chan struct{}, config.MaxConcurrent), sealed: make(chan struct{}), done: make(chan struct{})}, nil
}

// Describe returns probe identifiers in registration order.
func (r *Registry) Describe() []ProbeID {
	result := make([]ProbeID, len(r.probes))
	for i, probe := range r.probes {
		result[i] = probe.ID
	}
	return result
}

// Check bounds the complete readiness request and each callback. Probes run
// concurrently up to MaxConcurrent callbacks shared by all requests. Cancellation
// returns the completed/remaining result states together with the context error.
// A dependency failure returns a non-ready report without exporting its error.
func (r *Registry) Check(ctx context.Context) (Report, error) {
	if r == nil || r.done == nil || ctx == nil {
		return Report{}, safeerror.NewFault(fault.Invalid, "readiness requires a registry and context")
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, r.config.CheckTimeout)
	defer cancel()
	result := Report{Ready: true, Results: make([]Result, len(r.probes))}
	// Probes run concurrently; registry slots bound callbacks across requests.
	// Each waiter returns by its probe deadline, so Check stays within its total.
	var waiters sync.WaitGroup
	for i, probe := range r.probes {
		waiters.Go(func() { result.Results[i] = r.check(ctx, probe) })
	}
	waiters.Wait()
	for _, item := range result.Results {
		result.Ready = result.Ready && item.State == Up
	}
	select {
	case <-r.sealed:
		result.Ready = false
	default:
	}
	result.Duration = time.Since(started)
	if err := ctx.Err(); err != nil {
		result.Ready = false
		return result, err
	}
	return result, nil
}

func contextState(ctx context.Context) State {
	if ctx.Err() == context.DeadlineExceeded {
		return TimedOut
	}
	return Cancelled
}

func (r *Registry) acquire(ctx context.Context) State {
	select {
	case r.slots <- struct{}{}:
	case <-r.sealed:
		return Closed
	case <-ctx.Done():
		return contextState(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing {
		<-r.slots
		return Closed
	}
	if ctx.Err() != nil {
		<-r.slots
		return contextState(ctx)
	}
	r.active++
	return Up
}

func (r *Registry) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active--
	<-r.slots
	if r.closing && r.active == 0 {
		close(r.done)
	}
}

func (r *Registry) check(parent context.Context, probe Probe) Result {
	started := time.Now()
	result := Result{ID: probe.ID}
	ctx, cancel := context.WithTimeout(parent, r.config.ProbeTimeout)
	defer cancel()
	if result.State = r.acquire(ctx); result.State != Up {
		result.Duration = time.Since(started)
		return result
	}
	completed := make(chan State, 1)
	go func() {
		defer r.release()
		state := Down
		err := callback.Isolated("readiness probe", func() error {
			if probe.Check(ctx) == nil {
				state = Up
			}
			return nil
		})
		if err != nil {
			state = CallbackFailed
		}
		if ctx.Err() != nil {
			state = contextState(ctx)
		}
		completed <- state
	}()
	select {
	case result.State = <-completed:
	case <-ctx.Done():
		result.State = contextState(ctx)
	}
	result.Duration = time.Since(started)
	return result
}

// Close seals admission immediately. Its deadline bounds only the caller's
// wait; Done closes when every accepted callback has actually exited.
func (r *Registry) Close(ctx context.Context) error {
	if r == nil || r.done == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "readiness close requires a registry and context")
	}
	r.mu.Lock()
	if !r.closing {
		r.closing = true
		close(r.sealed)
		if r.active == 0 {
			close(r.done)
		}
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	default:
	}
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Done returns the registry's completion channel.
func (r *Registry) Done() <-chan struct{} { return r.done }
