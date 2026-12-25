// Package schedule runs schedules in a test at times the test chooses, through
// the production scheduler with its overlap, missed-run and calendar rules.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// limit bounds each wait of a Runner in real time.
const limit = 10 * time.Second

// Runner owns one running scheduler whose clock moves only with AdvanceTo.
type Runner struct {
	// Scheduler is the production scheduler, for RunNow, Describe and Snapshot.
	Scheduler *schedule.Scheduler

	t       testing.TB
	clock   *testkit.Clock
	wake    chan struct{}
	stops   bool // AdvanceTo stops just before the new time, for a schedule without CatchUp
	stopped chan struct{}
	err     error // set before stopped closes
}

// Start runs declarations in a scheduler of its own, with leases in memory and a
// clock that stands at from, until the test ends. Its log appears with a failing
// test. As in production, an occurrence at from itself does not run, except for a
// schedule with CatchUp: it first catches up on the newest occurrences of its
// window, at most Max, up to and including from. Unlike in production, no
// occurrence waits for a free slot or is skipped as schedule.CapacityReached.
//
// Example:
//
//	run := scheduletest.Start(t, time.Date(2026, 9, 16, 12, 30, 0, 0, time.UTC), pruning)
//	at := time.Date(2026, 9, 16, 13, 0, 0, 0, time.UTC)
//	run.AdvanceTo(at)
//	run.AwaitState(pruning.ID(), at, schedule.Succeeded)
func Start(t testing.TB, from time.Time, declarations ...schedule.Declaration) *Runner {
	t.Helper()
	registry, err := schedule.NewRegistry(declarations...)
	if err != nil {
		t.Fatalf("register test schedules: %v", err)
	}
	// Leadership and one overlap lease for each schedule.
	backend, err := memory.New(len(declarations) + 1)
	if err != nil {
		t.Fatalf("create test lease backend: %v", err)
	}
	t.Cleanup(func() {
		if err := backend.Close(); err != nil {
			t.Errorf("close test lease backend: %v", err)
		}
	})
	manager, err := lease.NewManager(backend, lease.DefaultConfig(testkit.Namespace(t)))
	if err != nil {
		t.Fatalf("create test lease manager: %v", err)
	}
	run := &Runner{t: t, clock: testkit.NewClock(from), wake: make(chan struct{}), stopped: make(chan struct{})}
	run.stops = slices.ContainsFunc(declarations, func(d schedule.Declaration) bool { return d.Options().CatchUp.Window == 0 })
	config := schedule.DefaultConfig("test")
	config.Clock, config.Wake, config.Logger = run.clock, run.wake, slog.New(testkit.LogHandler(t))
	// The clock stands still between two steps, so an occurrence that waits for a
	// free slot or for the next tick would never be decided. 4096 is the most that a
	// scheduler accepts, and the history has room for all of one step.
	config.Concurrency, config.MaxPerTick, config.MaxHistory = 4096, 4096, 8192
	run.Scheduler, err = schedule.New(manager, registry, config)
	if err != nil {
		t.Fatalf("create test scheduler: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		if err := run.Scheduler.Stop(ctx); err != nil {
			t.Errorf("a scheduled run did not end %s after its context: %v", limit, err)
			return
		}
		if err := manager.Close(ctx); err != nil {
			t.Errorf("close test lease manager: %v", err)
		}
	})
	go func() {
		defer close(run.stopped)
		run.err = run.Scheduler.Run(t.Context())
	}()
	run.tick()
	return run
}

// AdvanceTo moves the clock to at and returns when the scheduler has decided on
// every occurrence up to then: it runs, is skipped with a reason, or was passed by
// a long step and leaves no record. A run continues in the background; wait for its
// end with AwaitState.
//
// The occurrence at the new time gets its turn after a step of any length. Those
// before it pass as during a pause of the whole process. Per schedule only the first
// one can leave a record: it is skipped as schedule.Missed when it is more than one
// second old. A time that Days, Between or LastDayOfMonth leaves out counts as the
// first one too, and leaves no record. So advance to each occurrence that has to run
// in turn.
//
// A schedule with CatchUp catches up instead, on at most Max occurrences with the
// one at the new time among them. Test it in a Runner of its own: beside a schedule
// without CatchUp it catches up just before the new time, and the occurrence at the
// new time comes on top.
func (r *Runner) AdvanceTo(at time.Time) {
	r.t.Helper()
	now := r.clock.Now()
	if at.Before(now) {
		r.t.Fatalf("the test clock cannot go back from %s to %s", stamp(now), stamp(at))
	}
	// Without CatchUp the scheduler decides only on the pending occurrence, also when
	// Days, Between or LastDayOfMonth leaves it out, and goes on after its present
	// time. This stop lets it do so before an occurrence at the new time.
	if before := at.Add(-time.Nanosecond); r.stops && before.After(now) {
		r.moveTo(before)
	}
	r.moveTo(at)
}

func (r *Runner) moveTo(at time.Time) {
	r.t.Helper()
	r.clock.Set(at)
	r.tick()
	// The scheduler takes a second signal only after it has finished the first.
	r.tick()
}

func (r *Runner) tick() {
	r.t.Helper()
	select {
	case r.wake <- struct{}{}:
	case <-r.stopped:
		r.t.Fatalf("the test scheduler stopped: %v", r.err)
	case <-time.After(limit):
		r.t.Fatalf("the test scheduler did not react within %s", limit)
	}
}

// AwaitState waits until the occurrence of schedule id that was due at the given
// time reaches want, and returns its record; Record.Reason tells why it failed or
// was skipped. It fails after ten seconds, and at once when the occurrence ended in
// another state or when the scheduler has no record of it: the clock is not there
// yet, a longer step passed it, or a calendar option such as Days leaves it out.
// The failure lists the records of the schedule and its next occurrence, in UTC.
func (r *Runner) AwaitState(id schedule.ID, due time.Time, want schedule.State) schedule.Record {
	r.t.Helper()
	schedules := r.Scheduler.Snapshot().Schedules
	index := slices.IndexFunc(schedules, func(status schedule.ScheduleStatus) bool { return status.ID == id })
	if index < 0 {
		r.t.Fatalf("the test scheduler has no schedule %s", id)
	}
	if !schedules[index].Enabled {
		r.t.Fatalf("%s never runs here: its Options.Environments name other environments; start it without them", id)
	}
	var record schedule.Record
	testkit.Eventually(r.t, limit, func() error {
		r.t.Helper()
		snapshot := r.Scheduler.Snapshot()
		var records []string
		state := schedule.State("not recorded")
		for _, item := range snapshot.History {
			if item.Invocation.Schedule != id {
				continue
			}
			records = append(records, describe(item))
			if item.Invocation.IntendedAt.Equal(due) {
				record, state = item, item.State
			}
		}
		if state == want {
			return nil
		}
		text := fmt.Sprintf("%s at %s is %s, want %s; records [%s], next %s", id, stamp(due), state, want, strings.Join(records, ", "), stamp(snapshot.Schedules[index].Next))
		if state != schedule.Running {
			r.t.Fatal(text)
		}
		return errors.New(text)
	})
	return record
}

func describe(record schedule.Record) string {
	text := stamp(record.Invocation.IntendedAt) + " " + string(record.State)
	if record.Reason != schedule.NoReason {
		text += " (" + string(record.Reason) + ")"
	}
	return text
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
