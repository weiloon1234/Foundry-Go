package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/value"
)

type leaseAdmissionBackend struct {
	jobs.Backend
	idle, running, cancelled chan struct{}
	entered, exited          sync.Once
	failure                  error
	renewals                 atomic.Int32
	handed                   atomic.Bool
}

func (b *leaseAdmissionBackend) JobReserve(ctx context.Context, key jobs.Key, owner lease.Owner, ttl time.Duration) (value.Optional[jobs.Reservation], error) {
	// Hand out the single job once. After its lease really expires the queue
	// could legitimately redeliver it; this fixture keeps other loops idle.
	if !b.handed.Load() {
		found, err := b.Backend.JobReserve(ctx, key, owner, ttl)
		if err != nil || found.IsSet() {
			// Another loop's failed reservation must not undo a handed-out job.
			if found.IsSet() {
				b.handed.Store(true)
			}
			return found, err
		}
	}
	b.entered.Do(func() { close(b.idle) })
	<-ctx.Done()
	// Each reservation is bounded by OperationTimeout; only cancellation by the
	// worker itself means the loop was stopped.
	if errors.Is(ctx.Err(), context.Canceled) {
		b.exited.Do(func() { close(b.cancelled) })
	}
	return value.Optional[jobs.Reservation]{}, ctx.Err()
}

// JobRenew reports the scenario only once the handler runs and the other loop is
// idle. A loss any earlier would correctly keep the handler from starting; see
// TestLeaseLostBeforeStartDoesNotRunHandler.
func (b *leaseAdmissionBackend) JobRenew(context.Context, jobs.Key, jobs.Ownership, time.Duration) (jobs.LeaseStatus, error) {
	for _, gate := range []<-chan struct{}{b.idle, b.running} {
		select {
		case <-gate:
		default:
			return jobs.LeaseStatus{Owned: true}, nil
		}
	}
	b.renewals.Add(1)
	return jobs.LeaseStatus{}, b.failure
}

// Lease loss cancels only the affected handler. A renewal error leaves
// ownership unknown, so the heartbeat keeps retrying until the lease would
// really have expired. Other reservation loops keep running throughout.
func TestLeaseLossCancelsOnlyItsHandlerAndKeepsOtherLoops(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		failure error
	}{{"lost", nil}, {"renewal-error", errors.New("renewal failed")}} {
		t.Run(scenario.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { checkLeaseLossAdmission(t, scenario.failure) })
		})
	}
}

