package schedule_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
	"github.com/weiloon1234/Foundry-Go/schedule"
	schedulecommand "github.com/weiloon1234/Foundry-Go/schedule/command"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

func wallTime(t *testing.T, text string) temporal.Time {
	t.Helper()
	at, err := temporal.ParseTime(text)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// Calendar filters narrow the spec silently: filtered occurrences leave no
// history and use no execution slot.
func TestCalendarFiltersSkipOccurrencesSilently(t *testing.T) {
	var calls atomic.Int32
	options := schedule.DefaultOptions()
	// The fixture clock starts on Wednesday 2026-09-16 at 00:00 UTC.
	options.Days = []time.Weekday{time.Thursday}
	options.Between = schedule.UnlessBetween(wallTime(t, "00:00:00"), wallTime(t, "00:05:00"))
	f := newFixture(t, every(t, "filtered", func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }, options))
	// step advances the clock and returns after the scheduler finished a tick at
	// that time: the third wake is buffered only once the second was consumed,
	// which happens after the tick for the first.
	step := func(d time.Duration) { f.advance(d); f.wake <- struct{}{}; f.wake <- struct{}{} }
	f.start(t)
	waitFor(t, func() bool { return f.scheduler.Snapshot().Leader })
	step(time.Minute)     // Wednesday 00:01: wrong day.
	step(24 * time.Hour)  // Thursday 00:01: the pending Wednesday 00:02 is filtered.
	step(time.Minute)     // Thursday 00:02: inside the excluded window.
	step(4 * time.Minute) // Thursday 00:06: the pending 00:03 is still excluded.
	if calls.Load() != 0 || len(f.scheduler.Snapshot().History) != 0 {
		t.Fatal("filtered occurrence ran or was recorded", calls.Load())
	}
	f.advance(time.Minute) // Thursday 00:07 runs.
	waitFor(t, func() bool { return calls.Load() == 1 })
}

// Guide (docs/guides/scheduler.md:70): a filtered occurrence "advances the schedule
// silently, like a time the spec never produced". With catch-up Max=1 the most recent
// occurrence that the spec produced inside the window must run, so an excluded
// 00:02 must not displace the eligible 00:01.
func TestCalendarFilterDoesNotDisplaceEligibleCatchUpOccurrence(t *testing.T) {
	occurrences := make(chan schedule.Invocation, 4)
	options := schedule.DefaultOptions()
	options.Between = schedule.Between(wallTime(t, "00:00:00"), wallTime(t, "00:02:00"))
	options.CatchUp = schedule.CatchUp{Window: 2 * time.Minute, Max: 1}
	f := newFixture(t, every(t, "filtered.catchup", func(_ context.Context, invocation schedule.Invocation) error {
		occurrences <- invocation
		return nil
	}, options))
	// The fixture clock starts at 00:00 UTC; the scheduler starts at 00:02.
	f.clock.Advance(2 * time.Minute)
	f.start(t)
	want := time.Date(2026, 9, 16, 0, 3, 0, 0, time.UTC)
	waitFor(t, func() bool {
		schedules := f.scheduler.Snapshot().Schedules
		return len(schedules) == 1 && schedules[0].Next.Equal(want)
	})
	select {
	case invocation := <-occurrences:
		if !invocation.IntendedAt.Equal(time.Date(2026, 9, 16, 0, 1, 0, 0, time.UTC)) {
			t.Fatal("catch-up ran the wrong occurrence", invocation.IntendedAt)
		}
	case <-time.After(time.Second):
		t.Fatal("the eligible 00:01 occurrence was lost: the excluded 00:02 displaced it from catch-up")
	}
}

func TestCalendarFilterAppliesToDenseCatchUpTail(t *testing.T) {
	occurrences := make(chan schedule.Invocation, 1)
	declaration, err := schedule.Every("filtered.dense", time.Millisecond, func(_ context.Context, invocation schedule.Invocation) error {
		occurrences <- invocation
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	options := schedule.DefaultOptions()
	options.Between = schedule.Between(wallTime(t, "00:00:00"), wallTime(t, "00:00:12"))
	options.CatchUp = schedule.CatchUp{Window: 30 * time.Second, Max: 1}
	declaration, err = declaration.With(options)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, declaration)
	start := f.clock.Now()
	f.clock.Advance(30 * time.Second)
	f.start(t)
	select {
	case invocation := <-occurrences:
		want := start.Add(12*time.Second - time.Millisecond)
		if !invocation.IntendedAt.Equal(want) {
			t.Fatal("catch-up ran the wrong occurrence", invocation.IntendedAt, want)
		}
	case <-time.After(time.Second):
		t.Fatal("the dense filtered tail hid the last eligible occurrence")
	}
}

func TestWhenPredicateRecordsFilteredSkip(t *testing.T) {
	var calls atomic.Int32
	allow := atomic.Bool{}
	options := schedule.DefaultOptions()
	options.When = func(context.Context, schedule.Invocation) (bool, error) { return allow.Load(), nil }
	f := newFixture(t, every(t, "predicate", func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }, options))
	f.start(t)
	f.advance(time.Minute)
	waitFor(t, func() bool { h := f.scheduler.Snapshot().History; return len(h) == 1 && h[0].State == schedule.Skipped })
	if record := f.scheduler.Snapshot().History[0]; record.Reason != schedule.Filtered || calls.Load() != 0 {
		t.Fatal("declined predicate did not skip", record.Reason)
	}
	allow.Store(true)
	f.advance(time.Minute)
	waitFor(t, func() bool { return calls.Load() == 1 })
}

