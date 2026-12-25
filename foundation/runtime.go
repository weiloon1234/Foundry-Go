package foundation

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// Runtime is a provider-scoped view of the running application. Its context is
// the application lifetime; request-specific contexts remain explicit arguments.
type Runtime struct {
	core  *runtimeState
	owner ProviderID
}
type runtimeState struct {
	ctx           context.Context
	cancel        context.CancelCauseFunc
	services      *Services
	logger        *slog.Logger
	clock         clock.Clock
	observability *observability.Recorder
	maintenance   *maintenance.Gate
	app           *App
	tasks         *taskGroup
	mu            sync.Mutex
	sealed        bool
	cleanups      []cleanup
	resourceNames map[resourceName]struct{}
}
type resourceName struct {
	owner ProviderID
	name  ResourceID
}
type taskName struct {
	owner  ProviderID
	name   TaskID
	kernel KernelKind
}

// String returns a kernel or provider-qualified task name.
func (n taskName) String() string {
	if n.kernel != "" {
		return "kernel:" + string(n.kernel)
	}
	return fmt.Sprintf("provider[%s]:%s", n.owner, n.name)
}

type cleanup struct {
	name        string
	close       func(context.Context) error
	observation observability.Name
}

func newRuntime(ctx context.Context, services *Services, logger *slog.Logger, source clock.Clock, recorder *observability.Recorder, gate *maintenance.Gate, app *App) *runtimeState {
	ctx = maintenance.WithContext(observability.WithContext(ctx, recorder), gate)
	lifetime, cancel := context.WithCancelCause(ctx)
	return &runtimeState{ctx: lifetime, cancel: cancel, services: services, logger: logger, clock: source, observability: recorder, maintenance: gate, app: app,
		tasks: newTaskGroup(lifetime, cancel), resourceNames: make(map[resourceName]struct{})}
}

// Context returns the runtime context.
func (r *Runtime) Context() context.Context { return r.core.ctx }

// Services returns the runtime's service registry.
func (r *Runtime) Services() *Services { return r.core.services }

// Logger returns a logger annotated with the owning provider.
func (r *Runtime) Logger() *slog.Logger { return r.core.logger.With("provider", string(r.owner)) }

// Owner returns the owning provider identifier.
func (r *Runtime) Owner() ProviderID { return r.owner }

// Clock returns the runtime's application clock.
func (r *Runtime) Clock() clock.Clock { return r.core.clock }

// Maintenance returns the application's admission gate, also carried by Context.
func (r *Runtime) Maintenance() *maintenance.Gate { return r.core.maintenance }

// State reports the owning application's synchronized lifecycle state. It
// does not infer readiness from individual dependency availability.
func (r *Runtime) State() State { return r.core.app.State() }

// SelectedKernels reports the kernels this process runs. Run and RunKernels
// select them before providers boot, so OnBoot hooks can start optional
// background work only beside particular kernels. It is empty when the
// application was started without selecting a kernel.
func (r *Runtime) SelectedKernels() []KernelKind { return r.core.app.selectedKernels() }

// Go starts a tracked critical task. Any error initiates application shutdown,
// except a cancellation returned after the application context is canceled.
// Use jobs for durable work, not unmanaged goroutines.
func (r *Runtime) Go(name TaskID, run func(context.Context) error) error {
	if !validName(string(name)) {
		return safeerror.NewFault(fault.Invalid, invalidName("task", string(name), r.owner))
	}
	if run == nil {
		return safeerror.NewFault(fault.Invalid, "managed task requires a callback")
	}
	return r.core.tasks.start(taskName{owner: r.owner, name: name}, func(ctx context.Context) error {
		return r.core.observe(ctx, observability.Operation{Kind: observability.Resource, Name: observationName(string(r.owner) + "." + string(name))}, run)
	})
}

