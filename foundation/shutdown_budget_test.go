package foundation_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buffer.String() }

func kernelModule(kind foundation.KernelKind, run func(context.Context) error) foundation.Module {
	return foundation.Module{Name: foundation.ProviderID("kernel-" + string(kind)), OnRegister: func(r *foundation.Registrar) error {
		return r.Kernel(kind, func(*foundation.Runtime) (foundation.Kernel, error) { return foundation.KernelFunc(run), nil })
	}}
}

func TestGracefulServiceStopReturnsNilAndCommandInterruptionDoesNot(t *testing.T) {
	for _, test := range []struct {
		kind        foundation.KernelKind
		interrupted bool
	}{{foundation.HTTP, false}, {foundation.Worker, false}, {foundation.CLI, true}} {
		t.Run(string(test.kind), func(t *testing.T) {
			entered := make(chan struct{})
			app := build(t, kernelModule(test.kind, func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- app.Run(ctx, test.kind) }()
			await(t, entered)
			cancel()
			err := await(t, result)
			if test.interrupted != errors.Is(err, context.Canceled) || !test.interrupted && err != nil {
				t.Fatalf("graceful stop classification: %v", err)
			}
			if app.State() != foundation.Stopped {
				t.Fatal("run returned before shutdown completed")
			}
		})
	}
}

func TestRunCLIPreservesCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := build(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := app.RunCLI(ctx, func(command context.Context) error {
			<-command.Done()
			if maintenance.FromContext(command) != app.Maintenance() {
				return errors.New("CLI context lost application maintenance metadata")
			}
			return command.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || cli.Status(err) != cli.TimedOut {
			t.Fatalf("CLI lost the caller's deadline: %v (exit %d)", err, cli.Status(err))
		}
	})
}

func TestKernelFailureIsReportedOnce(t *testing.T) {
	assertOnce := func(err, cause error) {
		t.Helper()
		count := 0
		complete := errorgraph.Walk(err, func(current error) bool {
			if current == cause {
				count++
			}
			return true
		})
		if !complete || count != 1 {
			t.Fatalf("failure must be retained exactly once: %v", err)
		}
		if strings.Contains(err.Error(), cause.Error()) {
			t.Fatal("application failure text escaped redaction")
		}
	}
	failure := errors.New("kernel exploded")
	app := build(t, kernelModule(foundation.CLI, func(context.Context) error { return failure }))
	err := app.Run(t.Context(), foundation.CLI)
	assertOnce(err, failure)
	bootFailure := errors.New("boot exploded")
	app = build(t, kernelModule(foundation.HTTP, func(context.Context) error { return nil }), foundation.Module{Name: "broken", OnBoot: func(context.Context, *foundation.Runtime) error { return bootFailure }})
	err = app.Run(t.Context(), foundation.HTTP)
	assertOnce(err, bootFailure)
}

func TestStopDelayKeepsKernelsServingWhileStopping(t *testing.T) {
	entered := make(chan struct{})
	var kernelStopped atomic.Int64
	app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(2*time.Second), foundation.WithStopDelay(150*time.Millisecond)).Register(kernelModule(foundation.HTTP, func(ctx context.Context) error {
		if maintenance.FromContext(ctx) == nil {
			return errors.New("kernel context lost the maintenance gate")
		}
		close(entered)
		<-ctx.Done()
		kernelStopped.Store(time.Now().UnixNano())
		return ctx.Err()
	})).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- app.Run(ctx, foundation.HTTP) }()
	await(t, entered)
	requested := time.Now()
	cancel()
	time.Sleep(50 * time.Millisecond)
	if app.State() != foundation.Stopping || kernelStopped.Load() != 0 || app.Maintenance().Mode() != maintenance.Serving {
		t.Fatal("stop delay must report stopping while the kernel keeps serving", app.State(), app.Maintenance().Mode())
	}
	if err := await(t, result); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Duration(kernelStopped.Load() - requested.UnixNano()); elapsed < 140*time.Millisecond {
		t.Fatal("kernel stopped before the configured delay", elapsed)
	}
	if app.Maintenance().Mode() != maintenance.Draining {
		t.Fatal("admission was not closed after the delay")
	}
}

