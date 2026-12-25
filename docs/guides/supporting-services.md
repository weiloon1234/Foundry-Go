# Configured supporting services

Use `application.Settings` for deployment values and Go declarations for domain
behavior. `application.New(settings).HTTP(routes).Jobs(jobs...).Events(listeners...)
.Schedules(schedules).Realtime(channels).Features(features).Build(ctx)` constructs
one application. Call `app.Run(ctx, foundation.HTTP)` (or Worker, Scheduler,
WebSocket) to select a runtime. Registering multiple named connections creates no
additional worker or realtime kernels.

## Names and defaults

| Family | Typed name | Constructor selection |
| --- | --- | --- |
| Mail | `email.MailerName` | `s.Mailer()` / `s.Mailers.Mailer(name)` |
| Jobs | `jobs.ConnectionName` | `s.JobConnection()` / `s.Jobs.Connection(name)` |
| Outbound HTTP | `httpclient.Name` | `s.HTTPClient()` / `s.HTTPClients.Client(name)` |
| Logging | `logging.ChannelName` | `s.Logger` / `s.Logs.Channel(name)` |
| Pub/sub | `pubsub.ConnectionName` | `s.Broker()` / `s.Brokers.Broker(name)` |
| Realtime | `websocket.ConnectionName` | `s.RealtimeConnection()` / `s.Realtime.Connection(name)` |

Each default aliases an existing configured instance. Defaults initially name
`default`; a populated collection must contain the selected name. Empty service
collections disable the family. Missing names and unsupported drivers fail rather
than selecting an unrelated instance. Database, Redis, cache and storage follow
[the same contract](named-services.md).

Use `infrastructure.DefaultMailerSettings`, `DefaultJobConnectionSettings`,
`DefaultHTTPClientSettings`, `DefaultBrokerSettings` and
`DefaultRealtimeConnectionSettings` for defaults. Mail requires an explicit sender;
`mailer.Message(subject, recipients...).Text(body)` uses it. Mail driver choices
are log, memory, SMTP, SES, Resend, Cloudflare, Postmark and Mailgun, plus the composing drivers failover and roundrobin and the local-development preview driver. Log/memory simulate
acceptance. SES borrows the selected shared credential source. API tokens,
passwords and configured HTTP header collections have secret configuration keys.
`application.WithMailDriver(name, driver)` borrows a custom driver; its owner keeps
it alive until shutdown finishes.

Named objects load through generated element schemas. For example, with settings
rooted directly at `application.Settings`:

```toml
[services.jobs]
default = 'background'
[services.jobs.connections.background]
driver = 'redis'
redis = 'default'
default_queue = 'reports'
[worker]
enabled = true
```

The referenced Redis connection must also be configured. Names remain distinct
from queues, channels, topics and model types. JSON is used for explicitly tagged
collection leaves inside the typed schema; ordinary deployment files remain TOML.
Go settings/defaults and generated override keys remain the source of truth.

## Typed jobs and domain dependencies

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `jobs`.

<!-- compiled-source: tests/fixtures/consumer/bootstrap/guide_jobs.go#report-job-declaration -->
```go
// ReportID identifies the report requested by a queued task.
type ReportID string

// ReportPayload carries the report identifier across the job boundary.
type ReportPayload struct {
	// ReportID selects the report to build.
	ReportID ReportID `json:"report_id"`
}

// ReportJob shares its identity between registration and dispatch.
var ReportJob = jobs.Define[ReportPayload]("reports.build", 1, jobs.DefaultPolicy("reports"))
```

Inputs: `ctx context.Context`, `services application.Services`, `id ReportID`.

<!-- compiled-source: tests/fixtures/consumer/bootstrap/guide_jobs.go#supporting-services-1 -->
```go
connection, err := services.JobConnection()
if err != nil {
	return err
}
work, err := ReportJob.On(connection)
if err != nil {
	return err
}
_, err = work.Dispatch(ctx, ReportPayload{ReportID: id}, jobs.Options[ReportPayload]{})
if err != nil {
	return err
}
```

