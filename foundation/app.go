package foundation

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// State reports actual lifecycle state. A timed-out Shutdown wait leaves an
// application Stopping until its outstanding work and cleanup really finish.
type State string

const (
	// Prepared is the state after Build and before Start: services are constructed and no provider has booted.
	Prepared State = "prepared"
	// Starting is the state while providers boot.
	Starting State = "starting"
	// Running is the state after every provider booted; this is when kernels serve.
	Running State = "running"
	// Stopping is the state from the beginning of shutdown until it finishes. During a configured stop delay
	// (WithStopDelay) kernels still serve while the state is Stopping.
	Stopping State = "stopping"
	// Stopped is the final state: shutdown finished, or the application was shut down before it started. A stopped
	// application cannot be started again.
	Stopped State = "stopped"
)

// stopReason distinguishes an owner's request, which honors the configured
// stop delay, from kernel completion or failure, which stop immediately.
type stopReason string

const (
	stopRequested stopReason = "requested"
	stopFailed    stopReason = "failure"
	stopCompleted stopReason = "completed"
)

// App owns provider startup, a selected kernel and reverse-order shutdown.
// Services are available after Build; external resources become ready at Start.
type App struct {
	mu                  sync.Mutex
	settings            settings
	providers           []providerEntry
	services            *Services
	inspection          Inspection
	kernels             map[KernelKind]kernelDefinition
	state               State
	runtime             *runtimeState
	startDone           chan struct{}
	startErr            error
	bootErr             error
	bootTaskFailure     error
	startupDeadline     time.Time
	startupTimeoutErr   error
	done                chan struct{}
	cleanupErr          error
	shutdownErr         error
	listenerFailure     error
	listenerDeadlineSet chan struct{}
	stopWatching        [2]func() bool
	cancelStopping      context.CancelFunc
	stopOnce            sync.Once
	runClaimed          bool
	selected            []KernelKind
	started             time.Time
	stopStarted         time.Time
	deadline            time.Time
}

func newApp(settings settings, providers []providerEntry, services *Services, kernels map[KernelKind]kernelDefinition) *App {
	stopping, cancel := context.WithCancel(context.Background())
	services.stopping = lifecycle.Stopping{Context: stopping}
	return &App{settings: settings, providers: providers, services: services, kernels: kernels,
		state: Prepared, startDone: make(chan struct{}), done: make(chan struct{}), cancelStopping: cancel}
}

// Services returns the application's service registry.
func (a *App) Services() *Services { return a.services }

// Inspect returns an inspection snapshot.
func (a *App) Inspect() Inspection { return a.inspection.snapshot() }

// Logger returns the configured application logger.
func (a *App) Logger() *slog.Logger { return a.settings.logger }

// ShutdownTimeout returns the configured shutdown timeout.
func (a *App) ShutdownTimeout() time.Duration { return a.settings.shutdownTimeout }

// StopDelay returns the configured stop delay.
func (a *App) StopDelay() time.Duration { return a.settings.stopDelay }

// State returns the lifecycle state under the application mutex.
func (a *App) State() State { a.mu.Lock(); defer a.mu.Unlock(); return a.state }

// Done returns the application's completion channel.
func (a *App) Done() <-chan struct{} { return a.done }

// selectedKernels returns an owned copy of the kernels chosen by Run/RunKernels.
func (a *App) selectedKernels() []KernelKind {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.selected)
}

// Maintenance returns the application's admission gate. It exists whether or
// not observability is configured and is carried by every runtime context.
func (a *App) Maintenance() *maintenance.Gate { return a.settings.maintenance }

// PendingTasks reports the sorted names of the active tasks: managed tasks as
// provider[ID]:name and running kernels as kernel:kind.
func (a *App) PendingTasks() []string {
	a.mu.Lock()
	runtime := a.runtime
	a.mu.Unlock()
	if runtime == nil {
		return nil
	}
	return runtime.tasks.pending()
}