func TestShutdownBudgetCoversKernelDrainAndCleanup(t *testing.T) {
	budget := 400 * time.Millisecond
	var remaining atomic.Int64
	entered := make(chan struct{})
	app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(budget)).Register(
		kernelModule(foundation.HTTP, func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			time.Sleep(150 * time.Millisecond)
			return ctx.Err()
		}),
		foundation.Module{Name: "resource", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
			return r.OnShutdown("pool", func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					return errors.New("cleanup has no deadline")
				}
				remaining.Store(int64(time.Until(deadline)))
				return nil
			})
		}},
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.Run(ctx, foundation.HTTP) }()
	await(t, entered)
	cancel()
	if err := await(t, result); err != nil {
		t.Fatalf("drain within budget must not report a pending shutdown: %v", err)
	}
	if left := time.Duration(remaining.Load()); left <= 0 || left > budget-100*time.Millisecond {
		t.Fatal("cleanup did not share the remaining shutdown budget", left)
	}
}

func TestStartupTimeoutFailsBoot(t *testing.T) {
	for name, result := range map[string]func(context.Context) error{
		"cause": context.Cause,
		// Ordinary providers return ctx.Err(); the deadline is still reported
		// as a startup failure, not as an interrupt (CLI exit 130).
		"ctx.Err": func(ctx context.Context) error { return ctx.Err() },
		"wrapped": func(ctx context.Context) error { return fault.Wrap(fault.Internal, "provider canceled", ctx.Err()) },
	} {
		t.Run(name, func(t *testing.T) {
			var output lockedBuffer
			app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.NewJSONHandler(&output, nil))), foundation.WithShutdownTimeout(time.Second), foundation.WithStartupTimeout(30*time.Millisecond)).Register(foundation.Module{Name: "slow", OnBoot: func(ctx context.Context, _ *foundation.Runtime) error {
				<-ctx.Done()
				return result(ctx)
			}}).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = app.Start(t.Context())
			if !errors.Is(err, fault.Timeout) || cli.Status(err) != cli.TimedOut {
				t.Fatal("startup deadline not reported as a failure", err, cli.Status(err))
			}
			if name != "wrapped" && errors.Is(err, context.Canceled) {
				t.Fatal("startup deadline retained a bare cancellation", err)
			}
			if err := stop(t, app); !errors.Is(err, fault.Timeout) {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "application startup failed") {
				t.Fatal("startup deadline was not logged as a failure", output.String())
			}
		})
	}
}

// holdReadyHandler blocks the "application ready" record, the point after every
// provider has returned and before boot completion classifies its result.
type holdReadyHandler struct {
	slog.Handler
	entered chan struct{}
	release chan struct{}
}

func (h holdReadyHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "application ready" {
		close(h.entered)
		<-h.release
	}
	return h.Handler.Handle(ctx, record)
}

// A startup deadline that expires while the ready record is held is still a
// startup timeout, not an interrupt, for both Start and Shutdown.
func TestStartupTimeoutDuringReadyRecordStaysATimeout(t *testing.T) {
	var output lockedBuffer
	handler := holdReadyHandler{Handler: slog.NewJSONHandler(&output, nil), entered: make(chan struct{}), release: make(chan struct{})}
	app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(handler)), foundation.WithShutdownTimeout(time.Second), foundation.WithStartupTimeout(30*time.Millisecond)).Register(foundation.Module{Name: "fast", OnBoot: func(context.Context, *foundation.Runtime) error { return nil }}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { started <- app.Start(t.Context()) }()
	await(t, handler.entered)
	for deadline := time.Now().Add(2 * time.Second); app.State() != foundation.Stopping; {
		if time.Now().After(deadline) {
			close(handler.release)
			t.Fatal("startup deadline never stopped the application")
		}
		time.Sleep(time.Millisecond)
	}
	close(handler.release)
	startErr := await(t, started)
	if !errors.Is(startErr, fault.Timeout) || errors.Is(startErr, context.Canceled) || cli.Status(startErr) == cli.Interrupted {
		t.Errorf("Start lost the startup timeout: %v", startErr)
	}
	if err := stop(t, app); !errors.Is(err, fault.Timeout) {
		t.Errorf("Shutdown lost the startup timeout: %v", err)
	}
	if !strings.Contains(output.String(), "application startup failed") {
		t.Error("startup deadline was not logged as a failure")
	}
}

