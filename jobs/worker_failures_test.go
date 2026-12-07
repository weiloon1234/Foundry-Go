package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

func runWorker(t *testing.T, f workerFixture) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f.worker.Run(context.Background()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := f.worker.Stop(ctx); err != nil {
			t.Error(err)
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("worker did not return")
		}
	})
	return done
}
func TestWorkerIsolatesPanicAndGoexit(t *testing.T) {
	for _, kind := range []string{"panic", "goexit"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				policy := jobs.DefaultPolicy("default")
				policy.Attempts = 1
				f := newWorkerFixture(t, policy, func(context.Context, payload) error {
					if kind == "panic" {
						panic("private payload")
					}
					runtime.Goexit()
					return nil
				})
				id := f.enqueue(t)
				runWorker(t, f)
				record := waitRecord(t, f, id, jobs.Failed)
				if record.Attempts != 1 || record.History[len(record.History)-1].Reason != jobs.HandlerPanicked {
					t.Fatal(record)
				}
			})
		})
	}
}
func TestWorkerCancellationWaitsForHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		cancelled := make(chan struct{})
		release := make(chan struct{})
		defer close(release)
		f := newWorkerFixture(t, jobs.DefaultPolicy("default"), func(ctx context.Context, _ payload) error {
			close(entered)
			<-ctx.Done()
			close(cancelled)
			<-release
			return nil
		})
		id := f.enqueue(t)
		runWorker(t, f)
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("not started")
		}
		if ok, err := f.definition.Cancel(t.Context(), f.dispatcher, id, ""); err != nil || !ok {
			t.Fatal(ok, err)
		}
		select {
		case <-cancelled:
		case <-time.After(3 * time.Second):
			t.Fatal("not cancelled")
		}
		record := waitRecord(t, f, id, jobs.Running)
		if !record.CancellationRequested || f.worker.Active() != 1 {
			t.Fatal("handler ownership abandoned")
		}
		release <- struct{}{}
		waitRecord(t, f, id, jobs.Cancelled)
	})
}
func TestWorkerSelfShutdownAndSavedContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f workerFixture
		contextResult := make(chan context.Context, 1)
		f = newWorkerFixture(t, jobs.DefaultPolicy("default"), func(ctx context.Context, _ payload) error {
			if err := f.worker.Stop(ctx); !errors.Is(err, fault.Cycle) {
				return errors.New("self shutdown was not rejected")
			}
			if _, ok := f.definition.CurrentID(ctx); !ok {
				return errors.New("typed execution identity missing")
			}
			contextResult <- ctx
			return nil
		})
		id := f.enqueue(t)
		runWorker(t, f)
		waitRecord(t, f, id, jobs.Succeeded)
		ctx := <-contextResult
		if _, ok := jobs.Current(ctx); ok {
			t.Fatal("saved context retained active execution")
		}
	})
}
func TestAdmissionDenialsDoNotConsumeAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var admissions atomic.Int32
		policy := jobs.DefaultPolicy("default")
		policy.Attempts = 1
		f := newWorkerFixture(t, policy, func(context.Context, payload) error { return nil }, jobs.HandlerOptions[payload]{Admission: func(context.Context, payload) (time.Duration, error) {
			if admissions.Add(1) < 3 {
				return time.Millisecond, nil
			}
			return 0, nil
		}})
		id := f.enqueue(t)
		runWorker(t, f)
		record := waitRecord(t, f, id, jobs.Succeeded)
		if record.Attempts != 1 || admissions.Load() != 3 {
			t.Fatalf("attempts=%d admissions=%d", record.Attempts, admissions.Load())
		}
	})
}
func TestSkipPredicateCompletesWithoutMiddlewareOrHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var handled, before atomic.Int32
		f := newWorkerFixture(t, jobs.DefaultPolicy("default"), func(context.Context, payload) error { handled.Add(1); return nil }, jobs.HandlerOptions[payload]{
			Middleware: []jobs.Middleware[payload]{{Before: func(context.Context, payload) error { before.Add(1); return nil }}},
			Skip:       func(_ context.Context, p payload) (bool, error) { return p.Labels["obsolete"] == "yes", nil },
		})
		skipped, err := f.definition.Dispatch(t.Context(), f.dispatcher, payload{Labels: map[string]string{"obsolete": "yes"}}, jobs.Options[payload]{})
		if err != nil {
			t.Fatal(err)
		}
		kept, err := f.definition.Dispatch(t.Context(), f.dispatcher, payload{Labels: map[string]string{}}, jobs.Options[payload]{})
		if err != nil {
			t.Fatal(err)
		}
		runWorker(t, f)
		waitRecord(t, f, skipped.ID, jobs.Succeeded)
		waitRecord(t, f, kept.ID, jobs.Succeeded)
		if handled.Load() != 1 || before.Load() != 1 {
			t.Fatal("skipped job ran middleware or handler", handled.Load(), before.Load())
		}
		if _, err := f.definition.DeclareWith(nil, jobs.HandlerOptions[payload]{Skip: func(context.Context, payload) (bool, error) { return true, nil }}); err == nil {
			t.Fatal("producer-only declaration accepted a skip predicate")
		}
	})
}
func TestAdmissionTimeoutConsumesRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := jobs.DefaultPolicy("default")
		policy.Attempts = 1
		policy.Timeout = 5 * time.Millisecond
		f := newWorkerFixture(t, policy, func(context.Context, payload) error { t.Error("timed-out admission executed handler"); return nil }, jobs.HandlerOptions[payload]{Admission: func(ctx context.Context, _ payload) (time.Duration, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		}})
		id := f.enqueue(t)
		runWorker(t, f)
		record := waitRecord(t, f, id, jobs.Failed)
		if record.Attempts != 1 || record.History[len(record.History)-1].Reason != jobs.TimedOut {
			t.Fatal(record)
		}
	})
}
func TestMiddlewareUnwindsFailuresAndIsolatesCallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := make(chan string, 10)
		hook := func(label string, fail bool) jobs.Handler[payload] {
			return func(context.Context, payload) error {
				calls <- label
				if fail {
					panic("private")
				}
				return nil
			}
		}
		policy := jobs.DefaultPolicy("default")
		policy.Attempts = 1
		f := newWorkerFixture(t, policy, hook("handler", false), jobs.HandlerOptions[payload]{Middleware: []jobs.Middleware[payload]{
			{Before: hook("before-a", false), After: hook("after-a", false), Failed: func(context.Context, payload, error) error { calls <- "failed-a"; return nil }},
			{Before: hook("before-b", false), After: hook("after-b", true), Failed: func(context.Context, payload, error) error { calls <- "failed-b"; return nil }},
		}})
		id := f.enqueue(t)
		runWorker(t, f)
		waitRecord(t, f, id, jobs.Failed)
		close(calls)
		var actual []string
		for v := range calls {
			actual = append(actual, v)
		}
		if !slices.Equal(actual, []string{"before-a", "before-b", "handler", "after-b", "after-a", "failed-b", "failed-a"}) {
			t.Fatal(actual)
		}
	})
}