// Start boots the application once. The first caller's context owns its lifetime:
// its cancellation requests shutdown, including the configured stop delay.
// Concurrent callers wait for the same startup result using their own deadline.
//
// In a command that runs under cli.CheckStart, Start boots nothing and returns an
// error: a prepared application that got this far can start, and the check ends.
// Run, RunKernels and RunCLI start through it and then shut the application down.
func (a *App) Start(ctx context.Context) error {
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "nil start context")
	}
	if check := lifecycle.StartCheckFrom(ctx); check != nil {
		if a.State() == Prepared {
			check.Reach()
		}
		return safeerror.NewFault(fault.Conflict, "a start check does not start the application")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	boot := a.state == Prepared
	switch a.state {
	case Prepared:
		a.state = Starting
		a.started = time.Now()
		// Owner cancellation is a shutdown request, not an immediate kernel
		// cancellation: the stop delay keeps serving while readiness fails.
		a.runtime = newRuntime(context.WithoutCancel(ctx), a.services, a.settings.logger, a.settings.clock, a.settings.observability, a.settings.maintenance, a)
		a.stopWatching = [2]func() bool{
			context.AfterFunc(ctx, func() { a.beginShutdown(stopRequested) }),
			context.AfterFunc(a.runtime.ctx, func() { a.beginShutdown(stopFailed) }),
		}
		if timeout := a.settings.startupTimeout; timeout > 0 {
			runtime := a.runtime
			expired := safeerror.WrapFault(fault.Timeout, "application startup exceeded its deadline", context.DeadlineExceeded)
			a.startupDeadline = time.Now().Add(timeout)
			a.startupTimeoutErr = expired
			timer := time.AfterFunc(time.Until(a.startupDeadline), func() {
				a.mu.Lock()
				starting := a.state == Starting
				a.mu.Unlock()
				if starting {
					runtime.cancel(expired)
				}
			})
			go func() { <-a.startDone; timer.Stop() }()
		}
	case Stopping, Stopped:
		a.mu.Unlock()
		return safeerror.NewFault(fault.Closed, "application is stopping or stopped")
	}
	a.mu.Unlock()
	if boot {
		go a.boot(context.WithoutCancel(ctx))
	}
	select {
	case <-a.startDone:
	case <-ctx.Done():
		// A caller often stops because the application ended. Then the result is there, and it names the reason.
		select {
		case <-a.startDone:
		default:
			return ctx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.startErr
}

func (a *App) boot(logCtx context.Context) {
	var err error = safeerror.NewFault(fault.Panicked, "provider boot exited without returning")
	defer func() { a.completeBoot(err) }()
	a.settings.logger.LogAttrs(logCtx, slog.LevelInfo, "application starting", slog.Int("providers", len(a.providers)))
	err = a.bootProviders()
}

func (a *App) bootProviders() error {
	if err := a.runtime.startObservability(); err != nil {
		return err
	}
	for _, entry := range a.providers {
		if err := context.Cause(a.runtime.ctx); err != nil {
			return err
		}
		if booter, ok := entry.provider.(Booter); ok {
			err := a.runtime.observe(a.runtime.ctx, observability.Operation{Kind: observability.Provider, Name: observationName(string(entry.id))}, func(ctx context.Context) error {
				return invoke("boot provider "+string(entry.id), func() error { return booter.Boot(ctx, &Runtime{a.runtime, entry.id}) })
			})
			if err != nil {
				if a.runtime.ctx.Err() == nil && lifecycle.CancellationOnly(err) {
					// Nothing stopped startup: the provider's own deadline or cancel failed it.
					err = safeerror.WrapFault(fault.Timeout, "provider "+string(entry.id)+" stopped waiting during startup", err)
				}
				return err
			}
		}
	}
	return context.Cause(a.runtime.ctx)
}

func (a *App) completeBoot(err error) {
	a.mu.Lock()
	elapsed, stopping := time.Since(a.started), a.state == Stopping
	expired := a.startupDeadlineErrorLocked()
	a.mu.Unlock()
	canceled := err != nil && lifecycle.CancellationOnly(err)
	// A provider that returns only the runtime's cancellation failed startup
	// with whatever canceled the runtime.
	if canceled {
		if failure := a.runtimeFailure(); failure != nil {
			err, canceled = failure, false
		}
	}
	logFailure := func(err error) {
		a.settings.logger.LogAttrs(context.Background(), slog.LevelError, "application startup failed", slog.Duration("duration", time.Since(a.started)), slog.Any("diagnostic", errordiag.Describe(err)))
	}
	// Log before releasing Start's waiters (and so the shutdown that follows
	// a failure), so the record precedes anything a caller observes next.
	if expired != nil {
		err = startupResult(expired, err, canceled)
		logFailure(err)
	} else if err != nil && !canceled {
		logFailure(err)
	} else if err == nil && !stopping {
		a.settings.logger.LogAttrs(context.Background(), slog.LevelInfo, "application ready", slog.Duration("duration", elapsed))
	}
	a.mu.Lock()
	if late := a.startupDeadlineErrorLocked(); expired == nil && late != nil {
		// The clock can pass the deadline while logging, even if the timer
		// callback has not run yet.
		a.mu.Unlock()
		err = startupResult(late, err, canceled)
		logFailure(err)
		a.mu.Lock()
	}
	if err == nil && a.state == Stopping {
		if failure := a.runtimeFailure(); failure != nil {
			a.mu.Unlock()
			err = failure
			logFailure(err)
			a.mu.Lock()
		} else {
			err = context.Canceled
		}
	}
	a.startErr = err
	a.bootErr = err
	if err == nil && a.state == Starting {
		a.state = Running
	}
	close(a.startDone)
	a.mu.Unlock()
	if err != nil {
		a.runtime.cancel(err)
		a.beginShutdown(stopFailed)
	}
}

// runtimeFailure returns the managed task, observation reporter or startup
// deadline failure that canceled the runtime. A requested stop cancels it with
// context.Canceled itself, which is not a failure.
func (a *App) runtimeFailure() error {
	if cause := context.Cause(a.runtime.ctx); cause != context.Canceled {
		return cause
	}
	return nil
}

func (a *App) startupDeadlineErrorLocked() error {
	if a.startupDeadline.IsZero() || time.Now().Before(a.startupDeadline) {
		return nil
	}
	return a.startupTimeoutErr
}

func startupResult(expired, err error, canceled bool) error {
	if canceled || err == expired {
		return expired
	}
	// Retain wrappers and sibling failures when the provider returned this
	// exact deadline cause. Other timeout faults can describe separate failures.
	if carries(err, expired) {
		return err
	}
	return safeerror.Join("operation failed", expired, err)
}

// carries reports whether err holds this exact failure value. Inspection is
// bounded and isolated because it runs application Unwrap methods; an incomplete
// walk without a match answers false.
func carries(err, failure error) bool {
	found := false
	if err != nil {
		_ = callback.Isolated("inspect startup failure cause", func() error {
			errorgraph.Walk(err, func(current error) bool {
				found = current == failure
				return !found
			})
			return nil
		})
	}
	return found
}

// Run starts providers and executes one registered runtime kernel. Completion,
// cancellation or a critical task failure initiates shutdown automatically.
// Cancelling ctx is a graceful stop: a service kernel (HTTP, worker, scheduler,
// WebSocket) that drains cooperatively and whose shutdown completes cleanly
// returns nil. A cancellation during provider boot returns the cancellation
// error. A CLI kernel is one-shot, so its interruption stays an error.
// Each failure is reported once. Run waits for shutdown up to the application
// shutdown budget, which covers the stop delay, kernel drain and every cleanup.
func (a *App) Run(ctx context.Context, kind KernelKind) error {
	return a.RunKernels(ctx, kind)
}

// RunKernels runs several service kernels in one process, for example HTTP and
// a worker, sharing one provider lifetime. The first kernel to finish, a caller
// cancellation or a critical task failure stops every kernel. The CLI kernel is
// one-shot and must run alone. Kinds must be distinct and registered.
func (a *App) RunKernels(ctx context.Context, kinds ...KernelKind) error {
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "nil run context")
	}
	if len(kinds) == 0 {
		return safeerror.NewFault(fault.Invalid, "run requires at least one kernel")
	}
	a.mu.Lock()
	definitions := make([]kernelDefinition, len(kinds))
	for i, kind := range kinds {
		definition, exists := a.kernels[kind]
		if !exists {
			a.mu.Unlock()
			return safeerror.NewFault(fault.Missing, "kernel "+string(kind)+" is not registered")
		}
		if slices.Index(kinds, kind) != i {
			a.mu.Unlock()
			return safeerror.NewFault(fault.Duplicate, "kernel "+string(kind)+" is selected more than once")
		}
		if kind == CLI && len(kinds) > 1 {
			a.mu.Unlock()
			return safeerror.NewFault(fault.Invalid, "the CLI kernel must run alone")
		}
		definitions[i] = definition
	}
	if a.runClaimed {
		a.mu.Unlock()
		return safeerror.NewFault(fault.Conflict, "application kernel has already been selected")
	}
	a.runClaimed = true
	a.selected = slices.Clone(kinds)
	a.mu.Unlock()
	return a.runKernels(ctx, kinds, definitions)
}