func checkLeaseLossAdmission(t *testing.T, failure error) {
	t.Helper()
	f := newWorkerFixture(t, jobs.DefaultPolicy("default"), nil)
	running, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(release)
	var cancelledAt atomic.Int64
	declaration, err := f.definition.Declare(func(ctx context.Context, _ payload) error {
		close(running)
		<-ctx.Done()
		cancelledAt.Store(time.Now().UnixNano())
		close(cancelled)
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend := &leaseAdmissionBackend{Backend: f.backend, idle: make(chan struct{}), running: running, cancelled: make(chan struct{}), failure: failure}
	config := jobs.DefaultWorkerConfig(f.key.Namespace(), f.key.Queue())
	config.Concurrency = 2
	config.LeaseDuration, config.HeartbeatInterval, config.OperationTimeout = 300*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond
	worker, err := jobs.NewWorker(backend, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	f.enqueue(t)
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- worker.Run(t.Context()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := worker.Stop(ctx); err != nil {
			t.Error(err)
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error("stopped worker reported a failure", err)
			}
		case <-ctx.Done():
			t.Error("worker did not finish")
		}
	})
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("lease loss did not cancel handler")
	}
	elapsed := time.Duration(cancelledAt.Load() - started.UnixNano())
	if failure != nil && (elapsed < config.LeaseDuration || backend.renewals.Load() < 2) {
		t.Fatal("renewal error cancelled the handler before the lease could expire", elapsed, backend.renewals.Load())
	}
	select {
	case <-backend.cancelled:
		t.Fatal("lease loss stopped another reservation loop")
	case <-time.After(50 * time.Millisecond):
	}
	if worker.Active() != 1 {
		t.Fatal("lease loss released a live handler")
	}
	select {
	case <-worker.Done():
		t.Fatal("worker abandoned handler")
	default:
	}
	release <- struct{}{}
	if err := worker.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// leaseLostBeforeStartBackend reports the lease as lost once preparation has begun,
// and records any start.
type leaseLostBeforeStartBackend struct {
	jobs.Backend
	preparing       <-chan struct{}
	handed, started atomic.Bool
}

// JobReserve hands out the single job once: its lost attempt leaves the job free, and a
// worker that takes it again at once would hardly ever look idle.
func (b *leaseLostBeforeStartBackend) JobReserve(ctx context.Context, key jobs.Key, owner lease.Owner, ttl time.Duration) (value.Optional[jobs.Reservation], error) {
	if b.handed.Load() {
		return value.Optional[jobs.Reservation]{}, nil
	}
	found, err := b.Backend.JobReserve(ctx, key, owner, ttl)
	b.handed.Store(err == nil && found.IsSet())
	return found, err
}

func (b *leaseLostBeforeStartBackend) JobRenew(context.Context, jobs.Key, jobs.Ownership, time.Duration) (jobs.LeaseStatus, error) {
	select {
	case <-b.preparing:
		return jobs.LeaseStatus{}, nil
	default:
		return jobs.LeaseStatus{Owned: true}, nil
	}
}

func (b *leaseLostBeforeStartBackend) JobStart(ctx context.Context, key jobs.Key, proof jobs.Ownership) (uint32, error) {
	b.started.Store(true)
	return b.Backend.JobStart(ctx, key, proof)
}

// Another worker may own the job once the lease is lost. A loss seen during
// preparation must stop the attempt before it starts or consumes any budget.
func TestLeaseLostBeforeStartDoesNotRunHandler(t *testing.T) {
	f := newWorkerFixture(t, jobs.DefaultPolicy("default"), nil)
	var ran atomic.Bool
	var entering, leaving sync.Once
	preparing, admitted := make(chan struct{}), make(chan struct{})
	declaration, err := f.definition.DeclareWith(func(context.Context, payload) error {
		ran.Store(true)
		return nil
	}, jobs.HandlerOptions[payload]{Admission: func(ctx context.Context, _ payload) (time.Duration, error) {
		entering.Do(func() { close(preparing) })
		<-ctx.Done()
		leaving.Do(func() { close(admitted) })
		return 0, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend := &leaseLostBeforeStartBackend{Backend: f.backend, preparing: preparing}
	config := jobs.DefaultWorkerConfig(f.key.Namespace(), f.key.Queue())
	config.Concurrency = 1
	config.LeaseDuration, config.HeartbeatInterval, config.OperationTimeout = 300*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond
	worker, err := jobs.NewWorker(backend, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	f.enqueue(t)
	done := make(chan error, 1)
	go func() { done <- worker.Run(t.Context()) }()
	deadline := time.After(3 * time.Second)
	select {
	case <-admitted:
	case <-deadline:
		t.Fatal("lease loss did not reach preparation")
	}
	for worker.Active() != 0 {
		select {
		case <-deadline:
			t.Fatal("the attempt did not end after its lease was lost")
		case <-time.After(time.Millisecond):
		}
	}
	if err := worker.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if backend.started.Load() || ran.Load() {
		t.Fatal("attempt started after its lease was lost")
	}
}

// renewErrorBackend fails every renewal once the handler runs.
type renewErrorBackend struct {
	jobs.Backend
	running <-chan struct{}
}

func (b renewErrorBackend) JobRenew(ctx context.Context, key jobs.Key, proof jobs.Ownership, ttl time.Duration) (jobs.LeaseStatus, error) {
	select {
	case <-b.running:
		return jobs.LeaseStatus{}, errors.New("renewal failed")
	default:
		return b.Backend.JobRenew(ctx, key, proof, ttl)
	}
}

// Worker guide (docs/guides/jobs-operations.md): a renewal error is retried within
// the last confirmed lease window, and a lost lease cancels only its own handler. A
// logger held in the first renewal-error record must not keep the handler's context
// live beyond the reservation's expiry, because the queue may redeliver the job then.
func TestRenewalErrorLoggerCannotKeepHandlerAliveAfterLeaseExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWorkerFixture(t, jobs.DefaultPolicy("default"), nil)
		running := make(chan struct{})
		firstContext := make(chan context.Context, 1)
		declaration, err := f.definition.Declare(func(ctx context.Context, _ payload) error {
			firstContext <- ctx
			close(running)
			<-ctx.Done()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		registry, err := jobs.NewRegistry(declaration)
		if err != nil {
			t.Fatal(err)
		}
		logger := &blockingJobLogHandler{entered: make(chan struct{}), release: make(chan struct{})}
		config := jobs.DefaultWorkerConfig(f.key.Namespace(), f.key.Queue())
		config.Concurrency = 1
		config.PollInterval = time.Millisecond
		config.LeaseDuration, config.HeartbeatInterval, config.OperationTimeout = 30*time.Second, 9*time.Second, 10*time.Second
		worker, err := jobs.NewWorker(renewErrorBackend{Backend: f.backend, running: running}, registry, config, jobs.WithWorkerLogger(slog.New(logger)))
		if err != nil {
			t.Fatal(err)
		}
		id := f.enqueue(t)
		done := make(chan error, 1)
		go func() { done <- worker.Run(context.Background()) }()
		t.Cleanup(func() {
			close(logger.release)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := worker.Stop(ctx); err != nil {
				t.Error(err)
				return
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		var first context.Context
		select {
		case first = <-firstContext:
		case <-time.After(time.Second):
			t.Fatal("the first handler did not start")
		}
		select {
		case <-logger.entered:
		case <-time.After(2 * config.HeartbeatInterval):
			t.Fatal("renewal error was never logged")
		}
		found, err := f.definition.Inspect(t.Context(), f.dispatcher, id, "")
		record, ok := found.Get()
		if err != nil || !ok || record.State != jobs.Running {
			t.Fatal("expected the original running reservation", record.State, err)
		}
		secondOwner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(record.LeaseExpiresAt) - time.Nanosecond)
		synctest.Wait()
		if cause := context.Cause(first); cause != nil {
			t.Fatal("handler cancelled before its reservation expired", cause)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		redelivered, err := f.backend.JobReserve(t.Context(), f.key, secondOwner, time.Minute)
		second, ok := redelivered.Get()
		if err != nil || !ok || second.Envelope.ID() != record.Envelope.ID() {
			t.Fatal("the second owner did not receive the expired job", ok, err)
		}
		if cause := context.Cause(first); cause != jobs.ErrOwnershipLost {
			t.Fatal("the second owner acquired the job before the handler observed lease loss", cause)
		}
	})
}

type lateRenewalBackend struct {
	jobs.Backend
	renewals   int
	failFinish bool
}

func (b *lateRenewalBackend) JobRenew(ctx context.Context, key jobs.Key, owner jobs.Ownership, ttl time.Duration) (jobs.LeaseStatus, error) {
	b.renewals++
	if b.renewals <= 2 {
		return jobs.LeaseStatus{}, errors.New("renewal failed")
	}
	time.Sleep(time.Second) // Apply the renewal at second 28.
	status, err := b.Backend.JobRenew(ctx, key, owner, ttl)
	time.Sleep(3 * time.Second) // Return the reply at second 31.
	return status, err
}

func (b *lateRenewalBackend) JobFinish(ctx context.Context, key jobs.Key, owner jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	if b.failFinish {
		b.failFinish = false
		return "", jobs.NoReason, errors.New("completion request failed before delivery")
	}
	return b.Backend.JobFinish(ctx, key, owner, result)
}

func TestSuccessfulHandlerFinishesAfterLateRenewalReply(t *testing.T) {
	for _, name := range []string{"first-finish-succeeds", "finish-needs-retry"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				active := make(chan context.Context, 1)
				policy := jobs.DefaultPolicy("default")
				handler := func(ctx context.Context, _ payload) error {
					active <- ctx
					time.Sleep(29 * time.Second)
					return nil
				}
				f := newWorkerFixture(t, policy, nil)
				declaration, err := f.definition.Declare(handler)
				if err != nil {
					t.Fatal(err)
				}
				registry, err := jobs.NewRegistry(declaration)
				if err != nil {
					t.Fatal(err)
				}
				backend := &lateRenewalBackend{Backend: f.backend, failFinish: name == "finish-needs-retry"}
				config := jobs.DefaultWorkerConfig(f.key.Namespace(), f.key.Queue())
				config.Concurrency = 1
				config.LeaseDuration, config.HeartbeatInterval, config.OperationTimeout = 30*time.Second, 9*time.Second, 10*time.Second
				worker, err := jobs.NewWorker(backend, registry, config)
				if err != nil {
					t.Fatal(err)
				}
				id := f.enqueue(t)
				done := make(chan error, 1)
				go func() { done <- worker.Run(t.Context()) }()
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					if err := worker.Stop(ctx); err != nil {
						t.Error(err)
						return
					}
					if err := <-done; err != nil {
						t.Error(err)
					}
				})
				var original context.Context
				select {
				case original = <-active:
				case <-time.After(time.Second):
					t.Fatal("handler did not start")
				}
				time.Sleep(30 * time.Second)
				synctest.Wait()
				if cause := context.Cause(original); cause != nil {
					t.Fatal("local expiry cancelled a handler that already returned", cause)
				}
				record := waitRecord(t, f, id, jobs.Succeeded)
				if record.Attempts != 1 {
					t.Fatal("the completed handler ran again", record.Attempts)
				}
			})
		})
	}
}