func TestMaintenanceGateAlwaysExistsAndMustMatchRecorder(t *testing.T) {
	app := build(t, kernelModule(foundation.Worker, func(ctx context.Context) error {
		if maintenance.FromContext(ctx) == nil {
			return errors.New("missing gate")
		}
		return nil
	}))
	if app.Maintenance() == nil {
		t.Fatal("gate requires observability")
	}
	if err := app.Run(t.Context(), foundation.Worker); err != nil {
		t.Fatal(err)
	}
	if app.Maintenance().Mode() != maintenance.Draining {
		t.Fatal("shutdown did not drain the application gate")
	}
	recorder, err := observability.New(observability.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foundation.NewBuilder(foundation.WithObservability(recorder), foundation.WithMaintenance(&maintenance.Gate{})).Build(t.Context()); !errors.Is(err, fault.Invalid) {
		t.Fatal("divergent gates accepted", err)
	}
	if _, err := foundation.NewBuilder(foundation.WithShutdownTimeout(time.Second), foundation.WithStopDelay(time.Second)).Build(t.Context()); !errors.Is(err, fault.Invalid) {
		t.Fatal("stop delay must be inside the shutdown budget", err)
	}
}

func TestRunKernelsSharesOneLifetime(t *testing.T) {
	var running atomic.Int32
	entered := make(chan struct{}, 2)
	serve := func(ctx context.Context) error {
		running.Add(1)
		entered <- struct{}{}
		<-ctx.Done()
		running.Add(-1)
		return ctx.Err()
	}
	app := build(t, kernelModule(foundation.HTTP, serve), kernelModule(foundation.Worker, serve), kernelModule(foundation.CLI, func(context.Context) error { return nil }))
	if err := app.RunKernels(t.Context(), foundation.HTTP, foundation.HTTP); !errors.Is(err, fault.Duplicate) {
		t.Fatal(err)
	}
	if err := app.RunKernels(t.Context(), foundation.HTTP, foundation.CLI); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.RunKernels(ctx, foundation.HTTP, foundation.Worker) }()
	await(t, entered)
	await(t, entered)
	cancel()
	if err := await(t, result); err != nil || running.Load() != 0 {
		t.Fatal("kernels did not stop together", err, running.Load())
	}
}

func TestLifecycleEventsAreLoggedWithoutErrorText(t *testing.T) {
	var output lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	app, err := foundation.NewBuilder(foundation.WithLogger(logger), foundation.WithShutdownTimeout(time.Second)).Register(foundation.Module{Name: "resource", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
		return r.OnShutdown("pool", func(context.Context) error { return errors.New("password=hunter2") })
	}}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = stop(t, app)
	text := output.String()
	for _, event := range []string{"application starting", "application ready", "application shutdown started", "application cleanup failed", "application stopped with failures", `"resource":"provider[resource]:pool"`} {
		if !strings.Contains(text, event) {
			t.Fatalf("missing lifecycle event %q in %s", event, text)
		}
	}
	if strings.Contains(text, "hunter2") {
		t.Fatal("lifecycle logs formatted an arbitrary error")
	}
}

func TestKernelCompletionShutdownReason(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name := "completed"
		if failed {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			var output lockedBuffer
			cause := errors.New("command failed")
			app, err := foundation.NewBuilder(
				foundation.WithLogger(slog.New(slog.NewJSONHandler(&output, nil))),
				foundation.WithStopDelay(time.Second),
				foundation.WithShutdownTimeout(2*time.Second),
			).Register(kernelModule(foundation.CLI, func(context.Context) error {
				if failed {
					return cause
				}
				return nil
			})).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = app.Run(t.Context(), foundation.CLI)
			if failed && !errors.Is(err, cause) || !failed && err != nil {
				t.Fatalf("command result changed: %v", err)
			}
			if app.State() != foundation.Stopped {
				t.Fatal("shutdown did not finish")
			}
			for _, line := range strings.Split(output.String(), "\n") {
				if strings.Contains(line, `"msg":"application shutdown started"`) {
					if !strings.Contains(line, `"reason":"`+name+`"`) || !strings.Contains(line, `"stop_delay":0`) {
						t.Fatalf("incorrect shutdown label or delay: %s", line)
					}
					return
				}
			}
			t.Fatal("missing shutdown log")
		})
	}
}

