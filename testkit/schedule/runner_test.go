package schedule_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/testkit"
	scheduletest "github.com/weiloon1234/Foundry-Go/testkit/schedule"
)

const reportID schedule.ID = "reports.hourly"

// noon is 30 minutes after an occurrence of the hourly schedule.
var noon = time.Date(2026, 9, 16, 12, 30, 0, 0, time.UTC)

func hour(hour int) time.Time { return time.Date(2026, 9, 16, hour, 0, 0, 0, time.UTC) }

func hourly(t *testing.T, handler schedule.Handler, change func(*schedule.Options)) schedule.Declaration {
	t.Helper()
	calendar, err := schedule.NewCalendar("UTC")
	if err != nil {
		t.Fatal(err)
	}
	declaration, err := calendar.Hourly(reportID, handler)
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		options := declaration.Options()
		change(&options)
		if declaration, err = declaration.With(options); err != nil {
			t.Fatal(err)
		}
	}
	return declaration
}

// failingTest records Fatalf and ends the calling goroutine, as a real test does.
type failingTest struct {
	testing.TB
	message string

	mu     sync.Mutex
	output bytes.Buffer
}

func (t *failingTest) Helper()           {}
func (t *failingTest) Output() io.Writer { return t }
func (t *failingTest) Write(line []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.output.Write(line)
}
func (t *failingTest) written() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.output.String()
}
func (t *failingTest) Fatal(args ...any) {
	t.message = fmt.Sprint(args...)
	runtime.Goexit()
}
func (t *failingTest) Fatalf(format string, args ...any) { t.Fatal(fmt.Sprintf(format, args...)) }

// failure runs call and returns the failure that it ended with.
func failure(recorder *failingTest, call func()) string {
	recorder.message = ""
	done := make(chan struct{})
	go func() { defer close(done); call() }()
	<-done
	return recorder.message
}

func TestRunnerRunsEachOccurrenceTheClockReaches(t *testing.T) {
	var due []time.Time
	report := hourly(t, func(_ context.Context, invocation schedule.Invocation) error {
		due = append(due, invocation.IntendedAt)
		return nil
	}, nil)
	run := scheduletest.Start(t, noon, report)
	run.AdvanceTo(hour(13).Add(-time.Nanosecond))
	if history := run.Scheduler.Snapshot().History; len(history) != 0 {
		t.Fatal("an occurrence ran early", history)
	}
	run.AdvanceTo(hour(13))
	if record := run.AwaitState(reportID, hour(13), schedule.Succeeded); !record.Invocation.IntendedAt.Equal(hour(13)) {
		t.Fatal("another occurrence was returned", record)
	}
	run.AdvanceTo(hour(14))
	run.AwaitState(reportID, hour(14), schedule.Succeeded)
	if len(due) != 2 || !due[0].Equal(hour(13)) || !due[1].Equal(hour(14)) {
		t.Fatal("wrong occurrences", due)
	}
}

// AdvanceTo returns only after the scheduler decided, so what did not run can be
// asserted without a wait.
func TestRunnerSkipsWhatAJumpLeavesBehind(t *testing.T) {
	calls := 0
	run := scheduletest.Start(t, noon, hourly(t, func(context.Context, schedule.Invocation) error { calls++; return nil }, nil))
	run.AdvanceTo(hour(15).Add(30 * time.Minute))
	if record := run.AwaitState(reportID, hour(13), schedule.Skipped); record.Reason != schedule.Missed {
		t.Fatal(record.Reason)
	}
	if calls != 0 {
		t.Fatal("a missed occurrence ran")
	}
	run.AdvanceTo(hour(18))
	run.AwaitState(reportID, hour(16), schedule.Skipped)
	run.AwaitState(reportID, hour(18), schedule.Succeeded)
	if history := run.Scheduler.Snapshot().History; len(history) != 3 {
		t.Fatal("an occurrence between two steps left a record", history)
	}
}

