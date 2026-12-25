package schedule_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

func TestConcurrencyAndHistoryAreBoundedUntilActualExit(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	var declarations []schedule.Declaration
	for _, id := range []schedule.ID{"first", "second", "third"} {
		declarations = append(declarations, every(t, id, func(context.Context, schedule.Invocation) error { calls.Add(1); <-release; return nil }))
	}
	f := configuredFixture(t, func(c *schedule.Config) { c.Concurrency = 1; c.MaxHistory = 2; c.CapacityWait = 0 }, declarations...)
	f.start(t)
	f.advance(time.Minute)
	waitFor(t, func() bool { return calls.Load() == 1 && len(f.scheduler.Snapshot().History) == 2 })
	snapshot := f.scheduler.Snapshot()
	if snapshot.Active != 1 {
		t.Fatal("running callback does not own its slot")
	}
	for _, record := range snapshot.History {
		if record.Reason != schedule.CapacityReached {
			t.Fatal("capacity did not skip excess work")
		}
	}
	release <- struct{}{}
	waitFor(t, func() bool { return f.scheduler.Snapshot().Active == 0 })
	snapshot = f.scheduler.Snapshot()
	if len(snapshot.History) != 2 || snapshot.History[1].State != schedule.Succeeded || calls.Load() != 1 {
		t.Fatal("terminal result was lost after admission history eviction")
	}
}

func TestSchedulerDoesNotRetainCallerContextValues(t *testing.T) {
	type privateKey struct{}
	checked := make(chan bool, 1)
	f := newFixture(t, every(t, "context", func(ctx context.Context, _ schedule.Invocation) error {
		checked <- ctx.Value(privateKey{}) == nil
		return nil
	}))
	f.startContext(t, context.WithValue(t.Context(), privateKey{}, "request data"))
	f.advance(time.Minute)
	select {
	case ok := <-checked:
		if !ok {
			t.Fatal("request values leaked into schedule")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not run")
	}
}

func TestClosedWakeTerminatesOwnedRuntime(t *testing.T) {
	f := newFixture(t, every(t, "wake", func(context.Context, schedule.Invocation) error { return nil }))
	done := make(chan error, 1)
	go func() { done <- f.scheduler.Run(t.Context()) }()
	waitFor(t, func() bool { return f.scheduler.Snapshot().Leader })
	close(f.wake)
	select {
	case err := <-done:
		if !errors.Is(err, fault.Closed) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("closed wake channel caused a busy loop")
	}
	select {
	case <-f.scheduler.Done():
	default:
		t.Fatal("runtime returned before owned drain")
	}
}

// A due occurrence that finds every slot busy waits up to CapacityWait for one
// to free before it is skipped as CapacityReached.
func TestCapacityWaitAdmitsWhenSlotFreesThenSkips(t *testing.T) {
	synctest.Test(t, testCapacityWaitAdmitsWhenSlotFreesThenSkips)
}

func testCapacityWaitAdmitsWhenSlotFreesThenSkips(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	f := configuredFixture(t, func(c *schedule.Config) { c.Concurrency = 1; c.CapacityWait = 30 * time.Second },
		every(t, "blocker", func(context.Context, schedule.Invocation) error { calls.Add(1); <-release; return nil }))
	capacitySkipped := func() bool {
		for _, record := range f.scheduler.Snapshot().History {
			if record.Reason == schedule.CapacityReached {
				return true
			}
		}
		return false
	}
	f.start(t)
	f.advance(time.Minute)
	waitFor(t, func() bool { return calls.Load() == 1 })
	// The next occurrence is due while the only slot is held: it waits.
	f.advance(time.Minute)
	// Wait for the tick to finish without queuing extra wakes: a queued wake
	// could immediately admit the next occurrence as the first slot is freed.
	synctest.Wait()
	release <- struct{}{}
	synctest.Wait()
	waitFor(t, func() bool { return f.scheduler.Snapshot().Active == 0 })
	f.advance(time.Millisecond)
	waitFor(t, func() bool { return calls.Load() == 2 })
	if capacitySkipped() {
		t.Fatal("occurrence skipped although a slot freed within CapacityWait")
	}
	// The following occurrence waits past CapacityWait and is then skipped.
	f.advance(time.Minute)
	synctest.Wait()
	f.advance(31 * time.Second)
	waitFor(t, capacitySkipped)
	if calls.Load() != 2 {
		t.Fatal("capacity-skipped occurrence ran")
	}
}

// An occurrence that waited for capacity when maintenance began is bounded by
// Grace again when admission resumes.
func TestMaintenancePauseEndsCapacityWait(t *testing.T) {
	synctest.Test(t, testMaintenancePauseEndsCapacityWait)
}

func testMaintenancePauseEndsCapacityWait(t *testing.T) {
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var calls atomic.Int32
	daily := func(id schedule.ID, minute int, handler schedule.Handler) schedule.Declaration {
		spec, err := schedule.IntervalFrom(24*time.Hour, time.Date(2026, 9, 16, 0, minute, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		declaration, err := schedule.Define(id, spec, handler, schedule.DefaultOptions())
		if err != nil {
			t.Fatal(err)
		}
		return declaration
	}
	f := configuredFixture(t, func(c *schedule.Config) { c.Concurrency = 1 },
		daily("blocker", 1, func(context.Context, schedule.Invocation) error { <-release; return nil }),
		daily("waiter", 2, func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }))
	gate := &maintenance.Gate{}
	f.startContext(t, maintenance.WithContext(t.Context(), gate))
	f.advance(time.Minute)
	synctest.Wait()
	// The waiter is due while the only slot is held.
	f.advance(time.Minute)
	synctest.Wait()
	if err := gate.Set(true); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Hour)
	synctest.Wait()
	unblock()
	synctest.Wait()
	if err := gate.Set(false); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Millisecond)
	synctest.Wait()
	history := f.scheduler.Snapshot().History
	if calls.Load() != 0 || len(history) != 2 || history[1].Invocation.Schedule != "waiter" ||
		history[1].State != schedule.Skipped || history[1].Reason != schedule.Missed {
		t.Fatalf("stale occurrence was not missed: calls=%d history=%+v", calls.Load(), history)
	}
}

// An occurrence that maintenance held back runs late only within the window.
func TestCatchUpAfterMaintenanceDropsOccurrencesOlderThanTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		daily, err := schedule.IntervalFrom(24*time.Hour, time.Date(2026, 9, 16, 0, 1, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		options := schedule.DefaultOptions()
		options.CatchUp = schedule.CatchUp{Window: time.Hour, Max: 1}
		var calls atomic.Int32
		declaration, err := schedule.Define("daily", daily, func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }, options)
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			paused time.Duration
			calls  int32
		}{{30 * time.Minute, 1}, {12 * time.Hour, 0}} {
			calls.Store(0)
			gate := &maintenance.Gate{}
			f := newFixture(t, declaration)
			f.startContext(t, maintenance.WithContext(t.Context(), gate))
			if err := gate.Set(true); err != nil {
				t.Fatal(err)
			}
			f.advance(test.paused)
			synctest.Wait()
			if err := gate.Set(false); err != nil {
				t.Fatal(err)
			}
			f.advance(time.Millisecond)
			synctest.Wait()
			if calls.Load() != test.calls {
				t.Error("wrong number of late runs after maintenance", test.paused, calls.Load())
			}
		}
	})
}
