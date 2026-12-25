package schedule_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// cursorBackend adds persisted catch-up cursors to the memory lease backend,
// standing in for a shared coordination store across scheduler processes. It
// drops a cursor after its ttl, as the Redis coordination client does.
type cursorBackend struct {
	*memory.Backend
	mu      sync.Mutex
	cursors map[lease.Key]time.Time
	expires map[lease.Key]time.Time
	// readEntered/readGate, when set, hold every cursor read until readGate closes.
	readEntered chan struct{}
	readGate    chan struct{}
}

func (b *cursorBackend) ScheduleCursor(_ context.Context, key lease.Key) (time.Time, bool, error) {
	if b.readGate != nil {
		select {
		case b.readEntered <- struct{}{}:
		default:
		}
		<-b.readGate
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !time.Now().Before(b.expires[key]) {
		delete(b.cursors, key)
	}
	at, ok := b.cursors[key]
	return at, ok, nil
}

func (b *cursorBackend) AdvanceScheduleCursor(_ context.Context, key lease.Key, at time.Time, ttl time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expires[key] = time.Now().Add(ttl)
	if at.After(b.cursors[key]) {
		b.cursors[key] = at
	}
	return nil
}

func newCursorBackend(store *memory.Backend) *cursorBackend {
	return &cursorBackend{Backend: store, cursors: make(map[lease.Key]time.Time), expires: make(map[lease.Key]time.Time)}
}

func newCursorTestManager(t *testing.T) (*lease.Manager, *cursorBackend) {
	t.Helper()
	store, err := memory.New(128)
	if err != nil {
		t.Fatal(err)
	}
	backend := newCursorBackend(store)
	manager, err := lease.NewManager(backend, lease.DefaultConfig(keyspace.Namespace{Application: "schedule", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()); store.Close() })
	return manager, backend
}

// A restarted scheduler resumes catch-up after the last handled occurrence
// instead of replaying occurrences a previous process already completed.
func TestPersistedCursorPreventsCatchUpReplayAfterRestart(t *testing.T) {
	manager, _ := newCursorTestManager(t)
	clock := testkit.NewClock(time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC))
	var calls atomic.Int32
	options := schedule.DefaultOptions()
	options.CatchUp = schedule.CatchUp{Window: 5 * time.Minute, Max: 10}
	declaration := every(t, "cursor", func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }, options)
	run := func() {
		wake := make(chan struct{}, 1)
		config := schedule.DefaultConfig("default")
		config.Clock, config.Wake, config.PollInterval = clock, wake, time.Millisecond
		registry, err := schedule.NewRegistry(declaration)
		if err != nil {
			t.Fatal(err)
		}
		scheduler, err := schedule.New(manager, registry, config)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- scheduler.Run(t.Context()) }()
		waitFor(t, func() bool { return scheduler.Snapshot().Leader })
		// The second wake is buffered only after the first was consumed, so the
		// epoch's initial catch-up tick has completed.
		wake <- struct{}{}
		wake <- struct{}{}
		waitFor(t, func() bool { return scheduler.Snapshot().Active == 0 })
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := scheduler.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		<-done
	}
	run()
	if calls.Load() != 6 {
		t.Fatal("catch-up did not run the window's occurrences", calls.Load())
	}
	run()
	if calls.Load() != 6 {
		t.Fatal("restart replayed completed occurrences", calls.Load())
	}
}

func TestPersistedCursorResumesAfterLaterHandledOccurrence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  schedule.State
		reason schedule.Reason
	}{
		{name: "later_completion", state: schedule.Succeeded},
		{name: "overlap_skip", state: schedule.Skipped, reason: schedule.OverlapBusy},
		{name: "capacity_skip", state: schedule.Skipped, reason: schedule.CapacityReached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				testCatchUpAfterLaterHandledOccurrence(t, tc.state, tc.reason)
			})
		})
	}
}