func TestSuccessfulKernelDoesNotHideAnotherKernelFailure(t *testing.T) {
	var output lockedBuffer
	cause := errors.New("HTTP kernel failed")
	entered := make(chan struct{})
	app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.NewJSONHandler(&output, nil)))).Register(
		kernelModule(foundation.Worker, func(context.Context) error { <-entered; return nil }),
		kernelModule(foundation.HTTP, func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			return cause
		}),
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.RunKernels(t.Context(), foundation.Worker, foundation.HTTP); !errors.Is(err, cause) {
		t.Fatalf("lost kernel failure: %v", err)
	}
	for _, line := range strings.Split(output.String(), "\n") {
		if strings.Contains(line, `"msg":"application shutdown started"`) {
			if !strings.Contains(line, `"reason":"failure"`) {
				t.Fatalf("successful first kernel hid failure: %s", line)
			}
			return
		}
	}
	t.Fatal("missing shutdown log")
}

// timeoutLeaves counts the context deadline leaves in an error graph; the
// framework's startup timeout wraps exactly one.
func timeoutLeaves(err error) int {
	count := 0
	errorgraph.WalkWithLeaf(err, func(current error, leaf bool, _ int) bool {
		if leaf && current == context.DeadlineExceeded {
			count++
		}
		return true
	})
	return count
}

// foundation.md: "Each failure is reported exactly once."
func TestStartupTimeoutAppearsOnceWhenProviderReturnsCause(t *testing.T) {
	app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(time.Second), foundation.WithStartupTimeout(30*time.Millisecond)).Register(foundation.Module{Name: "slow", OnBoot: func(ctx context.Context, _ *foundation.Runtime) error {
		<-ctx.Done()
		return context.Cause(ctx)
	}}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	startErr := app.Start(t.Context())
	if !errors.Is(startErr, fault.Timeout) {
		t.Fatal("startup deadline not reported", startErr)
	}
	if n := timeoutLeaves(startErr); n != 1 {
		t.Errorf("startup timeout appears %d times in the returned graph: %v", n, startErr)
	}
	_ = stop(t, app)
}

// gateHandler blocks the record with the given message until released.
type gateHandler struct {
	slog.Handler
	message string
	entered chan struct{}
	release chan struct{}
	once    *sync.Once
}

func newGateHandler(message string) gateHandler {
	return gateHandler{Handler: slog.NewJSONHandler(&lockedBuffer{}, nil), message: message, entered: make(chan struct{}), release: make(chan struct{}), once: new(sync.Once)}
}

func (h gateHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.message {
		first := false
		h.once.Do(func() { first = true })
		if first {
			close(h.entered)
			<-h.release
		}
	}
	return h.Handler.Handle(ctx, record)
}