// OnShutdown records an acquired resource immediately, including during partial
// startup. Cleanups run once in reverse acquisition order, after all managed
// work exits. Callers retain ownership if registration returns an error.
func (r *Runtime) OnShutdown(name ResourceID, close func(context.Context) error) error {
	if !validName(string(name)) {
		return safeerror.NewFault(fault.Invalid, invalidName("resource", string(name), r.owner))
	}
	if close == nil {
		return safeerror.NewFault(fault.Invalid, "resource cleanup requires a callback")
	}
	key := resourceName{r.owner, name}
	label := fmt.Sprintf("provider[%s]:%s", r.owner, name)
	r.core.mu.Lock()
	defer r.core.mu.Unlock()
	if r.core.sealed {
		return safeerror.NewFault(fault.Closed, "resource registration is closed")
	}
	if _, exists := r.core.resourceNames[key]; exists {
		return safeerror.NewFault(fault.Duplicate, "resource "+label+" is already registered")
	}
	r.core.resourceNames[key] = struct{}{}
	r.core.cleanups = append(r.core.cleanups, cleanup{label, close, observationName(string(r.owner) + "." + string(name))})
	return nil
}

func (r *Runtime) onPluginShutdown(close func(context.Context) error) error {
	r.core.mu.Lock()
	defer r.core.mu.Unlock()
	if r.core.sealed {
		return safeerror.NewFault(fault.Closed, "plugin shutdown registration is closed")
	}
	r.core.cleanups = append(r.core.cleanups, cleanup{"plugin shutdown " + string(r.owner), close, observationName(string(r.owner) + ".shutdown")})
	return nil
}

type taskGroup struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelCauseFunc
	active   map[taskName]struct{}
	sealed   bool
	done     chan struct{}
	failures []error
}

func newTaskGroup(ctx context.Context, cancel context.CancelCauseFunc) *taskGroup {
	return &taskGroup{ctx: ctx, cancel: cancel, active: make(map[taskName]struct{}), done: make(chan struct{})}
}
func (g *taskGroup) start(name taskName, run func(context.Context) error) error {
	return g.launch(name, run, true)
}

// startReported runs a task whose result its caller reports directly. A failure
// still cancels the shared lifetime but is not recorded a second time.
func (g *taskGroup) startReported(name taskName, run func(context.Context) error) error {
	return g.launch(name, run, false)
}

func (g *taskGroup) launch(name taskName, run func(context.Context) error, record bool) error {
	if run == nil {
		return safeerror.NewFault(fault.Invalid, "nil managed task")
	}
	g.mu.Lock()
	if g.sealed || g.ctx.Err() != nil {
		g.mu.Unlock()
		return safeerror.NewFault(fault.Closed, "managed tasks are stopping")
	}
	if _, exists := g.active[name]; exists {
		g.mu.Unlock()
		return safeerror.NewFault(fault.Duplicate, "task "+name.String()+" is already active")
	}
	g.active[name] = struct{}{}
	g.mu.Unlock()
	go func() {
		var err error = safeerror.NewFault(fault.Panicked, "task "+name.String()+" exited without returning")
		defer func() { g.finish(name, err, record) }()
		err = invoke("task "+name.String(), func() error {
			err := run(g.ctx)
			if g.ctx.Err() != nil && lifecycle.CancellationOnly(err) {
				return nil
			}
			return err
		})
	}()
	return nil
}

func (g *taskGroup) finish(name taskName, err error, record bool) {
	g.mu.Lock()
	if err != nil {
		if record {
			g.failures = append(g.failures, err)
		}
		g.cancel(err)
	}
	delete(g.active, name)
	if g.sealed && len(g.active) == 0 {
		close(g.done)
	}
	g.mu.Unlock()
}
func (g *taskGroup) seal() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.sealed {
		g.sealed = true
		if len(g.active) == 0 {
			close(g.done)
		}
	}
	return g.done
}
func (g *taskGroup) pending() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	names := make([]string, 0, len(g.active))
	for name := range g.active {
		names = append(names, name.String())
	}
	sort.Strings(names)
	return names
}
func (g *taskGroup) err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return safeerror.Join("operation failed", g.failures...)
}

// without joins the recorded failures other than this exact one and reports
// whether it was recorded.
func (g *taskGroup) without(excluded error) (others error, recorded bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	kept := slices.DeleteFunc(slices.Clone(g.failures), func(failure error) bool { return failure == excluded })
	return safeerror.Join("operation failed", kept...), len(kept) < len(g.failures)
}
