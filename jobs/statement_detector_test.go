package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

type statementSignal struct {
	*memory.Backend
	finished chan struct{}
}

func (b statementSignal) JobFinish(ctx context.Context, key jobs.Key, proof jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	state, reason, err := b.Backend.JobFinish(ctx, key, proof, result)
	b.finished <- struct{}{}
	return state, reason, err
}

func TestJobStatementScopesAreIsolatedPerAttempt(t *testing.T) {
	store, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend := statementSignal{store, make(chan struct{}, 3)}
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 3, MaxShapes: 4})
	if err != nil {
		t.Fatal(err)
	}
	// Both three-statement jobs are inside their attempts at the same time.
	var barrier sync.WaitGroup
	barrier.Add(2)
	definition := jobs.Define[otherPayload]("statements.loop", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(func(ctx context.Context, p otherPayload) error {
		observe := func() {
			detector.Observe(ctx, database.QueryEvent{Statement: "select loop"})
		}
		observe()
		if p.Number == 3 {
			barrier.Done()
			barrier.Wait()
		}
		for range p.Number - 1 {
			observe()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	namespace := keyspace.Namespace{Application: "jobs", Environment: "statements"}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	config := jobs.DefaultWorkerConfig(namespace, "default")
	config.Concurrency = 2
	if _, err := jobs.NewWorker(backend, registry, config, jobs.WithStatementDetector(detector)); !errors.Is(err, fault.Invalid) {
		t.Fatal("detector without a logger", err)
	}
	var output bytes.Buffer
	worker, err := jobs.NewWorker(backend, registry, config, jobs.WithStatementDetector(detector), jobs.WithWorkerLogger(slog.New(slog.NewJSONHandler(&output, nil))))
	if err != nil {
		t.Fatal(err)
	}
	var looping jobs.ID[otherPayload]
	for _, number := range []int{3, 3, 5} {
		receipt, err := definition.Dispatch(t.Context(), dispatcher, otherPayload{Number: number}, jobs.Options[otherPayload]{})
		if err != nil {
			t.Fatal(err)
		}
		looping = receipt.ID
	}
	run := make(chan error, 1)
	go func() { run <- worker.Run(context.Background()) }()
	for range 3 {
		select {
		case <-backend.finished:
		case <-time.After(10 * time.Second):
			t.Fatal("job was not finished")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := worker.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-run; err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	for line := range strings.Lines(output.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] == "repeated database statement shape" {
			records = append(records, record)
		}
	}
	if len(records) != 1 || records[0]["job"] != "statements.loop" || records[0]["job_id"] != looping.String() || records[0]["count"] != float64(5) {
		t.Fatal(records)
	}
}