// RunCLI runs a one-shot command on a prepared application under the CLI
// kernel selection. It boots providers and shuts them down around the command.
func (a *App) RunCLI(ctx context.Context, command KernelFunc) error {
	if ctx == nil || command == nil {
		return safeerror.NewFault(fault.Invalid, "CLI run requires a context and command")
	}
	a.mu.Lock()
	if a.state != Prepared || a.runClaimed {
		a.mu.Unlock()
		return safeerror.NewFault(fault.Conflict, "CLI run requires a prepared application")
	}
	a.runClaimed = true
	a.selected = []KernelKind{CLI}
	a.mu.Unlock()
	return a.runKernels(ctx, []KernelKind{CLI}, []kernelDefinition{{factory: func(*Runtime) (Kernel, error) {
		return command, nil
	}}})
}

func (a *App) runKernels(ctx context.Context, kinds []KernelKind, definitions []kernelDefinition) error {
	if err := a.Start(ctx); err != nil {
		// Start reported the boot failure; shutdown reports only cleanup.
		cleanupErr := a.awaitStop(stopRequested)
		a.mu.Lock()
		failure := a.bootTaskFailure
		a.mu.Unlock()
		// Cleanup leaves out a task failure that the boot result holds. A caller
		// that stopped waiting for startup has not received that result.
		if failure != nil && !carries(err, failure) {
			cleanupErr = safeerror.Join("operation failed", failure, cleanupErr)
		}
		return safeerror.Join("operation failed", err, cleanupErr)
	}
	a.mu.Lock()
	runtime := a.runtime
	a.mu.Unlock()
	results := make(chan error, len(kinds))
	launched := 0
	var launchErr error
	for i, kind := range kinds {
		definition := definitions[i]
		// Kernel results travel to Run, which reports them exactly once. The task
		// group still cancels the shared lifetime when a kernel fails.
		err := runtime.tasks.startReported(taskName{kernel: kind}, func(lifetime context.Context) error {
			err := runtime.runKernel(lifetime, ctx, kind, definition)
			results <- err
			return err
		})
		if err != nil {
			launchErr = err
			break
		}
		launched++
	}
	reason := stopFailed
	var failures []error
	if launchErr != nil {
		failures = append(failures, launchErr)
	} else {
		select {
		case err := <-results:
			launched--
			if err != nil {
				failures = append(failures, err)
			} else if launched == 0 {
				reason = stopCompleted
			}
		case <-ctx.Done():
			reason = stopRequested
		case <-runtime.ctx.Done():
		}
	}
	stopErr := a.awaitStop(reason)
	// Kernels still running when shutdown began have exited if it completed.
collect:
	for ; launched > 0; launched-- {
		select {
		case err := <-results:
			if err != nil {
				failures = append(failures, err)
			}
		default:
			break collect
		}
	}
	return safeerror.Join("operation failed", append(failures, stopErr)...)
}