func testCatchUpAfterLaterHandledOccurrence(t *testing.T, state schedule.State, reason schedule.Reason) {
	manager, backend := newCursorTestManager(t)
	earlier := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Minute)
	clock := testkit.NewClock(earlier)
	wake := make(chan struct{})
	config := schedule.DefaultConfig("default")
	config.Clock, config.Wake = clock, wake
	if reason == schedule.CapacityReached {
		config.Concurrency = 1
	}
	options := schedule.DefaultOptions()
	options.CatchUp = schedule.CatchUp{Window: 90 * time.Second, Max: 2}
	options.WithoutOverlap = reason == schedule.OverlapBusy
	spec, err := schedule.IntervalFrom(time.Minute, earlier)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	declaration, err := schedule.Define("cursor", spec, func(ctx context.Context, invocation schedule.Invocation) error {
		if invocation.IntendedAt.Equal(earlier) {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}, options)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := schedule.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	start := func() (*schedule.Scheduler, func()) {
		scheduler, err := schedule.New(manager, registry, config)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- scheduler.Run(t.Context()) }()
		stop := sync.OnceFunc(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := scheduler.Stop(ctx); err != nil {
				t.Error(err)
				return
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		synctest.Wait()
		if !scheduler.Snapshot().Leader {
			t.Fatal("scheduler did not acquire leadership")
		}
		return scheduler, stop
	}
	advance := func(elapsed time.Duration) {
		clock.Advance(elapsed)
		wake <- struct{}{}
		synctest.Wait()
	}

	first, stop := start()
	select {
	case <-started:
	default:
		t.Fatal("earlier callback did not start")
	}
	advance(time.Minute)
	if reason == schedule.CapacityReached {
		if history := first.Snapshot().History; len(history) != 1 {
			t.Fatalf("later occurrence did not wait for capacity: %+v", history)
		}
		advance(config.CapacityWait)
	}
	history := first.Snapshot().History
	if len(history) != 2 || !history[0].Invocation.IntendedAt.Equal(earlier) || history[0].State != schedule.Running ||
		!history[1].Invocation.IntendedAt.Equal(later) || history[1].State != state || history[1].Reason != reason {
		t.Fatalf("want earlier still running and later %s (%s), got %+v", state, reason, history)
	}

	// Wait has let the cursor write finish while the earlier handler is blocked.
	backend.mu.Lock()
	persisted := make([]time.Time, 0, len(backend.cursors))
	for _, at := range backend.cursors {
		persisted = append(persisted, at)
	}
	backend.mu.Unlock()
	if len(persisted) != 1 || !persisted[0].Equal(later) {
		t.Fatalf("persisted cursor = %v, want %s before stopping", persisted, later)
	}

	stop()
	if record := first.Snapshot().History[0]; record.State != schedule.Cancelled || record.Reason != schedule.Stopped {
		t.Fatalf("earlier callback did not exit due to shutdown: %+v", record)
	}
	clock.Advance(time.Second)
	if clock.Now().Sub(earlier) >= options.CatchUp.Window {
		t.Fatal("restart must keep the earlier occurrence inside the catch-up window")
	}
	restarted, _ := start()
	snapshot := restarted.Snapshot()
	if len(snapshot.History) != 0 || !snapshot.Schedules[0].Next.Equal(later.Add(time.Minute)) {
		t.Fatalf("restart did not resume strictly after %s: next = %s, history = %+v", later, snapshot.Schedules[0].Next, snapshot.History)
	}
}

// Guide (docs/guides/scheduler.md:107): "admission stops while running tasks keep
// leadership". A drain requested while a new leader is still reading its catch-up
// cursor must not let that epoch admit a due occurrence afterwards.
func TestDrainDuringCatchUpCursorReadAdmitsNoWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, backend := newCursorTestManager(t)
		backend.readEntered, backend.readGate = make(chan struct{}, 1), make(chan struct{})
		clock := testkit.NewClock(time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC))
		config := schedule.DefaultConfig("default")
		config.Clock, config.Wake = clock, make(chan struct{})
		var calls atomic.Int32
		options := schedule.DefaultOptions()
		options.CatchUp = schedule.CatchUp{Window: 90 * time.Second, Max: 2}
		declaration := every(t, "drain.cursor", func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }, options)
		registry, err := schedule.NewRegistry(declaration)
		if err != nil {
			t.Fatal(err)
		}
		scheduler, err := schedule.New(manager, registry, config)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- scheduler.Run(t.Context()) }()
		synctest.Wait()
		select {
		case <-backend.readEntered:
		default:
			t.Fatal("epoch never reached the cursor read")
		}
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := scheduler.Drain(cancelled); !errors.Is(err, context.Canceled) {
			t.Fatalf("drain with a cancelled wait context returned %v", err)
		}
		close(backend.readGate)
		synctest.Wait()
		select {
		case <-scheduler.Done():
		default:
			t.Fatal("scheduler did not finish draining")
		}
		<-done
		if n := calls.Load(); n != 0 {
			t.Fatalf("handler ran %d time(s) after drain began", n)
		}
		if history := scheduler.Snapshot().History; len(history) != 0 {
			t.Fatalf("drained scheduler admitted work: %+v", history)
		}
	})
}