// After the first step the pending occurrence is one that the option leaves out. The
// next one that it admits must still get its turn.
func TestRunnerRunsTheOccurrenceAfterOnesThatAnOptionLeavesOut(t *testing.T) {
	calendar, err := schedule.NewCalendar("UTC")
	if err != nil {
		t.Fatal(err)
	}
	succeed := func(context.Context, schedule.Invocation) error { return nil }
	daily, err := calendar.DailyAt(reportID, "09:00", succeed)
	if err != nil {
		t.Fatal(err)
	}
	options := daily.Options()
	options.Days = schedule.Weekdays()
	weekdays, err := daily.With(options)
	if err != nil {
		t.Fatal(err)
	}
	monthEnd, err := calendar.LastDayOfMonthAt(reportID, "09:00", succeed)
	if err != nil {
		t.Fatal(err)
	}
	from, err := temporal.ParseTime("09:00:00")
	if err != nil {
		t.Fatal(err)
	}
	to, err := temporal.ParseTime("17:00:00")
	if err != nil {
		t.Fatal(err)
	}
	officeHours := hourly(t, succeed, func(options *schedule.Options) { options.Between = schedule.Between(from, to) })
	at := func(month time.Month, day, hour int) time.Time {
		return time.Date(2026, month, day, hour, 0, 0, 0, time.UTC)
	}
	for name, test := range map[string]struct {
		declaration schedule.Declaration
		due         []time.Time
	}{
		"Friday to Monday":    {weekdays, []time.Time{at(9, 18, 9), at(9, 21, 9)}},
		"month end":           {monthEnd, []time.Time{at(9, 30, 9), at(10, 31, 9)}},
		"evening to next day": {officeHours, []time.Time{at(9, 18, 16), at(9, 19, 9)}},
	} {
		t.Run(name, func(t *testing.T) {
			run := scheduletest.Start(t, noon, test.declaration)
			for _, due := range test.due {
				run.AdvanceTo(due)
				run.AwaitState(reportID, due, schedule.Succeeded)
			}
		})
	}
}

func TestRunnerCatchesUpAndHoldsBackAnOverlap(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	overlap := hourly(t, func(context.Context, schedule.Invocation) error {
		entered <- struct{}{}
		<-release
		return nil
	}, func(options *schedule.Options) { options.WithoutOverlap = true })
	run := scheduletest.Start(t, noon, overlap)
	run.AdvanceTo(hour(13))
	<-entered
	run.AwaitState(reportID, hour(13), schedule.Running)
	run.AdvanceTo(hour(14))
	if record := run.AwaitState(reportID, hour(14), schedule.Skipped); record.Reason != schedule.OverlapBusy {
		t.Fatal(record.Reason)
	}
	close(release)
	run.AwaitState(reportID, hour(13), schedule.Succeeded)

	caughtUp := hourly(t, func(context.Context, schedule.Invocation) error { return nil }, func(options *schedule.Options) {
		options.CatchUp = schedule.CatchUp{Window: 4 * time.Hour, Max: 4}
	})
	run = scheduletest.Start(t, noon, caughtUp)
	run.AdvanceTo(hour(15).Add(30 * time.Minute))
	for _, missed := range []int{13, 14, 15} {
		run.AwaitState(reportID, hour(missed), schedule.Succeeded)
	}
}

