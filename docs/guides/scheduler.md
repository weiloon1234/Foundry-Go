# Scheduler kernel

<a id="agent-entry"></a>
## Agent entry

- [Declare timing](#recipe-declare-schedule)
- [Schedule a typed job](#recipe-schedule-job)
- [Test a schedule at a chosen time](#recipe-test-schedule)

## Overview

In configured applications, use `s.Calendar().DailyAt(id, "09:00", handler)` or
its `Cron`, `Hourly`, `Daily`, `Weekly` and `Monthly` helpers to inherit
`Settings.TimeZone`. `s.Calendar().In(zone)` returns an explicit override.
See [application timezones](application-timezone.md). The package-level calendar
functions accept an explicit location, and interval schedules measure elapsed time.

A configured application registers its declarations with
`builder.Schedules(func(s application.Services) ([]schedule.Declaration, error) { ... })`
and needs `scheduler.enabled` and `services.coordination.enabled`.

The [independent consumer](../../tests/fixtures/consumer/scheduling/)
demonstrates declarations, injected domain services and kernel assembly.

<a id="recipe-declare-schedule"></a>
## Declare timing once

`Reports` is the application service that builds the report, and `DailyReport` is the schedule's ID. Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `jobs`, `model`, `schedule`, `temporal`.

<!-- compiled-source: tests/fixtures/consumer/scheduling/reports.go#report-types -->
```go
const DailyReport schedule.ID = "reports.daily"

type Reports interface {
	BuildDaily(context.Context, time.Time) error
}
```

Declare the schedule from the service:

<!-- compiled-source: tests/fixtures/consumer/scheduling/reports.go#daily-schedule -->
```go
func ReportSchedule(reports Reports) (schedule.Declaration, error) {
	zone, err := temporal.ParseTimeZone("Asia/Kuala_Lumpur")
	if err != nil {
		return schedule.Declaration{}, err
	}
	return schedule.DailyAt(DailyReport, "03:00", zone, func(ctx context.Context, invocation schedule.Invocation) error {
		return reports.BuildDaily(ctx, invocation.IntendedAt)
	})
}
```

Handle returned errors. Declarations freeze timing/options; `With(options)` returns
another validated declaration. `NewRegistry` rejects duplicate IDs and invalid
handlers/configuration. Applications provide domain behavior; Foundry owns runtime.

`ParseCron` accepts five fields (minute first) or six (second first). Year fields,
embedded timezone prefixes and `@` directives are rejected. Locations must be
explicit; nil, empty and host-dependent `time.Local` are rejected. Resolve strings
with `temporal.ParseTimeZone`. Parsing uses
[robfig/cron](https://pkg.go.dev/github.com/robfig/cron/v3); Foundry owns execution.

`Cron`, `Every`, `Hourly`, `Daily`, `DailyAt`, `Weekly` (Monday) and `Monthly`
compose one `Spec`. `DailyAt` requires `HH:MM`. `Interval` aligns elapsed-time
periods to the UTC Unix epoch; `IntervalFrom` supplies an explicit first instant.
Periods and anchors require whole milliseconds, with periods between one
millisecond and 365 days. Handler duration/restarts do not cause drift.

`EveryMinute`, `EveryFiveMinutes`, `EveryTenMinutes`, `EveryFifteenMinutes` and
`EveryThirtyMinutes` run on local wall-clock minute boundaries in an explicit zone
(also on `Calendar`). `LastDayOfMonthAt(id, "HH:MM", zone, handler)` runs on the
last local day of each month.

Options narrow a declaration without new timing syntax. `Days` (for example
`schedule.Weekdays()` or `[]time.Weekday{time.Saturday, time.Sunday}`), `Between` (built with
`schedule.Between(from, to)` or `schedule.UnlessBetween(from, to)` from
`temporal.Time` values; a window wraps midnight when `from` is after `to`) and
`LastDayOfMonth` are evaluated in the spec's zone (UTC for intervals) at
admission. A filtered occurrence advances the schedule silently, like a time the
spec never produced: no history, log or execution slot. `When` is an owned
predicate evaluated immediately before the `Before` hook; `false` records the
occurrence as skipped with reason `filtered` (not logged as a problem), and an
error fails it as a hook failure. `EvenInMaintenanceMode` keeps admitting a
schedule while the application's maintenance gate is paused. Use `After` and
`Failed` for success and failure callbacks. Start from `declaration.Options()`
when calling `With`, so helper-set options such as `LastDayOfMonth` are kept.

`Spec.Next` returns a strictly later UTC instant. DST gaps skip nonexistent local
times; repeated wall times produce distinct UTC occurrences and IDs. Some zones
change the clock at midnight, the time at which `Daily`, `Weekly` and `Monthly` run.
Where the clock skips midnight, as when summer time starts in Cairo, Beirut or
Santiago, they do not run on that day. Where midnight occurs twice, as when summer
time ends in the Azores or Havana, they run twice. For such a zone use `DailyAt` or
`Cron` with a time that every day has once, for example `"03:00"`. Intervals
measure elapsed time independently of DST. Restricted day-of-month/day-of-week
use cron OR semantics; a wildcard leaves the other restriction active. Unreachable
dates are rejected. Future calendar search is bounded to five years and returns
`fault.Missing` when no future instant exists in its supported range.

## Runtime and ownership

Construct `schedule.New(manager, registry, schedule.DefaultConfig(group))` with
an existing `lease.Manager`. Construction starts no I/O or goroutines. Its namespace
owns application/environment isolation; typed `schedule.Group` separates elections.
Replicas of a group must use the same declarations and policy.

Use the existing Redis client as lease backend for multiple processes, or explicit
`lease/memory` for local tests. There is no automatic memory fallback. Acquisition,
renewal and owner-conditional release reuse the shared lease layer.

`Run(ctx)` is single-use. It carries the caller's observability recorder and
maintenance gate into a fresh context. Invocations receive system attribution
from the schedule ID, intended UTC time and a stable typed occurrence ID. `schedule.Current(ctx)` only represents live owned callbacks;
saved contexts stop representing execution after callbacks exit.

Cancelling `Run`'s context (the kernel shutdown path) or calling `Drain(ctx)`
starts a graceful drain: admission stops while running tasks keep leadership and
their overlap leases for up to `Config.DrainTimeout` (default 5s); the deadline
then cancels them. A catch-up run still waiting for its overlap lease is
cancelled as soon as the drain starts. `Stop(ctx)` stops admission and cancels
work immediately. Both bound only the caller's wait. Application assembly rejects
a `DrainTimeout` that is not shorter than `ShutdownTimeout - StopDelay`. `Done`
closes after actual callback exit. A context-ignoring goroutine retains its
slot; Go cannot kill it.
Self-wait from an active callback returns `fault.Cycle`.

`Config.Logger` (the application logger under `schedule.Module` when nil)
receives `schedule occurrence skipped` at WARN for `missed`, `capacity_reached`,
`backlog_limited` and `overlap_busy` decisions, `schedule invocation failed`
at ERROR and `schedule invocation cancelled` at WARN, with schedule ID, occurrence
ID, intended time, reason and a redacted diagnostic (type names, fault codes and
panic frames, never error text). `catch_up=false` on a cancelled invocation means
that nothing runs that occurrence again. Invocation observations end with the same
diagnostic. In a `development` or `testing` environment `http.failure_text.enabled`
adds the error's text to the record as `error_text`; see
[local failure text](production-diagnostics.md#local-failure-text).

It also receives the scheduler's own trouble, with the group and a redacted
diagnostic. While no schedule can run, the log says so:

| Record | Meaning |
| --- | --- |
| ERROR `scheduler leadership lost` | The leadership lease ended while this process led. |
| ERROR `scheduler coordination failed` | The lease backend refused or did not answer an election. At most one record a minute while that lasts. |
| INFO `scheduler leadership restored` | This process leads again after one of the two. |
| WARN `scheduler clock moved back` | The clock was corrected back by a minute or more; see below. |
| WARN `schedule cursor is ahead of the clock` | A schedule with catch-up waits for the time in `cursor`; see below. |

A standby that finds another leader logs nothing.

`Scheduler.RunNow(ctx, id)` invokes one registered schedule immediately, outside
leadership and timing, and returns its classified record: the `When` predicate,
hooks, timeout and overlap protection apply, calendar filters and catch-up
cursors do not. Cancelling the caller during overlap acquisition returns the
caller error before any handler or hook runs. After acquisition, cancellation
reaches the invocation context while the overlap lease keeps renewing until
the callback returns. A cancelled manual run has the reason `stopped`, and one
that lost its overlap lease `overlap_lost`; a held lease skips the run at once,
even with catch-up. Register
`schedule/command.Declaration` with a constructor
returning `services.Scheduler()` to expose it as
`./service schedule test --id reports.daily [--format json]`; the command
prints only the classification and fails unless the invocation succeeded (or its
`When` predicate declined it).

`schedule.Module` registers the typed service and foundation Scheduler kernel.
List the lease manager's owning provider in `requires`. Only running the Scheduler
kernel starts scheduling. Keep leases/backend alive until Done; declared provider
dependencies enforce this shutdown order through foundation.

## Missed occurrences and capacity

Startup and leadership acquisition skip missed occurrences by default, including
one exactly at the initial cursor. During operation, `Config.Grace` bounds lateness;
older occurrences are skipped with history. Match polling/grace to required precision.

Without catch-up, an occurrence that a deploy, a restart or a change of leader meets
does not run later. For a schedule that runs once an hour or less often, that is the
work of an hour or a day. Declare
`CatchUp: schedule.CatchUp{Window: time.Hour, Max: 1}` on one that must not lose a
run, with a window that covers the longest interruption. The first start with it runs
the latest occurrence inside the window. The position survives a restart only with the
Redis coordination backend; with the memory backend each restart runs the latest
occurrence in the window again.

Opt into `Options.CatchUp` with a `Window` of at most seven days and a
`Max` of at most 1,000 occurrences per schedule per tick. When more eligible
occurrences are due, the scheduler selects the most recent ones that pass the
calendar filters. Older eligible occurrences are recorded as one
`backlog_limited` skip. Catch-up resumes after a per-schedule cursor of the last
completed or deliberately skipped occurrence. When the lease backend implements
`schedule.CursorBackend` (the Redis coordination client does), the scheduler
also saves the cursor to the coordination store for restart or failover. The stored
cursor expires when no occurrence has completed or been skipped for `Window` plus one
day: with a window of an hour, a weekly schedule has none for most of the week.
Cursor reads and writes are best effort. A cancelled occurrence (shutdown,
leadership loss) does not advance the cursor, so catch-up may replay it. The
cursor is one timestamp per schedule: once a later occurrence of the same
schedule completes or is skipped, catch-up resumes after it and does not return
to an earlier occurrence that was cancelled or still running, even inside the
catch-up window.

An occurrence of a schedule with catch-up and `WithoutOverlap` that finds its
overlap lease held waits for it, because the holder may be a cancelled or dead
run of the same occurrence. It waits as well while the lease backend does not
answer. It waits up to `OverlapTTL` plus one lease poll
interval, and no longer than `Timeout`; if the lease is still held then, it is
skipped as `overlap_busy`. If the backend still does not answer then, the occurrence
fails as `coordination_failed` and is not repeated. When the backend gives no answer
at all, the first and the last attempt come on top, each up to twice the lease
operation timeout (5 seconds by default). The wait keeps its execution slot,
so allow for it in `Concurrency`: when all slots are taken, other due schedules are skipped as
`capacity_reached`. A shutdown, drain or leadership loss ends the wait as
`cancelled`, so catch-up may replay it. Once
this scheduler has admitted an occurrence of the schedule in its current
leadership term, one that comes due while a run is still active here is skipped
as `overlap_busy` without that wait, if an execution slot is free. Without
catch-up, a held lease skips the occurrence at once.

`MaxPerTick` bounds admissions and per-occurrence skip decisions. Backlog
summaries use no slot in that budget. A rotating schedule cursor gives due
schedules turns. When all `Concurrency` slots (default 16) are busy, a due
occurrence waits up to `Config.CapacityWait` (default 5s) for a slot and is then
skipped as `capacity_reached`, advancing its cursor. Scheduling is best effort,
not durable replay; use a domain ledger if every occurrence must eventually
complete.

`Config.Clock` injects application time. Optional `Wake` replaces the polling ticker;
callers own the channel and closing it terminates Run with an error. In a test
use [`testkit/schedule`](#recipe-test-schedule), which sets both.
Leases, timeouts and shutdown use real safety time independently
of a frozen application clock. Clock reads must be concurrent-safe and nonblocking.

A clock that goes back by less than a minute holds the scheduler's time still until
it has caught up. One that goes back further was wrong before, for example on a
server that started hours ahead, and the scheduler follows it back, also when nobody
led at the moment of the correction. The occurrences that ran early do not run again,
and the others run at their time: after a clock that was eight hours ahead for ten
minutes, only the ten minutes at the wrong time are left out later. The record
`scheduler clock moved back` names that span in `passed_from` and `passed_until`. The
occurrences in it that are still ahead do not run. It is longer, and leaves out
occurrences that never ran, when

- the clock was already ahead when this process began to lead, because the process does
  not know what ran before;
- the clock goes wrong again before `passed_until`: one span then covers both and the
  time between them;
- the clock returns to a time before the jump, for example because it was some seconds
  fast before: the span then begins at that time.

Restart the scheduler to continue at once instead; an occurrence that already ran early
then runs again at its right time.

A schedule with catch-up goes by its cursor instead of that span. When its cursor is
ahead of the corrected clock, the schedule waits for that time, because the cursor does
not tell which occurrences before it ran, and `schedule cursor is ahead of the clock`
names it. It waits after a restart too, for as long as the cursor is stored. A cursor
that is not ahead stops nothing: a daily schedule whose time the wrong clock passed
without a run still runs that day.

When no cursor was stored for the schedule at the moment this process began to lead, the
process does not know what ran before. After a correction `Window` then does not reach
back to a time before this process led, and when the clock returns to such a time, a
schedule with catch-up leaves it out as well. That is so with a backend that stores no
cursors, before the first run, after a failed read, and when the cursor has expired.

## Overlap, failure and inspection

`Options.WithoutOverlap` uses a renewed schedule lease within group/namespace.
Local active executions are also checked, except that catch-up can wait for a
run left from an earlier leadership term, as described above. Leadership loss
stops new admissions and cancels that epoch's callbacks. Overlap leases continue
renewing until actual
callback exit, including after timeout/cancellation. A lost lease cancels work; a
renewal that fails is first [tried again](leases.md#validity-and-failure) while the
last confirmed TTL lasts. Stale-process effects still require idempotency or resource
fencing; leadership cannot promise exactly-once effects.

`Before`, handler and `After` run in order; failure prevents later success stages.
`Failed` receives the in-process error, including panic/Goexit or timeout. Hook
failures are joined and isolated. Hooks share the timeout and remain owned until
exit. Outcome classification also isolates custom error inspection methods and
bounds traversal to 256 nodes and 64 unwrap levels. If a panic marker cannot be
established within those bounds, the invocation keeps its ordinary handler/hook
failure classification and releases its execution slot. Custom methods must return;
domain errors do not enter lease coordination classification. Failed invocations
do not stop unrelated schedules; there is no automatic
business callback retry for that occurrence.

`Snapshot` copies leadership/concurrency counters, each schedule's enabled flag,
next occurrence and active count, and bounded local history. History contains
classifications, not arbitrary error or panic text, and is not a durable ledger.
Long-running callbacks remain active if their initial history entry is evicted;
completion is recorded within the same bound. Authorize operational endpoints
exposing attribution/occurrence IDs.

<a id="recipe-schedule-job"></a>
## Typed job targets

`models.User` is your application model; `Welcome` and `WelcomeJob` are the payload and definition of the [job guide](jobs.md#recipe-declare-job). `services` is the `application.Services` handed to application assembly.

<!-- compiled-source: tests/fixtures/consumer/background/guide.go#calendar-job -->
```go
func WelcomeSchedule(services application.Services, dispatcher *jobs.Dispatcher, recipient model.ID[models.User]) (schedule.Declaration, error) {
	handler, err := schedule.JobTarget(dispatcher, WelcomeJob, func(context.Context, schedule.Invocation) (Welcome, error) {
		return Welcome{UserID: recipient}, nil
	})
	if err != nil {
		return schedule.Declaration{}, err
	}
	declaration, err := services.Calendar().DailyAt("members.daily-welcome", "09:00", handler)
	if err != nil {
		return schedule.Declaration{}, err
	}
	options := declaration.Options()
	options.WithoutOverlap = true
	options.Timeout = time.Minute
	return declaration.With(options)
}
```

`schedule.JobTarget(dispatcher, definition, payloadBuilder)` returns an ordinary
schedule handler while preserving the job payload type. Derive the same payload
for each occurrence. Its ID becomes the queue execution ID for deduplication across
unknown acceptance/failover while retained. Repeated DST UTC instants stay distinct.

`WithoutOverlap` and `Timeout` of a job target cover only the dispatch, which ends
when the queue has accepted the job. A second occurrence, `schedule test` or a
backlog can start the job while an earlier one still runs. Give the job itself
[an overlap policy](jobs.md#recipe-job-overlap) when that must not happen.

Accepted jobs use normal queue retries/timeouts. Publication failure is a schedule
failure, not proof of queue rejection. Queue retention must exceed catch-up and
publication recovery windows. Changing payload/definition for a retained occurrence
can conflict; version schedule IDs deliberately. The handler context carries
system attribution into captured job envelopes.

<a id="recipe-test-schedule"></a>
## Test a schedule at a chosen time

`testkit/schedule`, imported as `scheduletest`, runs declarations through this
scheduler with a clock that moves only when the test says so. It needs no
application, no Redis and no waiting for real time. `reportService` stands for the
application's own service:

<!-- compiled-source: tests/fixtures/consumer/scheduling/reports_test.go#test-schedule -->
```go
func TestDailyReportIsBuiltAtThreeInKualaLumpur(t *testing.T) {
	reports := reportService{calls: make(chan time.Time, 1)}
	declaration, err := scheduling.ReportSchedule(reports)
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 9, 15, 19, 0, 0, 0, time.UTC) // 03:00 in Kuala Lumpur
	run := scheduletest.Start(t, due.Add(-time.Hour), declaration)
	run.AdvanceTo(due)
	run.AwaitState(scheduling.DailyReport, due, schedule.Succeeded)
	if at := <-reports.calls; !at.Equal(due) {
		t.Fatal("the report was built for the wrong day", at)
	}
}
```

- `AdvanceTo` moves the clock and returns when the scheduler has decided on every
  occurrence up to that time. The occurrence at the new time gets its turn after a
  step of any length, for example Monday 09:00 after Friday 09:00 with
  `schedule.Weekdays()`. Of the occurrences before it, only the first can leave a
  record: it is skipped as `missed` when it is more than a second old. A time that
  `Days`, `Between` or `LastDayOfMonth` leaves out counts as the first one too, and
  leaves no record. So advance to each occurrence that has to run, one after the
  other.
- A schedule with `CatchUp` catches up in the step, as after an outage. Test it in a
  `Start` of its own: beside a schedule without `CatchUp` it catches up just before
  the new time, and the occurrence at the new time comes on top.
- `AwaitState` waits for the end of one occurrence and returns its record. For a run
  that must not happen, wait for `schedule.Skipped` and compare `Record.Reason`, for
  example with `schedule.OverlapBusy`. An occurrence that the test clock has not
  reached, that a longer jump passed, or that an option such as `Days` leaves out, has
  no record and fails at once with the list of the schedule's records.
- `Scheduler` is the scheduler itself, for `RunNow` and `Snapshot`.

Its log is part of the test's output. `Options.Timeout` measures real time; wrap the
test in `synctest.Test` to try a timeout without waiting for it.

## Verification contract

Tests cover parsing/DST, missed ticks/catch-up, concurrency/history bounds,
hooks/shutdown, local and real-Redis leadership/failover/overlap and job identity.
Redis fixtures use isolated keys and
existing services; no database reset or additional server is required.

Lease coordination errors use bounded inspection too. Failed overlap cleanup is
classified inside owned isolation and releases scheduler capacity. In a scheduled
run or under `RunNow`, a reached ownership-loss marker records `overlap_lost`.
Without that marker, a successful callback records `coordination_failed` and a
failed callback keeps its own reason; if the inspection itself panics, the run
records `coordination_failed`. Leadership error searches cannot loop over an
adapter error
cycle.
