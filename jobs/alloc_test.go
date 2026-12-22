//go:build !race

package jobs_test

import (
	"context"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/allocbudget"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

var jobAllocationBudgets = map[string]allocbudget.Budget{
	"memory_dispatch_reserve_run_finish": {Allocs: 440, Bytes: 29149},
}

// finishSignal reports each recorded completion without polling the backend.
type finishSignal struct {
	*memory.Backend
	finished chan jobs.State
}

func (b finishSignal) JobFinish(ctx context.Context, key jobs.Key, proof jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	state, reason, err := b.Backend.JobFinish(ctx, key, proof, result)
	b.finished <- state
	return state, reason, err
}

// The dispatch is measured with its execution: a running worker reserves a
// waiting job immediately, so the two cannot be separated without a second path.
func TestMemoryJobExecutionAllocations(t *testing.T) {
	memoryBackend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	backend := finishSignal{memoryBackend, make(chan jobs.State, 1)}
	definition := jobs.Define[otherPayload]("allocations", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(func(context.Context, otherPayload) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	namespace := keyspace.Namespace{Application: "jobs", Environment: "allocations"}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	config := jobs.DefaultWorkerConfig(namespace, "default")
	config.Concurrency = 1
	// Enqueue wakes the worker; long idle polls keep them out of the counts.
	config.PollInterval, config.MaxPollInterval = time.Minute, time.Minute
	worker, err := jobs.NewWorker(backend, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	run := make(chan error, 1)
	go func() { run <- worker.Run(context.Background()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := worker.Stop(ctx); err != nil {
			t.Error(err)
			return
		}
		if err := <-run; err != nil {
			t.Error(err)
		}
		_ = memoryBackend.Close()
	})
	ctx := context.Background()
	timeout := time.NewTimer(time.Minute)
	defer timeout.Stop()
	allocs, bytes := allocbudget.Measure(200, func() {
		if _, err := definition.Dispatch(ctx, dispatcher, otherPayload{Number: 1}, jobs.Options[otherPayload]{}); err != nil {
			t.Fatal(err)
		}
		select {
		case state := <-backend.finished:
			if state != jobs.Succeeded {
				t.Fatal("job did not succeed", state)
			}
		case <-timeout.C:
			t.Fatal("job was not finished")
		}
	})
	allocbudget.Check(t, jobAllocationBudgets["memory_dispatch_reserve_run_finish"], allocs, bytes)
}
