// Package jobs supplies an explicitly local production queue authority for
// tests. Dispatch still captures typed payloads, validates registration and
// applies deduplication; jobs execute only when a real worker is run.
package jobs

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// Harness groups the memory job backend, registry, dispatcher, and namespace for tests.
type Harness struct {
	Backend    *memory.Backend
	Registry   *jobs.Registry
	Dispatcher *jobs.Dispatcher
	Namespace  keyspace.Namespace
}

// New owns one bounded memory authority and an independent namespace. Its
// injected clock controls availability and lease expiry, not context deadlines.
func New(t testing.TB, source clock.Clock, declarations ...jobs.Declaration) *Harness {
	t.Helper()
	config := memory.DefaultConfig()
	config.Clock = source
	backend, err := memory.New(config)
	if err != nil {
		t.Fatalf("create test job backend: %v", err)
	}
	t.Cleanup(func() {
		if err := backend.Close(); err != nil {
			t.Errorf("close test job backend: %v", err)
		}
	})
	registry, err := jobs.NewRegistry(declarations...)
	if err != nil {
		t.Fatalf("create test job registry: %v", err)
	}
	namespace := testkit.Namespace(t)
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatalf("create test job dispatcher: %v", err)
	}
	return &Harness{Backend: backend, Registry: registry, Dispatcher: dispatcher, Namespace: namespace}
}

// AssertState retains the concrete job definition and execution ID. It never
// decodes or prints a private payload in assertion output.
func AssertState[P any](t testing.TB, definition jobs.Definition[P], dispatcher *jobs.Dispatcher, id jobs.ID[P], queue jobs.Queue, want jobs.State) {
	t.Helper()
	record, err := definition.Inspect(t.Context(), dispatcher, id, queue)
	if err != nil {
		t.Errorf("inspect test job state: %v", err)
		return
	}
	stored, present := record.Get()
	if !present {
		t.Error("expected job execution is absent")
		return
	}
	if stored.State != want {
		t.Errorf("job state: got %s, want %s", stored.State, want)
	}
}

// awaitLimit bounds AwaitState.
const awaitLimit = 10 * time.Second

// AwaitState waits until a job that a running worker handles reaches want, and
// returns its record. It fails at once when the job ends in another state, and
// after ten seconds otherwise; the failure shows the state, attempts and history
// reasons of the job, never its payload. A job that is not in the queue yet, such
// as one from an outbox, is waited for.
//
// An empty queue selects the definition's policy queue; pass the connection's
// default queue for a job that was dispatched through Definition.On. With a test
// clock, advance the clock to let a retry with a delay run.
//
// Example: record := jobstest.AwaitState(t, WelcomeJob, dispatcher, receipt.ID, "", jobs.Succeeded).
func AwaitState[P any](t testing.TB, definition jobs.Definition[P], dispatcher *jobs.Dispatcher, id jobs.ID[P], queue jobs.Queue, want jobs.State) jobs.Record {
	t.Helper()
	hint := ""
	if queue == "" {
		queue, hint = definition.Policy().Queue, "; Definition.On dispatches to the default queue of its connection"
	}
	name := fmt.Sprintf("job %s v%d in queue %s", definition.Name(), definition.Version(), queue)
	var record jobs.Record
	testkit.Eventually(t, awaitLimit, func() error {
		t.Helper()
		found, err := definition.Inspect(t.Context(), dispatcher, id, queue)
		if err != nil {
			t.Fatalf("inspect %s: %v", name, err)
		}
		stored, present := found.Get()
		if !present {
			return errors.New(name + " does not exist, want " + string(want) + hint)
		}
		record = stored
		if record.State == want {
			return nil
		}
		state := fmt.Sprintf("%s is %s, want %s: %s", name, record.State, want, progress(record))
		if record.State.Terminal() {
			t.Fatal(state)
		}
		return errors.New(state)
	})
	return record
}

// progress describes how far a job came, without its payload.
func progress(record jobs.Record) string {
	text := fmt.Sprintf("%d of %d attempts started", record.Attempts, record.Envelope.Policy().Attempts)
	var reasons []string
	for _, transition := range record.History {
		if transition.Reason != jobs.NoReason {
			reasons = append(reasons, string(transition.Reason))
		}
	}
	if len(reasons) != 0 {
		text += ", reasons " + strings.Join(reasons, ", ")
	}
	if record.State == jobs.Waiting {
		text += ", available at " + record.AvailableAt.UTC().Format(time.RFC3339)
	}
	return text
}