func TestLastDayOfMonthAndEveryMinuteHelpers(t *testing.T) {
	handler := func(context.Context, schedule.Invocation) error { return nil }
	last, err := schedule.LastDayOfMonthAt("month.close", "23:30", time.UTC, handler)
	if err != nil || !last.Options().LastDayOfMonth {
		t.Fatal(err)
	}
	five, err := schedule.EveryFiveMinutes("five", time.UTC, handler)
	if err != nil {
		t.Fatal(err)
	}
	next, err := five.Spec().Next(time.Date(2026, 9, 16, 0, 2, 0, 0, time.UTC))
	if err != nil || !next.Equal(time.Date(2026, 9, 16, 0, 5, 0, 0, time.UTC)) {
		t.Fatal("five-minute boundary", next, err)
	}
	for _, invalid := range []schedule.Options{
		{Timeout: time.Minute, OverlapTTL: time.Second, Days: []time.Weekday{time.Monday, time.Monday}},
		{Timeout: time.Minute, OverlapTTL: time.Second, Between: schedule.Between(wallTime(t, "09:00:00"), wallTime(t, "09:00:00"))},
	} {
		if _, err := last.With(invalid); !errors.Is(err, fault.Invalid) {
			t.Fatal("invalid filter accepted", err)
		}
	}
}

func TestScheduleTestCommandRunsOneScheduleNow(t *testing.T) {
	var calls atomic.Int32
	f := newFixture(t,
		every(t, "reports.daily", func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }),
		every(t, "reports.broken", func(context.Context, schedule.Invocation) error { return errors.New("private failure") }))
	run := func(args ...string) (string, error) {
		t.Helper()
		command, err := schedulecommand.Parse(args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		err = command.Run(t.Context(), f.scheduler, &output)
		return output.String(), err
	}
	if out, err := run("schedule", "test", "--id", "reports.daily", "--format", "json"); err != nil || !strings.Contains(out, `"state":"succeeded"`) || calls.Load() != 1 {
		t.Fatal("schedule test did not run the handler", out, err)
	}
	out, err := run("schedule", "test", "--id", "reports.broken")
	if err == nil || !strings.Contains(out, "failed") || strings.Contains(out, "private") {
		t.Fatal("failed test run was not reported safely", out, err)
	}
	if _, err := f.scheduler.RunNow(t.Context(), "reports.absent"); !errors.Is(err, fault.Missing) {
		t.Fatal("unknown schedule ran", err)
	}
	if _, err := schedulecommand.Parse([]string{"schedule", "test"}, io.Discard); err == nil {
		t.Fatal("missing --id accepted")
	}
}