// An unknown name/version is transient by default (another replica may know it
// during a rolling deploy): it consumes attempts with the envelope's backoff
// before failing as unregistered. RetryUnregistered=false fails it at once.
// Invalid payloads always fail without retry.
func TestWorkerRejectsUnknownVersionsAndInvalidPayloads(t *testing.T) {
	for _, kind := range []string{"unknown-version", "unknown-version-terminal", "invalid-payload"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				policy := jobs.DefaultPolicy("default")
				policy.Attempts, policy.Backoff, policy.Jitter = 2, []time.Duration{time.Millisecond}, 0
				f := newWorkerFixture(t, policy, func(context.Context, payload) error { t.Error("invalid delivery invoked handler"); return nil })
				if kind == "unknown-version-terminal" {
					declaration, err := f.definition.Declare(func(context.Context, payload) error { return nil })
					if err != nil {
						t.Fatal(err)
					}
					registry, err := jobs.NewRegistry(declaration)
					if err != nil {
						t.Fatal(err)
					}
					config := jobs.DefaultWorkerConfig(f.key.Namespace(), f.key.Queue())
					config.Concurrency, config.PollInterval, config.RetryUnregistered = 1, time.Millisecond, false
					if f.worker, err = jobs.NewWorker(f.backend, registry, config); err != nil {
						t.Fatal(err)
					}
				}
				pending, err := f.definition.Capture(t.Context(), payload{Labels: map[string]string{}}, jobs.Options[payload]{})
				if err != nil {
					t.Fatal(err)
				}
				data, err := pending.Envelope().MarshalJSON()
				if err != nil {
					t.Fatal(err)
				}
				var wire map[string]json.RawMessage
				if err := json.Unmarshal(data, &wire); err != nil {
					t.Fatal(err)
				}
				reason, attempts := jobs.Unregistered, uint32(2)
				if kind == "unknown-version-terminal" {
					attempts = 0
				}
				if kind != "invalid-payload" {
					wire["version"] = json.RawMessage("2")
				} else {
					attempts = 0
					wire["payload"] = json.RawMessage(`{"unexpected":true}`)
					reason = jobs.PayloadInvalid
				}
				data, err = json.Marshal(wire)
				if err != nil {
					t.Fatal(err)
				}
				envelope, err := jobs.DecodeEnvelope(data)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.backend.JobEnqueue(t.Context(), f.key, envelope); err != nil {
					t.Fatal(err)
				}
				runWorker(t, f)
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					found, err := f.backend.JobInspect(t.Context(), f.key, envelope.ID())
					if err != nil {
						t.Fatal(err)
					}
					if r, ok := found.Get(); ok && r.State == jobs.Failed {
						if r.History[len(r.History)-1].Reason != reason || r.Attempts != attempts {
							t.Fatal(r.History, r.Attempts)
						}
						return
					}
					time.Sleep(time.Millisecond)
				}
				t.Fatal("poison delivery was not retained as failure")
			})
		})
	}
}

