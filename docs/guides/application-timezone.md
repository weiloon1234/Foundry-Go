# Application timezone and date helpers

Set one application timezone; UTC is the default. The setting is owned by each
application, so independent applications in the same process remain isolated.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `schedule`, `temporal`.

<!-- compiled-source: tests/fixtures/consumer/reporting/guide_timezone.go#application-timezone-1 -->
```go
settings := application.DefaultSettings()
settings.TimeZone = "Asia/Kuala_Lumpur" // temporal.ZoneName
```

For configuration rooted at `application.Settings`:

```toml
time_zone = 'Asia/Kuala_Lumpur'
```

With schema prefix `APP`, the environment key is `APP__TIME_ZONE`.
`application.SettingsConfigKeys().TimeZone.Set(temporal.UTC)` is the typed override.
When embedding settings under `App`, use `app.time_zone` and the corresponding
nested generated key. Supported values are IANA names, `UTC` and fixed offsets
such as `+08:00`; `Local` and unknown names fail Build before acquiring resources.
An empty application setting selects UTC. Standard Go timezone data is used with
an embedded IANA fallback for minimal images; updates follow the Go toolchain.

## Retain a concrete date service

The blocks in this section continue one scope: an `Inputs:` line names only what no earlier block in the section has introduced.

Construct domain services with `s.Time()` and retain the returned `temporal.Service`.
It borrows the application's injected clock, including `application.WithClock`
test clocks, and binds calendar/presentation operations to the selected timezone.
No request context or repeated service-container forwarding is needed.

<!-- compiled-source: tests/fixtures/consumer/reporting/guide_timezone.go#report-dates-constructor -->
```go
// Reports retains the application clock and zone for report dates.
type Reports struct{ dates temporal.Service }

// NewReports injects the configured temporal service.
func NewReports(dates temporal.Service) *Reports { return &Reports{dates: dates} }
```

Inputs: `s application.Services`.

<!-- compiled-source: tests/fixtures/consumer/reporting/guide_timezone.go#application-timezone-2 -->
```go
return NewReports(s.Time())
```

The following operations each return a value and an error, so each call is followed by its check:

<!-- compiled-source: tests/fixtures/consumer/reporting/guide_timezone.go#application-timezone-3 -->
```go
dates := s.Time()
now, err := dates.Now() // UTC instant
if err != nil {
	return err
}
today, err := dates.Today() // date in the application zone
if err != nil {
	return err
}
when, err := dates.Parse("2026-09-26T09:00:00")
if err != nil {
	return err
}
text, err := dates.Format(when) // 2026-09-26T09:00:00+08:00
if err != nil {
	return err
}
start, err := dates.StartOfDay(when) // first instant of the local day, in UTC
if err != nil {
	return err
}
tomorrow, err := dates.AddDays(when, 1) // same local time next calendar day
if err != nil {
	return err
}
```

`Date(instant)` and `Local(instant)` extract typed calendar values. `Location()`
returns an owned `*time.Location` for standard Go APIs. `TimeZone()` returns the
typed name. `dates.In("America/New_York")` returns a new service using the same
clock and an error if the zone is invalid. Direct composition uses
`temporal.NewService(clock, zone)`.

Parsing honors an explicit RFC3339 offset before using the default zone. Local
times in DST gaps fail with `fault.Invalid`; repeated local times fail with
`fault.Conflict`. Supply an offset to disambiguate. `AddDays` preserves wall time,
so a day may be 23 or 25 elapsed hours; it also rejects resulting gaps/overlaps.
`StartOfDay` always has an answer, because every local day has a first instant. In
a zone whose clock skips midnight, such as Cairo or Santiago on the day summer time
starts, it is the end of the skipped time, 01:00; where midnight occurs twice it is
the earlier one. Use
`DateTime.Add(duration)` for elapsed arithmetic. Helpers return immutable values.

## Framework defaults and explicit overrides

| Feature | Default and override |
| --- | --- |
| Date helpers | `s.Time()` uses `Settings.TimeZone`; `In(zone)` overrides |
| Calendar schedules | `s.Calendar()` uses `Settings.TimeZone`; `In(zone)` overrides |
| JSON logging and daily file rollover | Each sink inherits the application zone; `Sink.TimeZone` overrides |
| Datatable export presentation | Report `Config.TimeZone` inherits the application zone; per-export `Presentation.TimeZone` overrides, which the generated routes take from the optional `time_zone` of the request |

Inputs: `s application.Services`, `handler schedule.Handler`.

Inside an application schedule constructor:

<!-- compiled-source: tests/fixtures/consumer/reporting/guide_timezone.go#application-timezone-4 -->
```go
calendar := s.Calendar()
return calendar.DailyAt("reports.daily", "09:00", handler)
```

Enable/configure the scheduler and coordination as described in the
[scheduler guide](scheduler.md). Calendar also supplies `Cron`, `Hourly`, `Daily`,
`Weekly` and `Monthly`; existing package functions accept explicit locations.
Cron skips DST gaps and emits each distinct occurrence in an overlap. Interval
schedules, TTLs, timeouts and retention ages measure elapsed time.

Log timestamps include the selected offset and daily files roll on the first
write after the local date changes. Archive filenames retain UTC timestamps.
Borrowed/custom loggers keep their own behavior. See [logging](logging.md).
Records written to stderr before the configured channels open and after they close,
and the records of the framework's console commands, use the application zone too.
Direct `logging.JSON` defaults to UTC unless `Options.Location` is supplied;
direct prepared sinks use `SinkConfig.TimeZone`, with empty selecting UTC.
Export formatting receives the chosen presentation zone; scalar/JSON codecs keep
their existing wire contracts. See [datatables](datatable.md).

Database instants and `temporal.DateTime` JSON stay UTC. SQL calendar operations
retain their explicit timezone arguments. Raw `time.Now()`, custom formatters and
third-party libraries do not automatically read application settings; pass
`dates.Location()` or retain `dates` when they need the application zone.
The framework never changes `time.Local` or process environment variables.

The [independent consumer](../../tests/fixtures/consumer/configuredprofile/timezone_test.go)
exercises configuration, constructor injection, application isolation, schedules
and real file logging.