This is the ordinary path. A dispatch through `On` ignores the queue in the
job's policy (`reports` above): an empty per-call queue uses the connection
default, and an explicit `Options.Queue` wins. The advanced
`ReportJob.Dispatch(ctx, dispatcher, ...)` retains the definition's queue. The
application warns when built, in a process that enables a worker, if a job
registered on that worker's connection has a policy queue the worker does not
consume, if queued event listeners use an unconsumed queue of that connection, or
if that connection has a job or an event outbox and the worker does not consume its
default queue;
see [queue routing](jobs.md#recipe-declare-job).
Capture retains a stable job ID for intentional retry. `application.Job` accepts a
constructor returning `jobs.Handler[ReportPayload]`; `.On(name)` chooses which
connection receives that declaration. `Worker.Connection` selects the one worker;
omitted queues select that connection's default queue.

`application.Listen` retains the event DTO. `Schedules` returns existing typed
schedule declarations; `schedule.ConnectionJobTarget` preserves the occurrence
identity and selected queue. Scheduling requires enabled shared Coordination.
Redis coordination reuses a configured Redis client. Process-local coordination
is appropriate only where process-local exclusion is intended.

Custom provider factories obtain this facade with `application.FromResolver(r)`.
Its resolver is valid only during that factory; `app.Resources()` uses the frozen
runtime registry. Constructor services are for wiring. Store concrete handles in domain structs;
pass `context.Context` to operations for cancellation, deadlines and attribution.
Do not place config, managers or an erased actor into request context. The
[independent delivery constructor](../../tests/fixtures/consumer/bootstrap/supporting.go)
keeps its job payload and mailer concrete.

## Persistent typed actors

Enable `Features.Auth.Sessions` and/or `Tokens`, selecting their database and
schema. Browser policies have named guards and a default. Each browser policy owns
its cookie and CSRF policy. `application.NewBrowserGuard(services, name, provider,
source)` returns typed `Sessions`, `Browser` and `Binding`; empty name selects the
browser default. `NewTokenGuard` similarly returns typed `Tokens`, transport and
binding with an explicit model-owned access-scope ceiling. Both guards extend the
application-owned `application.AuthorizationKey` registry, so policies,
permissions and hooks contributed with `application.Authorization(id,
application.Authorize(...))` or `auth.RegisterAuthorization` are available to
their routes and `Permissions`.

Apply `browser.Browser.Middleware()` to the browser endpoint/group and pass
`browser.Binding` to `http.Authenticated`. Separate actor models receive separate
bindings. The bearer adapter does not require cookie state or Origin. A provider
reloads the concrete model; trusted credential verification constructs the proof
used for issuance. Framework setup does not choose login credentials or domain
permissions. See the [persistent consumer proof](../../tests/fixtures/consumer/bootstrap/persistent_test.go).

## Feature declarations and migrations

`Features` returns typed declarations for model-extension owners, settings keys,
metadata, translations, attachments, notification bindings, reports, localization
messages, custom outbox routes, readiness probes and maintenance pruning tasks.
Enable the corresponding feature and select its database/schema in settings. The framework reuses existing
registries, managers and lifecycle modules. Domain callbacks perform pure
construction; do not call operations or resolve a manager being constructed from
that callback's own declarations.

`app.Migrations()` returns runnable definition snapshots grouped by physical
database/schema. Passing them to `migrate.New` retains disabled-feature history.
`Builder.Migrations(targets...)` joins domain definitions into `app.Migrations()`
and `app.RunDatabaseCommand`.
Normal Build/Start never applies migrations. An enabled outbox publisher expects
its migrations to exist before startup. Job outboxes select only durable queue
backends and reuse the connection's dispatcher. `services.JobOutbox(name)` returns
the configured producer; empty name uses the job default. Enqueue into a business
transaction from the exact configured pool. Writes use the outbox schema and
restore the caller's search path; rollback prevents publication. Cross-backend
atomic delivery and silent failover are not promised.

Resolve `scope, err := services.AuditScope()` inside the domain constructor and
retain that concrete handle. Use `scope.Within(ctx, tx, callback)` for the configured audit schema and
pool. Its child transaction shares the business commit. `services.Audit()` exposes
the advanced recorder for callers already managing transaction/executor scope.
Audit history is removed only by `audit prune --apply`, explicit retention calls
or a configured `features.maintenance` schedule.

Health can include configured database/Redis probes plus domain probes.
Observability and maintenance state belong to each application. No administration
endpoint is exposed automatically. Existing `Register`/`RegisterPlugin` remain
available for custom modules and plugin contributions.

## Configured operational features

Each row is reachable from `application.Settings` alone; the linked guide owns
details and defaults.

| Settings | Configured assembly adds | Guide |
| --- | --- | --- |
| `services.rate_limits.*`, `services.lockouts.*` | `services.RateLimits()` and `services.Lockouts()`, on memory or a named Redis connection | [Configured stores](rate-limiting.md#recipe-configured-stores) |
| `stop_delay`, `startup_timeout`, `shutdown_timeout` | Lame-duck period, bounded boot and one shutdown budget | [Application bootstrap](application-bootstrap.md) |
| `http.probes.liveness`, `readiness` | Public `/up` and `/ready` routes | [Diagnostics](production-diagnostics.md#public-probes) |
| `maintenance.store`, `poll_interval`, `exempt`, `allow` | Fleet-wide maintenance mode; register `application.MaintenanceCommands()` | [Production operations](production-operations.md#maintenance-and-rolling-termination) |
| `features.maintenance.*` | Leader-only housekeeping schedules; `FeatureDeclarations.Pruning` adds guards, prunable models and other stores | [Housekeeping schedule](production-operations.md#housekeeping-schedule) |
| `services.database.connections.<name>.sticky_read_window` with `read_enabled` | Outermost `database.StickyReadsHandler` on the HTTP kernel | [Read-your-writes](database-routing.md#read-your-writes) |
| `worker.archive.*` | Failed-job archive sink, `services.JobArchive()` and its migrations | [Failed-job archive](jobs-operations.md#durable-failed-job-archive) |
| `features.events.queued_listeners`, `listener_connection`, `listener_queue` | Jobs for `application.ListenQueued` listeners | [Events](events.md#queued-listeners-subscribers-and-test-fakes) |
| `features.outbox.kernels` | Kernels that run the outbox publisher (all when empty) | [Outbox](outbox.md#publisher-throughput-backoff-and-deployment) |
| `features.extension_cleanup.jobs` | The `foundry.extensions.cleanup` job and an outbox producer on every database connection, so slot cleanup after deletions through other connections is crash-safe | [Durable cleanup](model-extension-slots.md#durable-cleanup-through-the-outbox) |
| `encryption.key_id`, `key`, `previous`; `features.auth.mfa.*` | `services.Encryption()`, `CookieEncrypter()`, `MFA()` and `application.MFACommand(firstBinding, otherBindings...)` | [Encryption](encryption.md#application-key-ring), [MFA](mfa.md) |
| `features.health.configured_connections`, `configured_storage`, `configured_mail` | Database/Redis/realtime, disk and mailer readiness probes | [Readiness](readiness-and-maintenance.md) |
| `features.observability.trace_sample_ratio`, `error_log.*` | Ratio sampling and the structured error reporter; pool, queue, realtime and log metrics. Settings declare no trace exporter, so `trace_queue`, `trace_concurrency`, `trace_batch_size` and `trace_timeout` have no effect beyond their range checks: export needs your own recorder, passed with `application.WithObservability`, which these settings do not configure | [Observability](observability.md#otlp-export) |
| `log.channels.<name>.sink.async`, `syslog`, `custom` driver | Asynchronous and syslog sinks; `logging.WithHandler` binds custom handlers in direct channel assembly | [Logging](logging.md) |
| `realtime.shared`, `realtime.publisher` | Upgrades on the HTTP listener; managed publisher for processes without a hub | [Realtime assembly](application-bootstrap.md#realtime-assembly) |

`application.AboutCommand(name, settings)` prints the framework and Go versions,
platform, namespace, kernels and configured drivers without service hosts or
credentials (the HTTP row shows the listen address), and
`application.AuditCommand()` declares `audit prune`.

## Logging and ownership

`Log.Default` selects `Log.Channels`. A leaf wraps a stderr, stdout, file or
syslog sink (JSON or text format); a `logging.Stack` channel references other
named channels. Application assembly binds no
[custom handler](logging.md#custom-handlers), so a `logging.Custom` channel fails
Build unless it is the default and `WithLogger` replaces it. Cycles,
missing children and duplicate direct children fail Build. Overlapping branches
write each leaf once, preserving leaf levels, groups and redaction. Build performs
no file I/O; startup appends and shutdown closes owned leaves after borrowers drain.
`WithLogger` replaces the default with a borrowed logger; other explicitly
configured channels retain ownership. By default, a file sink rotates a nonempty
file before the next write on a new day in the sink's timezone or before a write
that would exceed 20 MiB. The default retention limits are 14 archives and 14 days. See
[logging](logging.md) for typed overrides, cleanup timing and ownership.

Only configured services acquire resources. HTTP transports, mailers, brokers,
managers and selected kernels drain before their borrowed pools/backends close.
Memory drivers are process-local. A custom borrowed driver/logger/credential
provider is never closed by assembly. Independent applications own independent
configured instances.