func (r *runtimeState) runKernel(lifetime, caller context.Context, kind KernelKind, definition kernelDefinition) error {
	// A CLI kernel stops as soon as its caller is interrupted. Service kernels
	// stop when the application lifetime ends, after any configured stop delay.
	parent := lifetime
	if kind == CLI {
		parent = cliKernelContext{Context: caller, values: context.WithoutCancel(lifetime)}
	}
	runCtx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	if kind == CLI {
		cancelFromLifetime := func() {
			// A caller cancellation can also trigger lifetime shutdown.
			// Let the caller parent deliver its own Err and cause in that case.
			if caller.Err() == nil {
				cancel(context.Cause(lifetime))
			}
		}
		stop := context.AfterFunc(lifetime, cancelFromLifetime)
		defer stop()
		if lifetime.Err() != nil {
			cancelFromLifetime()
		}
	}
	var kernel Kernel
	err := r.observe(runCtx, observability.Operation{Kind: observability.Kernel, Name: observationName(string(kind) + ".construct")}, func(context.Context) error {
		return callback.Isolated("construct kernel "+string(kind), func() error {
			var err error
			kernel, err = definition.factory(&Runtime{r, definition.owner})
			if err == nil && nilvalue.Is(kernel) {
				return safeerror.NewFault(fault.Invalid, "kernel factory returned nil")
			}
			return err
		})
	})
	if err == nil {
		err = r.observe(runCtx, observability.Operation{Kind: observability.Kernel, Name: observability.Name(kind)}, func(ctx context.Context) error {
			return callback.Isolated("run kernel "+string(kind), func() error {
				if plain, ok := kernel.(httplisten.ManagedKernel); ok && kind == HTTP {
					return plain(ctx, r.app.listenerShutdown())
				}
				return kernel.Run(ctx)
			})
		})
	}
	// A drained service kernel stopped gracefully. A one-shot command that was
	// interrupted did not complete, so its cancellation remains its result.
	if kind != CLI && runCtx.Err() != nil && lifecycle.CancellationOnly(err) {
		return nil
	}
	return err
}