// One step is one catch-up: the newest occurrence is the one at the new time, and no
// earlier one runs beside it or holds it back as an overlap.
func TestRunnerCatchesUpOnTheOccurrenceItReaches(t *testing.T) {
	latest := hourly(t, func(ctx context.Context, invocation schedule.Invocation) error {
		if invocation.IntendedAt.Equal(hour(12)) {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}, func(options *schedule.Options) {
		options.WithoutOverlap = true
		options.CatchUp = schedule.CatchUp{Window: 4 * time.Hour, Max: 1}
	})
	run := scheduletest.Start(t, noon, latest)
	run.AwaitState(reportID, hour(12), schedule.Succeeded)
	run.AdvanceTo(hour(15))
	run.AwaitState(reportID, hour(15), schedule.Running)

	calendar, err := schedule.NewCalendar("UTC")
	if err != nil {
		t.Fatal(err)
	}
	live, err := calendar.Hourly("reports.live", func(context.Context, schedule.Invocation) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	run = scheduletest.Start(t, noon, latest, live)
	run.AwaitState(reportID, hour(12), schedule.Succeeded)
	run.AdvanceTo(hour(15))
	run.AwaitState(reportID, hour(14), schedule.Running)
	run.AwaitState(reportID, hour(15), schedule.Skipped)
	run.AwaitState("reports.live", hour(15), schedule.Succeeded)
}

// The clock stands still between two steps, so an occurrence that waited for a
// limit of the production configuration would never be decided. 1,000 of the
// 1,440 occurrences of a day are due here, at the start and after a step.
func TestRunnerDecidesOnEveryOccurrenceThatIsDue(t *testing.T) {
	calendar, err := schedule.NewCalendar("UTC")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	every, err := calendar.EveryMinute(reportID, func(ctx context.Context, _ schedule.Invocation) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	options := every.Options()
	options.CatchUp = schedule.CatchUp{Window: 24 * time.Hour, Max: 1000}
	if every, err = every.With(options); err != nil {
		t.Fatal(err)
	}
	decided := func(run *scheduletest.Runner, want int) {
		t.Helper()
		running := 0
		for _, record := range run.Scheduler.Snapshot().History {
			if record.State == schedule.Running {
				running++
			}
		}
		if running != want {
			t.Fatalf("%d occurrences run, want %d", running, want)
		}
	}
	run := scheduletest.Start(t, noon, every)
	decided(run, 1000)
	tomorrow := noon.AddDate(0, 0, 1)
	run.AdvanceTo(tomorrow)
	decided(run, 2000)
	close(release)
	for _, due := range []time.Time{noon.Add(-999 * time.Minute), noon, tomorrow.Add(-999 * time.Minute), tomorrow} {
		run.AwaitState(reportID, due, schedule.Succeeded)
	}
}

func TestRunnerStartsAtTheTimeOfAnOccurrence(t *testing.T) {
	succeed := func(context.Context, schedule.Invocation) error { return nil }
	run := scheduletest.Start(t, hour(13), hourly(t, succeed, nil))
	run.AdvanceTo(hour(13).Add(time.Minute))
	if history := run.Scheduler.Snapshot().History; len(history) != 0 {
		t.Fatal("the occurrence at the start ran", history)
	}
	run = scheduletest.Start(t, hour(13), hourly(t, succeed, func(options *schedule.Options) {
		options.CatchUp = schedule.CatchUp{Window: 90 * time.Minute, Max: 4}
	}))
	run.AwaitState(reportID, hour(12), schedule.Succeeded)
	run.AwaitState(reportID, hour(13), schedule.Succeeded)
}

// The failure must name the state, so nobody has to run the test again to see it.
func TestRunnerFailuresNameTheState(t *testing.T) {
	recorder := &failingTest{TB: t}
	broken := hourly(t, func(context.Context, schedule.Invocation) error { return errors.New("private detail") }, nil)
	run := scheduletest.Start(recorder, noon, broken)
	run.AdvanceTo(hour(13))
	want := "reports.hourly at 2026-09-16T13:00:00Z is failed, want succeeded; records [2026-09-16T13:00:00Z failed (handler_failed)], next 2026-09-16T14:00:00Z"
	if got := failure(recorder, func() { run.AwaitState(reportID, hour(13), schedule.Succeeded) }); got != want {
		t.Fatal(got)
	}
	want = "reports.hourly at 2026-09-16T15:00:00Z is not recorded, want succeeded; records [2026-09-16T13:00:00Z failed (handler_failed)], next 2026-09-16T14:00:00Z"
	if got := failure(recorder, func() { run.AwaitState(reportID, hour(15), schedule.Succeeded) }); got != want {
		t.Fatal(got)
	}
	if got := failure(recorder, func() { run.AwaitState("reports.daily", hour(13), schedule.Succeeded) }); got != "the test scheduler has no schedule reports.daily" {
		t.Fatal(got)
	}
	if got := failure(recorder, func() { run.AdvanceTo(noon) }); got != "the test clock cannot go back from 2026-09-16T13:00:00Z to 2026-09-16T12:30:00Z" {
		t.Fatal(got)
	}
	testkit.Eventually(t, 10*time.Second, func() error {
		if output := recorder.written(); !strings.Contains(output, `"schedule invocation failed"`) || strings.Contains(output, "private detail") {
			return errors.New("the scheduler log is missing or shows the error text: " + output)
		}
		return nil
	})

	elsewhere := hourly(t, func(context.Context, schedule.Invocation) error { return nil }, func(options *schedule.Options) {
		options.Environments = []string{"production"}
	})
	run = scheduletest.Start(recorder, noon, elsewhere)
	run.AdvanceTo(hour(13))
	if got := failure(recorder, func() { run.AwaitState(reportID, hour(13), schedule.Succeeded) }); !strings.Contains(got, "never runs here: its Options.Environments") {
		t.Fatal(got)
	}
}

func TestRunnerWorksWithAFakeClockForTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck := hourly(t, func(ctx context.Context, _ schedule.Invocation) error { <-ctx.Done(); return ctx.Err() }, func(options *schedule.Options) {
			options.Timeout = 5 * time.Second
		})
		run := scheduletest.Start(t, noon, stuck)
		run.AdvanceTo(hour(13))
		if record := run.AwaitState(reportID, hour(13), schedule.Failed); record.Reason != schedule.TimedOut {
			t.Fatal(record.Reason)
		}
	})
}
