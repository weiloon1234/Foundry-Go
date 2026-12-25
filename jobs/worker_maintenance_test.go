package jobs_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Each wake subscription marks a new loop cycle and waits for the test, so that every
// loop reaches the gate in the same maintenance pause.
type maintenanceWorkerBackend struct {
	jobs.Backend
	cycles   chan struct{}
	reserves atomic.Int32
}

func (b *maintenanceWorkerBackend) JobWakeup(jobs.Key) <-chan struct{} {
	<-b.cycles
	return nil
}

func (b *maintenanceWorkerBackend) JobReserve(ctx context.Context, key jobs.Key, owner lease.Owner, ttl time.Duration) (value.Optional[jobs.Reservation], error) {
	b.reserves.Add(1)
	return b.Backend.JobReserve(ctx, key, owner, ttl)
}

type maintenanceWorkerLogs struct {
	mu    sync.Mutex
	lines []string
}

func (*maintenanceWorkerLogs) Enabled(context.Context, slog.Level) bool { return true }
func (h *maintenanceWorkerLogs) Handle(_ context.Context, record slog.Record) error {
	line := record.Level.String() + " " + record.Message
	record.Attrs(func(attr slog.Attr) bool { line += " " + attr.String(); return true })
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, line)
	return nil
}
func (h *maintenanceWorkerLogs) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *maintenanceWorkerLogs) WithGroup(string) slog.Handler      { return h }

func TestWorkerMaintenanceReservationLogs(t *testing.T) {
	const held, resumed = "WARN job reservations held by maintenance queues=1", "INFO job reservations resumed after maintenance queues=1"
	for _, test := range []struct {
		name        string
		logged      bool
		drainWorker bool
	}{
		{name: "gate-drain", logged: true},
		{name: "worker-drain", logged: true, drainWorker: true},
		{name: "no-logger"},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const concurrency = 3
				var ran atomic.Int32
				handler := func(context.Context, payload) error { ran.Add(1); return nil }
				f := newWorkerFixture(t, jobs.DefaultPolicy("default"), handler)
				f.enqueue(t)
				declaration, err := f.definition.Declare(handler)
				if err != nil {
					t.Fatal(err)
				}
				registry, err := jobs.NewRegistry(declaration)
				if err != nil {
					t.Fatal(err)
				}
				backend := &maintenanceWorkerBackend{Backend: f.backend, cycles: make(chan struct{})}
				var logs maintenanceWorkerLogs
				config := jobs.DefaultWorkerConfig(f.key.Namespace(), f.key.Queue())
				config.Concurrency, config.PollInterval, config.FailureLog = concurrency, time.Millisecond, false
				var options []jobs.WorkerOption
				if test.logged {
					options = append(options, jobs.WithWorkerLogger(slog.New(&logs)))
				}
				worker, err := jobs.NewWorker(backend, registry, config, options...)
				if err != nil {
					t.Fatal(err)
				}
				var gate maintenance.Gate
				set := func(paused bool) {
					t.Helper()
					if err := gate.Set(paused); err != nil {
						t.Fatal(err)
					}
				}
				// expect waits until no loop can go on by itself, and compares all lines since the start.
				expect := func(lines ...string) {
					t.Helper()
					synctest.Wait()
					logs.mu.Lock()
					defer logs.mu.Unlock()
					if !test.logged {
						lines = nil
					}
					if !slices.Equal(logs.lines, lines) {
						t.Fatalf("got %q, want %q", logs.lines, lines)
					}
				}
				release := func() {
					for range concurrency {
						backend.cycles <- struct{}{}
					}
				}
				set(true)
				done := make(chan error, 1)
				go func() { done <- worker.Run(maintenance.WithContext(t.Context(), &gate)) }()
				release()
				expect(held)
				if backend.reserves.Load() != 0 {
					t.Fatal("reserved while maintenance paused")
				}
				set(false)
				expect(held, resumed)
				if ran.Load() != 1 {
					t.Fatal("resumed worker did not run queued job")
				}
				set(true)
				before := backend.reserves.Load()
				release()
				expect(held, resumed, held)
				if test.drainWorker {
					if err := worker.Drain(t.Context()); err != nil {
						t.Fatal(err)
					}
				} else {
					gate.Drain()
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				expect(held, resumed, held)
				if backend.reserves.Load() != before {
					t.Fatal("reserved during second pause or drain")
				}
			})
		})
	}
}