// cliKernelContext inherits the caller's deadline and cancellation while
// retaining the application's runtime metadata.
type cliKernelContext struct {
	context.Context
	values context.Context
}

// Value looks up a key in the runtime metadata before consulting the caller.
func (c cliKernelContext) Value(key any) any {
	if value := c.values.Value(key); value != nil {
		return value
	}
	return c.Context.Value(key)
}

// awaitStop begins shutdown and waits for it to complete, at most until the
// shutdown budget and stopMargin have elapsed; then it reports a pending
// shutdown. It returns shutdown failures only (tasks, listener, cleanups);
// startup failures belong to the Start result.
func (a *App) awaitStop(reason stopReason) error {
	a.beginShutdown(reason)
	a.mu.Lock()
	deadline := a.deadline
	a.mu.Unlock()
	select {
	case <-a.done:
	default:
		wait := time.Until(deadline) + stopMargin(a.settings.shutdownTimeout)
		if deadline.IsZero() {
			wait = a.settings.shutdownTimeout
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-a.done:
		case <-timer.C:
			return safeerror.WrapFault(fault.Timeout, "application shutdown is still pending", context.DeadlineExceeded)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cleanupErr
}

// stopMargin lets cooperative cleanups observe the shared deadline and return
// before Run reports a pending shutdown.
func stopMargin(budget time.Duration) time.Duration { return min(time.Second, budget/10) }

// Shutdown requests cancellation and waits up to the caller's deadline. A
// timeout does not kill Go goroutines or close their dependencies underneath
// them. Cleanup continues, and callers can wait again on Shutdown or Done.
// The configured stop delay applies to the first request on a running app.
func (a *App) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "nil shutdown context")
	}
	a.beginShutdown(stopRequested)
	select {
	case <-a.done:
		return a.shutdownResult()
	default:
	}
	select {
	case <-a.done:
		return a.shutdownResult()
	case <-ctx.Done():
		return safeerror.WrapFault(fault.Timeout, "application shutdown is still pending", ctx.Err())
	}
}