// Guide (docs/guides/scheduler.md:123,172-176): overlap protection applies to
// RunNow and the overlap lease "continue[s] renewing until actual callback exit,
// including after timeout/cancellation". Cancelling a manual run's caller must
// not admit an overlapping invocation while its handler is still active.
func TestRunNowOverlapProtectionHoldsAfterCallerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, _ := newCursorTestManager(t)
		entered := make(chan struct{}, 4)
		release := make(chan struct{})
		var calls atomic.Int32
		options := schedule.DefaultOptions()
		options.WithoutOverlap = true
		declaration := every(t, "manual.overlap", func(context.Context, schedule.Invocation) error {
			calls.Add(1)
			entered <- struct{}{}
			<-release // deliberately ignores cancellation: the handler stays active
			return nil
		}, options)
		registry, err := schedule.NewRegistry(declaration)
		if err != nil {
			t.Fatal(err)
		}
		scheduler, err := schedule.New(manager, registry, schedule.DefaultConfig("default"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		first := make(chan schedule.Record, 1)
		go func() { record, _ := scheduler.RunNow(ctx, "manual.overlap"); first <- record }()
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("first manual run did not enter its handler")
		}
		cancel()
		synctest.Wait() // let cancellation and guard cleanup settle; the handler is still running
		second := make(chan schedule.Record, 1)
		go func() { record, _ := scheduler.RunNow(context.Background(), "manual.overlap"); second <- record }()
		synctest.Wait()
		overlapped := calls.Load() != 1
		close(release) // unblocks any handler so the bubble can exit either way
		synctest.Wait()
		record := <-second
		if overlapped || record.State != schedule.Skipped || record.Reason != schedule.OverlapBusy {
			t.Fatalf("second manual run overlapped the active handler: state=%s reason=%s", record.State, record.Reason)
		}
		// A manual run holds no leadership, so its caller stopped it.
		if cancelled := <-first; cancelled.State != schedule.Cancelled || cancelled.Reason != schedule.Stopped {
			t.Fatalf("cancelled manual run: state=%s reason=%s", cancelled.State, cancelled.Reason)
		}
	})
}

// lostRenewal reports every renewal as no longer owned.
type lostRenewal struct{ *memory.Backend }

func (lostRenewal) LeaseRenew(context.Context, lease.Key, lease.Owner, time.Duration) (bool, error) {
	return false, nil
}

func TestRunNowReportsLostOverlapLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, err := memory.New(8)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		manager, err := lease.NewManager(lostRenewal{store}, lease.DefaultConfig(keyspace.Namespace{Application: "schedule", Environment: "test"}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = manager.Close(context.Background()) })
		options := schedule.DefaultOptions()
		options.WithoutOverlap = true
		registry, err := schedule.NewRegistry(every(t, "manual.lost", func(ctx context.Context, _ schedule.Invocation) error {
			<-ctx.Done()
			return ctx.Err()
		}, options))
		if err != nil {
			t.Fatal(err)
		}
		scheduler, err := schedule.New(manager, registry, schedule.DefaultConfig("default"))
		if err != nil {
			t.Fatal(err)
		}
		record, err := scheduler.RunNow(t.Context(), "manual.lost")
		if err != nil || record.State != schedule.Failed || record.Reason != schedule.OverlapLost {
			t.Fatalf("lost overlap lease: state=%s reason=%s err=%v", record.State, record.Reason, err)
		}
	})
}

type delayedOverlapReply struct {
	*memory.Backend
	acquiring chan context.Context
	reply     chan struct{}
	requests  atomic.Int32
}

func (b *delayedOverlapReply) LeaseAcquire(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	acquired, err := b.Backend.LeaseAcquire(ctx, key, owner, ttl)
	if b.requests.Add(1) == 1 {
		b.acquiring <- ctx
		<-b.reply
	}
	return acquired, err
}

func TestRunNowCancelsOverlapAcquisitionBeforeInvokingHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, err := memory.New(8)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		backend := &delayedOverlapReply{Backend: store, acquiring: make(chan context.Context, 1), reply: make(chan struct{})}
		manager, err := lease.NewManager(backend, lease.DefaultConfig(keyspace.Namespace{Application: "schedule", Environment: "test"}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = manager.Close(context.Background()) })
		var calls atomic.Int32
		handler := func(context.Context, schedule.Invocation) error { calls.Add(1); return nil }
		options := schedule.DefaultOptions()
		options.WithoutOverlap, options.Before = true, handler
		options.Failed = func(context.Context, schedule.Invocation, error) error { calls.Add(1); return nil }
		registry, err := schedule.NewRegistry(every(t, "cancel.acquire", handler, options))
		if err != nil {
			t.Fatal(err)
		}
		scheduler, err := schedule.New(manager, registry, schedule.DefaultConfig("default"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := scheduler.RunNow(ctx, "cancel.acquire"); done <- err }()
		probe := <-backend.acquiring
		cancel()
		synctest.Wait()
		cancelled := probe.Err()
		close(backend.reply)
		if err := <-done; !errors.Is(cancelled, context.Canceled) || !errors.Is(err, context.Canceled) || calls.Load() != 0 {
			t.Fatalf("cancelled acquisition reached a hook or lost cancellation: probe=%v run=%v calls=%d", cancelled, err, calls.Load())
		}
		if record, err := scheduler.RunNow(t.Context(), "cancel.acquire"); err != nil || record.State != schedule.Succeeded || calls.Load() != 2 {
			t.Fatalf("the cancelled acquisition still owns the overlap lease: record=%+v err=%v calls=%d", record, err, calls.Load())
		}
	})
}