// finishBarrierBackend holds a Failed finalization until the test releases it.
type finishBarrierBackend struct {
	jobs.Backend
	submitting chan struct{}
	release    chan struct{}
}

func (b finishBarrierBackend) JobFinish(ctx context.Context, key jobs.Key, owner jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	if result.State == jobs.Failed {
		close(b.submitting)
		<-b.release
	}
	return b.Backend.JobFinish(ctx, key, owner, result)
}

type recordingSink struct{ recorded atomic.Int32 }

func (s *recordingSink) RecordFailure(context.Context, jobs.FailedJob) error {
	s.recorded.Add(1)
	return nil
}

// FailureSink: "Recording is at most once per confirmed failure" (jobs/failure_sink.go).
// A cancellation that wins the race against the worker's Failed finalization
// leaves the queue record Cancelled, so no failure was confirmed and none may be recorded.
func TestFailureSinkIgnoresJobCancelledWhileFailureWasBeingFinalized(t *testing.T) {
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	policy := jobs.DefaultPolicy("default")
	policy.Attempts = 1
	definition := jobs.Define[payload]("work", 1, policy)
	declaration, err := definition.Declare(func(context.Context, payload) error { return jobs.Permanent(errors.New("handler failed")) })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	namespace := keyspace.Namespace{Application: "jobs", Environment: "test"}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	barrier := finishBarrierBackend{Backend: backend, submitting: make(chan struct{}), release: make(chan struct{})}
	sink := &recordingSink{}
	config := jobs.DefaultWorkerConfig(namespace, "default")
	config.Concurrency = 1
	config.PollInterval = time.Millisecond
	worker, err := jobs.NewWorker(barrier, registry, config, jobs.WithFailureSink(sink))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := definition.Dispatch(t.Context(), dispatcher, payload{Labels: map[string]string{}}, jobs.Options[payload]{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Run(context.Background()) }()
	select {
	case <-barrier.submitting:
	case <-time.After(3 * time.Second):
		t.Fatal("worker never submitted the failure")
	}
	if ok, err := definition.Cancel(t.Context(), dispatcher, receipt.ID, ""); err != nil || !ok {
		t.Fatal("cancel", ok, err)
	}
	close(barrier.release)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := worker.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	found, err := definition.Inspect(t.Context(), dispatcher, receipt.ID, "")
	record, ok := found.Get()
	if err != nil || !ok || record.State != jobs.Cancelled {
		t.Fatal("the queue did not record the cancellation", record.State, err)
	}
	if recorded := sink.recorded.Load(); recorded != 0 {
		t.Fatalf("a cancelled job was recorded as a confirmed failure %d time(s)", recorded)
	}
}