// shutdownResult is computed once so repeated calls return the same error.
func (a *App) shutdownResult() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.shutdownErr
}

func (a *App) beginShutdown(reason stopReason) {
	a.stopOnce.Do(func() {
		a.mu.Lock()
		a.cancelStopping()
		if a.state == Prepared {
			a.state = Stopped
			a.startErr = safeerror.NewFault(fault.Closed, "application was stopped before startup")
			close(a.startDone)
			if recorder := a.settings.observability; recorder != nil {
				a.state = Stopping
				timeout := a.settings.shutdownTimeout
				a.mu.Unlock()
				go a.stopPreparedObservability(recorder, timeout)
				return
			}
			close(a.done)
			a.mu.Unlock()
			return
		}
		delay := time.Duration(0)
		if reason == stopRequested && a.state == Running {
			delay = a.settings.stopDelay
		}
		a.state = Stopping
		a.stopStarted = time.Now()
		a.deadline = a.stopStarted.Add(a.settings.shutdownTimeout)
		if a.listenerDeadlineSet != nil {
			close(a.listenerDeadlineSet)
		}
		stopWatching := a.stopWatching
		a.stopWatching = [2]func() bool{}
		a.mu.Unlock()
		for _, stop := range stopWatching {
			stop()
		}
		go a.stop(delay, reason)
	})
}

func (a *App) stop(delay time.Duration, reason stopReason) {
	runtime := a.runtime
	drained := make(chan struct{})
	drain := func() {
		a.settings.maintenance.Drain()
		runtime.cancel(context.Canceled)
		close(drained)
	}
	if delay > 0 {
		// Lame duck: readiness reports Stopping while kernels keep serving so load
		// balancers can deregister this instance before admission closes. A
		// failure during the delay stops immediately.
		go func() {
			timer := time.NewTimer(time.Until(a.stopStarted.Add(delay)))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-runtime.ctx.Done():
			}
			drain()
		}()
	} else {
		drain()
	}
	a.settings.logger.LogAttrs(context.Background(), slog.LevelInfo, "application shutdown started", slog.String("reason", string(reason)), slog.Duration("stop_delay", delay), slog.Duration("budget", a.settings.shutdownTimeout))
	<-drained
	<-a.startDone
	<-runtime.tasks.seal()
	failures := []error{runtime.tasks.err()}
	runtime.mu.Lock()
	runtime.sealed = true
	cleanups := append([]cleanup(nil), runtime.cleanups...)
	runtime.mu.Unlock()
	a.mu.Lock()
	deadline := a.deadline
	if a.listenerFailure != nil {
		failures = append(failures, a.listenerFailure)
	}
	a.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		resource := cleanups[i]
		// Cleanups share what remains of one budget that began with shutdown.
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		var err error
		if resource.observation != "" {
			err = runtime.observe(ctx, observability.Operation{Kind: observability.Resource, Name: resource.observation}, func(ctx context.Context) error { return closeResource(ctx, resource) })
		} else {
			err = closeResource(ctx, resource)
		}
		expired := ctx.Err() != nil
		hookFailed := err != nil
		if expired && !(hookFailed && carriesTimeout(err)) {
			timeout := safeerror.WrapFault(fault.Timeout, "cleanup exceeded its deadline: "+resource.name, ctx.Err())
			err = safeerror.Join("operation failed", err, timeout)
		}
		cancel()
		if err != nil {
			message := "application cleanup failed"
			if expired && !hookFailed {
				message = "application cleanup timed out"
			}
			a.settings.logger.LogAttrs(context.Background(), slog.LevelError, message, slog.String("resource", resource.name), slog.Any("diagnostic", errordiag.Describe(err)))
			failures = append(failures, err)
		}
	}
	result := shutdownBudgetResult(deadline, safeerror.Join("operation failed", failures...))
	a.mu.Lock()
	bootErr := a.bootErr
	elapsed := time.Since(a.stopStarted)
	a.mu.Unlock()
	// Log before releasing waiters: a process that exits as soon as Run or
	// Shutdown returns must not lose its final lifecycle record.
	if result != nil {
		a.settings.logger.LogAttrs(context.Background(), slog.LevelError, "application stopped with failures", slog.Duration("duration", elapsed), slog.Any("diagnostic", errordiag.Describe(result)))
	} else {
		a.settings.logger.LogAttrs(context.Background(), slog.LevelInfo, "application stopped", slog.Duration("duration", elapsed))
	}
	// A task failure that the boot result holds is reported there, not a second
	// time by the cleanup result.
	var bootTaskFailure error
	if cause := context.Cause(runtime.ctx); carries(bootErr, cause) {
		if others, recorded := runtime.tasks.without(cause); recorded {
			bootTaskFailure, failures[0] = cause, others
			result = safeerror.Join("operation failed", failures...)
		}
	}
	result = shutdownBudgetResult(deadline, result)
	// Shutdown also reports a boot failure; Run reported it through Start.
	// Inspect callback errors outside the application mutex.
	shutdownErr := result
	if bootErr != nil && (bootTaskFailure != nil || !lifecycle.CancellationOnly(bootErr)) {
		shutdownErr = safeerror.Join("operation failed", bootErr, result)
	}
	a.mu.Lock()
	a.bootTaskFailure = bootTaskFailure
	a.cleanupErr = result
	a.shutdownErr = shutdownErr
	a.state = Stopped
	close(a.done)
	a.mu.Unlock()
}

