package jobs_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	limitmemory "github.com/weiloon1234/Foundry-Go/ratelimit/memory"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestWeightedQueuesGiveLowerPriorityBoundedService(t *testing.T) {
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	namespace := keyspace.Namespace{Application: "jobs", Environment: "test"}
	var order []jobs.Queue
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var declarations []jobs.Declaration
	var definitions []jobs.Definition[payload]
	for _, queue := range []jobs.Queue{"high", "low"} {
		d := jobs.Define[payload](jobs.Name(queue), 1, jobs.DefaultPolicy(queue))
		declaration, err := d.Declare(func(handlerContext context.Context, _ payload) error {
			order = append(order, queue)
			if len(order) == 8 {
				cancel()
				<-handlerContext.Done()
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		declarations = append(declarations, declaration)
		definitions = append(definitions, d)
	}
	registry, err := jobs.NewRegistry(declarations...)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range definitions {
		for range 8 {
			if _, err := d.Dispatch(t.Context(), dispatcher, payload{Labels: map[string]string{}}, jobs.Options[payload]{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	config := jobs.DefaultWorkerConfig(namespace)
	config.Queues = []jobs.Subscription{{Queue: "high", Weight: 3}, {Queue: "low", Weight: 1}}
	config.Concurrency = 1
	config.DrainTimeout = 0
	worker, err := jobs.NewWorker(backend, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []jobs.Queue{"high", "high", "high", "low", "high", "high", "high", "low"}) {
		t.Fatal(order)
	}
}

func TestJobAdmissionUsesSharedTypedQuota(t *testing.T) {
	clock := testkit.NewClock(time.Unix(0, 0))
	backend, err := limitmemory.New(10, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	store, err := ratelimit.NewStore(backend, ratelimit.DefaultConfig(keyspace.Namespace{Application: "jobs", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := ratelimit.Define("delivery", keyspace.StringKeys[string](), ratelimit.PerSecond(1)).Bind(store)
	if err != nil {
		t.Fatal(err)
	}
	admit := jobs.RateLimit[payload](limiter, func(p payload) string { return p.Labels["account"] })
	p := payload{Labels: map[string]string{"account": "same"}}
	if delay, err := admit(t.Context(), p); err != nil || delay != 0 {
		t.Fatal(delay, err)
	}
	if decision, err := limiter.Allow(t.Context(), "same"); err != nil || decision.Allowed {
		t.Fatal("job did not consume shared quota", err)
	}
	// Fixed windows may be offset per key, so the delay is the remaining window.
	delay, err := admit(t.Context(), p)
	if err != nil || delay <= 0 || delay > time.Second {
		t.Fatal(delay, err)
	}
	clock.Advance(delay)
	if delay, err := admit(t.Context(), p); err != nil || delay != 0 {
		t.Fatal(delay, err)
	}
}

type lostLeaseBackend struct {
	jobs.Backend
	finishes atomic.Int32
	running  <-chan struct{}
}

// JobRenew reports the loss only once the handler runs. A loss any earlier would
// correctly keep the handler from starting; see TestLeaseLostBeforeStartDoesNotRunHandler.
func (b *lostLeaseBackend) JobRenew(ctx context.Context, key jobs.Key, owner jobs.Ownership, _ time.Duration) (jobs.LeaseStatus, error) {
	select {
	case <-b.running:
		_, _, err := b.Backend.JobFinish(ctx, key, owner, jobs.Result{State: jobs.Waiting, Reason: jobs.LeaseExpired, Delay: time.Hour})
		return jobs.LeaseStatus{}, err
	default:
		return jobs.LeaseStatus{Owned: true}, nil
	}
}
func (b *lostLeaseBackend) JobFinish(ctx context.Context, key jobs.Key, owner jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	b.finishes.Add(1)
	return b.Backend.JobFinish(ctx, key, owner, result)
}

// Lease loss cancels the handler and keeps its slot until actual exit; the
// worker itself keeps running and the backend rejects the stale completion.
func TestLeaseLossCancelsAndRetainsLiveHandler(t *testing.T) {
	running := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	f := newWorkerFixture(t, jobs.DefaultPolicy("default"), nil)
	d, err := f.definition.Declare(func(ctx context.Context, _ payload) error {
		close(running)
		<-ctx.Done()
		close(cancelled)
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(d)
	if err != nil {
		t.Fatal(err)
	}
	backend := &lostLeaseBackend{Backend: f.backend, running: running}
	config := jobs.DefaultWorkerConfig(keyspace.Namespace{Application: "jobs", Environment: "test"}, "default")
	config.Concurrency = 1
	config.HeartbeatInterval = time.Millisecond
	worker, err := jobs.NewWorker(backend, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	id := f.enqueue(t)
	done := make(chan error, 1)
	go func() { done <- worker.Run(t.Context()) }()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("lease loss did not cancel handler")
	}
	if worker.Active() != 1 {
		t.Fatal("lost owner abandoned live handler")
	}
	select {
	case <-done:
		t.Fatal("worker returned before handler exit")
	default:
	}
	release <- struct{}{}
	deadline := time.Now().Add(3 * time.Second)
	for worker.Active() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if worker.Active() != 0 {
		t.Fatal("exited handler kept its slot")
	}
	select {
	case err := <-done:
		t.Fatal("lease loss stopped the worker", err)
	default:
	}
	if err := worker.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if backend.finishes.Load() != 1 {
		t.Fatal("worker did not attempt to finish with its stale reservation")
	}
	waitRecord(t, f, id, jobs.Waiting)
}