// interruptedAt is the only occurrence due for startInterruptedCatchUp.
var interruptedAt = time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)

// startInterruptedCatchUp runs a catch-up schedule with overlap protection
// inside a synctest bubble and returns after its first tick.
func startInterruptedCatchUp(t *testing.T, manager *lease.Manager, handler schedule.Handler) *schedule.Scheduler {
	t.Helper()
	config := schedule.DefaultConfig("default")
	config.Clock, config.Wake = testkit.NewClock(interruptedAt), make(chan struct{})
	options := schedule.DefaultOptions()
	options.CatchUp = schedule.CatchUp{Window: 30 * time.Second, Max: 1}
	options.WithoutOverlap = true
	registry, err := schedule.NewRegistry(every(t, "cursor", handler, options))
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := schedule.New(manager, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(t.Context()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := scheduler.Stop(ctx); err != nil {
			t.Error(err)
			return
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	synctest.Wait()
	return scheduler
}

// holdOverlapLease takes the schedule's overlap lease the way a leader that died
// mid-run leaves it: nothing renews or releases it.
func holdOverlapLease(t *testing.T, manager *lease.Manager, backend *cursorBackend, ttl time.Duration) {
	t.Helper()
	key, err := lease.NewKey(manager.Namespace(), "foundry.schedule.overlap", "default:cursor")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	if acquired, err := backend.LeaseAcquire(t.Context(), key, owner, ttl); err != nil || !acquired {
		t.Fatal("could not hold the overlap lease", acquired, err)
	}
}

func persistedCursor(t *testing.T, manager *lease.Manager, backend *cursorBackend) (time.Time, bool) {
	t.Helper()
	key, err := lease.NewKey(manager.Namespace(), "foundry.schedule.cursor", "default:cursor")
	if err != nil {
		t.Fatal(err)
	}
	at, found, err := backend.ScheduleCursor(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return at, found
}

func TestCatchUpRunsOccurrenceAfterDeadHoldersOverlapLeaseExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, backend := newCursorTestManager(t)
		holdOverlapLease(t, manager, backend, 30*time.Second)
		var calls atomic.Int32
		scheduler := startInterruptedCatchUp(t, manager, func(context.Context, schedule.Invocation) error { calls.Add(1); return nil })
		if _, found := persistedCursor(t, manager, backend); found || calls.Load() != 0 {
			t.Fatal("held occurrence was recorded as handled", scheduler.Snapshot().History)
		}
		time.Sleep(31 * time.Second)
		synctest.Wait()
		history := scheduler.Snapshot().History
		if calls.Load() != 1 || len(history) != 1 || history[0].State != schedule.Succeeded {
			t.Fatalf("occurrence did not run after the lease expired: calls=%d history=%+v", calls.Load(), history)
		}
		if at, found := persistedCursor(t, manager, backend); !found || !at.Equal(interruptedAt) {
			t.Fatal("completed occurrence was not persisted", at, found)
		}
	})
}

func TestDrainEndsCatchUpWaitForOverlapLeaseWithoutHandlingIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, backend := newCursorTestManager(t)
		holdOverlapLease(t, manager, backend, time.Hour)
		var calls atomic.Int32
		scheduler := startInterruptedCatchUp(t, manager, func(context.Context, schedule.Invocation) error { calls.Add(1); return nil })
		began := time.Now()
		if err := scheduler.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited >= time.Second {
			t.Fatal("drain waited for an occurrence that had not started", waited)
		}
		history := scheduler.Snapshot().History
		if calls.Load() != 0 || len(history) != 1 || history[0].State != schedule.Cancelled || history[0].Reason != schedule.Stopped {
			t.Fatalf("waiting occurrence was not cancelled: calls=%d history=%+v", calls.Load(), history)
		}
		if at, found := persistedCursor(t, manager, backend); found {
			t.Fatal("cancelled occurrence was recorded as handled", at)
		}
	})
}