// foundation.md: "Concurrent callers wait for that startup using their own
// deadlines" and `app.Shutdown(ctx)` "bounds the caller's wait".
func TestLifecycleLogHandlerCannotDefeatCallerDeadlines(t *testing.T) {
	t.Run("start can return while logging blocks", func(t *testing.T) {
		handler := newGateHandler("application starting")
		t.Cleanup(func() { close(handler.release) })
		app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(handler)), foundation.WithShutdownTimeout(time.Second)).Register(foundation.Module{Name: "fast", OnBoot: func(context.Context, *foundation.Runtime) error { return nil }}).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan error, 1)
		go func() { started <- app.Start(ctx) }()
		await(t, handler.entered)
		cancel()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Error("Start did not return at its caller's cancellation while the starting record was held")
		}
		state := make(chan foundation.State, 1)
		go func() { state <- app.State() }()
		select {
		case <-state:
		case <-time.After(2 * time.Second):
			t.Error("State blocked behind the held starting record")
		}
	})
	t.Run("shutdown cancels runtime and can return while logging blocks", func(t *testing.T) {
		handler := newGateHandler("application shutdown started")
		t.Cleanup(func() { close(handler.release) })
		running, runtimeCanceled := make(chan struct{}), make(chan struct{})
		task := foundation.Module{Name: "worker", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
			return r.Go("wait-for-shutdown", func(ctx context.Context) error {
				close(running)
				<-ctx.Done()
				close(runtimeCanceled)
				return ctx.Err()
			})
		}}
		app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(handler)), foundation.WithShutdownTimeout(time.Second)).Register(task).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		await(t, running)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- app.Shutdown(ctx) }()
		await(t, handler.entered)
		await(t, runtimeCanceled)
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, fault.Timeout) {
				t.Errorf("Shutdown returned %v, want its caller's timeout", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Shutdown did not return at its caller's deadline while the shutdown record was held")
		}
	})
}

// occurrences counts how often this exact failure value appears in a result.
func occurrences(t *testing.T, err, failure error) int {
	t.Helper()
	count := 0
	if !errorgraph.Walk(err, func(current error) bool {
		if current == failure {
			count++
		}
		return true
	}) {
		t.Fatal("error graph exceeds its inspection bounds")
	}
	return count
}

// A provider that returns only the cancellation caused by a failed task did not
// see an interrupt: startup reports, logs and exits with the task's failure.
func TestTaskFailureThatCancelsBootIsTheStartupFailure(t *testing.T) {
	failure := errors.New("task exploded")
	for name, test := range map[string]struct {
		run    func(context.Context) error
		target error
		status cli.ExitCode
	}{
		"error": {func(context.Context) error { return failure }, failure, cli.Failure},
		"own deadline": {func(ctx context.Context) error {
			own, cancel := context.WithTimeout(ctx, 0)
			defer cancel()
			<-own.Done()
			return own.Err()
		}, context.DeadlineExceeded, cli.TimedOut},
	} {
		t.Run(name, func(t *testing.T) {
			assembled := func(output *lockedBuffer) *foundation.App {
				booting := make(chan struct{})
				app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.NewJSONHandler(output, nil))), foundation.WithShutdownTimeout(time.Second)).Register(
					kernelModule(foundation.HTTP, func(context.Context) error { return nil }),
					foundation.Module{Name: "a", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
						return r.Go("x", func(ctx context.Context) error { <-booting; return test.run(ctx) })
					}},
					foundation.Module{Name: "b", Requires: []foundation.ProviderID{"a"}, OnBoot: func(ctx context.Context, _ *foundation.Runtime) error {
						close(booting)
						<-ctx.Done()
						return ctx.Err()
					}},
				).Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return app
			}
			var output lockedBuffer
			app := assembled(&output)
			startErr := app.Start(t.Context())
			if !errors.Is(startErr, test.target) || errors.Is(startErr, context.Canceled) || cli.Status(startErr) != test.status {
				t.Errorf("Start lost the task failure: %v (exit %d)", startErr, cli.Status(startErr))
			}
			if !strings.Contains(output.String(), "application startup failed") {
				t.Error("task failure during boot was not logged as a startup failure")
			}
			if err := stop(t, app); !errors.Is(err, test.target) || errors.Is(err, context.Canceled) {
				t.Errorf("Shutdown lost the task failure: %v", err)
			}
			err := assembled(new(lockedBuffer)).Run(t.Context(), foundation.HTTP)
			if !errors.Is(err, test.target) || cli.Status(err) != test.status {
				t.Errorf("Run lost the task failure: %v (exit %d)", err, cli.Status(err))
			}
		})
	}
}