func shutdownBudgetResult(deadline time.Time, err error) error {
	if time.Now().Before(deadline) || carriesTimeout(err) {
		return err
	}
	return safeerror.Join("operation failed", err, safeerror.WrapFault(fault.Timeout, "application shutdown exceeded its deadline", context.DeadlineExceeded))
}

// carriesTimeout reports whether a cleanup's own error already is a framework
// timeout. Inspection is bounded and never runs application Is methods; an
// incomplete walk without a match answers false so the budget's timeout is added.
func carriesTimeout(err error) bool {
	found := false
	errorgraph.Walk(err, func(current error) bool {
		if failure, ok := current.(*fault.Error); ok && failure.Code() == fault.Timeout {
			found = true
			return false
		}
		return true
	})
	return found
}

// Isolate cleanup Goexit as well as panic. The coordinator still waits for the
// callback to finish, so it never closes an earlier dependency prematurely.
func closeResource(ctx context.Context, resource cleanup) error {
	return callback.Isolated("close resource "+resource.name, func() error { return resource.close(ctx) })
}

// listenerShutdown is claimed by the single selected HTTP kernel. Its failure
// stays with the memoized stop result even when Run returns a pending timeout.
func (a *App) listenerShutdown() *httplisten.Shutdown {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listenerDeadlineSet = make(chan struct{})
	if !a.deadline.IsZero() {
		close(a.listenerDeadlineSet)
	}
	return &httplisten.Shutdown{DeadlineSet: a.listenerDeadlineSet, Deadline: func() time.Time {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.deadline
	}, PublishFailure: func(err error) {
		a.mu.Lock()
		if a.listenerFailure != nil {
			a.mu.Unlock()
			return
		}
		a.listenerFailure = err
		runtime := a.runtime
		a.mu.Unlock()
		a.beginShutdown(stopFailed)
		a.settings.maintenance.Drain()
		runtime.cancel(context.Canceled)
	}}
}