// Leadership can return to the same process while the cancelled run of an
// occurrence is still unwinding under its overlap lease.
func TestCatchUpReplaysOccurrenceWhenLeadershipReturnsBeforeCancelledRunExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, backend := newCursorTestManager(t)
		release := make(chan struct{})
		unwind := sync.OnceFunc(func() { close(release) })
		var calls atomic.Int32
		scheduler := startInterruptedCatchUp(t, manager, func(context.Context, schedule.Invocation) error {
			if calls.Add(1) == 1 {
				<-release // the first run is slow to honour cancellation
			}
			return nil
		})
		defer unwind()
		key, err := lease.NewKey(manager.Namespace(), "foundry.schedule.leadership", "default")
		if err != nil {
			t.Fatal(err)
		}
		if removed, err := backend.LeaseForceRelease(t.Context(), key); err != nil || !removed {
			t.Fatal("could not revoke leadership", removed, err)
		}
		// The next heartbeat finds the lease gone and the election runs again.
		time.Sleep(schedule.DefaultConfig("default").LeadershipTTL / 2)
		synctest.Wait()
		if snapshot := scheduler.Snapshot(); !snapshot.Leader || snapshot.LeadershipAcquisitions != 2 {
			t.Fatalf("leadership did not return: %+v", snapshot)
		}
		unwind()
		time.Sleep(time.Second)
		synctest.Wait()
		history := scheduler.Snapshot().History
		if calls.Load() != 2 || len(history) != 2 || history[0].Reason != schedule.LeadershipLost || history[1].State != schedule.Succeeded {
			t.Fatalf("cancelled occurrence was not replayed: calls=%d history=%+v", calls.Load(), history)
		}
	})
}

// An occurrence that When refused is handled: the next scheduler process must not
// run it, even if When agrees by then.
func TestCatchUpDoesNotReplayARefusedOccurrenceAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, _ := newCursorTestManager(t)
		var open atomic.Bool
		var calls atomic.Int32
		options := schedule.DefaultOptions()
		options.CatchUp = schedule.CatchUp{Window: 30 * time.Second, Max: 1}
		options.When = func(context.Context, schedule.Invocation) (bool, error) { return open.Load(), nil }
		registry, err := schedule.NewRegistry(every(t, "cursor", func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }, options))
		if err != nil {
			t.Fatal(err)
		}
		run := func() []schedule.Record {
			config := schedule.DefaultConfig("default")
			config.Clock, config.Wake = testkit.NewClock(interruptedAt), make(chan struct{})
			scheduler, err := schedule.New(manager, registry, config)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- scheduler.Run(t.Context()) }()
			synctest.Wait()
			if err := scheduler.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			return scheduler.Snapshot().History
		}
		if history := run(); len(history) != 1 || history[0].Reason != schedule.Filtered {
			t.Fatalf("the occurrence was not refused: %+v", history)
		}
		open.Store(true)
		if history := run(); len(history) != 0 || calls.Load() != 0 {
			t.Fatalf("the refused occurrence was offered again: calls=%d history=%+v", calls.Load(), history)
		}
	})
}