// A provider that gives up on its own deadline failed startup, although nothing
// interrupted it, so the failure is logged and names the provider.
func TestProviderOwnDeadlineIsAStartupFailure(t *testing.T) {
	var output lockedBuffer
	app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.NewJSONHandler(&output, nil))), foundation.WithShutdownTimeout(time.Second)).Register(
		foundation.Module{Name: "search", OnBoot: func(ctx context.Context, _ *foundation.Runtime) error {
			own, cancel := context.WithTimeout(ctx, 0)
			defer cancel()
			<-own.Done()
			return own.Err()
		}},
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = app.Start(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, fault.Timeout) || !strings.Contains(err.Error(), "search") {
		t.Fatal("startup failure does not name its provider", err)
	}
	if !strings.Contains(output.String(), "application startup failed") {
		t.Fatal("a provider's own deadline was not logged as a startup failure")
	}
	if err := stop(t, app); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("Shutdown lost the startup failure", err)
	}
}

// A task that fails after the last provider returned, before startup completes,
// is still the startup failure.
func TestTaskFailureDuringReadyRecordIsTheStartupFailure(t *testing.T) {
	failure := errors.New("task exploded")
	fail := make(chan struct{})
	handler := holdReadyHandler{Handler: slog.NewJSONHandler(&lockedBuffer{}, nil), entered: make(chan struct{}), release: make(chan struct{})}
	app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(handler)), foundation.WithShutdownTimeout(time.Second)).Register(foundation.Module{Name: "a", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
		return r.Go("x", func(context.Context) error { <-fail; return failure })
	}}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { started <- app.Start(t.Context()) }()
	await(t, handler.entered)
	close(fail)
	for deadline := time.Now().Add(2 * time.Second); app.State() != foundation.Stopping; {
		if time.Now().After(deadline) {
			close(handler.release)
			t.Fatal("task failure never stopped the application")
		}
		time.Sleep(time.Millisecond)
	}
	close(handler.release)
	startErr := await(t, started)
	if !errors.Is(startErr, failure) || errors.Is(startErr, context.Canceled) {
		t.Errorf("Start lost the task failure: %v", startErr)
	}
	if n := occurrences(t, stop(t, app), startErr); n != 1 {
		t.Errorf("Shutdown reported the task failure %d times", n)
	}
}

// foundation.md: "Each failure is reported exactly once."
func TestTaskFailureDuringBootIsReportedOnce(t *testing.T) {
	for name, result := range map[string]func(context.Context) error{
		"provider returns nil":   func(context.Context) error { return nil },
		"provider returns cause": context.Cause,
	} {
		t.Run(name, func(t *testing.T) {
			failure := errors.New("task exploded")
			assembled := func() *foundation.App {
				return build(t, kernelModule(foundation.HTTP, func(context.Context) error { return nil }), foundation.Module{Name: "a", OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
					if err := r.Go("x", func(context.Context) error { return failure }); err != nil {
						return err
					}
					<-ctx.Done()
					return result(ctx)
				}})
			}
			if err := assembled().Run(t.Context(), foundation.HTTP); occurrences(t, err, failure) != 1 {
				t.Errorf("Run reported the task failure %d times: %v", occurrences(t, err, failure), err)
			}
			app := assembled()
			if err := app.Start(t.Context()); occurrences(t, err, failure) != 1 {
				t.Errorf("Start reported the task failure %d times: %v", occurrences(t, err, failure), err)
			}
			if err := stop(t, app); occurrences(t, err, failure) != 1 {
				t.Errorf("Shutdown reported the task failure %d times: %v", occurrences(t, err, failure), err)
			}
		})
	}
}

// A caller that stops waiting for startup never receives the boot result, so
// Run still reports the task failure that the boot result holds.
func TestInterruptedRunStillReportsTheBootTaskFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("task exploded")
		release := make(chan struct{})
		app := build(t, kernelModule(foundation.HTTP, func(context.Context) error { return nil }), foundation.Module{Name: "a", OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
			if err := r.Go("x", func(context.Context) error { return failure }); err != nil {
				return err
			}
			<-ctx.Done()
			<-release
			return nil
		}})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- app.Run(ctx, foundation.HTTP) }()
		synctest.Wait() // Boot is held after its task failed.
		cancel()
		synctest.Wait() // Run has stopped waiting for startup.
		close(release)
		if err := <-result; !errors.Is(err, context.Canceled) || occurrences(t, err, failure) != 1 {
			t.Errorf("interrupted Run lost the task failure: %v", err)
		}
	})
}
