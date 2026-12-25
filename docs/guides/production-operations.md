# Production operations

Configure one application lifecycle owner, explicit providers and typed
registries. Bind operational routes through the same HTTP server, authentication
and permission system as ordinary application routes.

<a id="agent-entry"></a>
## Agent entry

- [Diagnose readiness](#recipe-startup-readiness)
- [Roll or stop an instance](#recipe-rolling-termination)
- [Prune retained services](#recipe-prune-services)
- [Record recovery evidence](#recipe-recover-operations)
- [Deploy a pinned release](deployment.md#recipe-deploy)

<a id="recipe-startup-readiness"></a>
## Startup and readiness

Related owners: [logging](logging.md), [protected log maintenance](logging.md#recipe-log-file-controls),
[typed caches](caching.md#recipe-typed-cache), [distributed caches](distributed-cache.md#recipe-coordinate-cache),
[leases](leases.md#recipe-lease-work), [purpose-bound encryption](encryption.md#recipe-encrypt-record),
[audit](audit.md) and [persisted telemetry](persisted-telemetry.md#recipe-configure-telemetry).

Declare probes through [readiness features](readiness-and-maintenance.md#recipe-declare-readiness).

Constructors and provider factories validate declarations without performing
application I/O. Boot dependencies in their declared graph order. Do not report
ready merely because a listener bound successfully: `Server.Ready` reports that
one binding attempt. The `diagnostics.Runtime.Readiness` method checks application
state, maintenance admission and declared dependency probes.

Register only dependencies required for this instance's work. A worker and an
HTTP-only service may need different probes. A configured read pool is separately
checked and must start successfully alongside its primary; read failure does not
silently reroute its traffic. For consistency-sensitive reads, select
`DB.Primary()` or the actual transaction. See [database routing](database-routing.md).

When readiness fails, keep liveness independent. Check lifecycle and typed probe
states under the operator permission, then inspect the selected dependency's
protected diagnostics. Repair endpoint/credentials/network capacity through the
normal operational process. Avoid a restart loop for a healthy process whose
database is temporarily unavailable. Probe reports omit arbitrary error payloads;
do not put credentials, SQL, request bodies or user data in probe IDs.

<a id="recipe-rolling-termination"></a>
## Maintenance and rolling termination

Use the application's [maintenance admission owner](readiness-and-maintenance.md#recipe-maintenance-admission)
to pause and resume work. `features.observability.maintenance = true` starts an
instance paused; a state saved in `maintenance.store` replaces it at the first
successful read.

For a fleet, name a configured cache store (Redis, or PostgreSQL with its explicit
cache migration) in `maintenance.store`. Each instance applies the shared record at
boot and polls it every `maintenance.poll_interval` (5s by default, 100ms-10m);
requests only read the local gate, and a store outage keeps the last applied state
and logs one warning until it recovers. Register `application.MaintenanceCommands()`
in the CLI registry for the operator commands:

```sh
app down --retry 60 --message "Upgrading, back soon" --with-secret \
  --allow 203.0.113.0/24 --except "POST /hooks/*"
app up
app maintenance:status --format json
```

Deploy-tool users can run `ENVIRONMENT=production ACTION=down CONFIRM=yes make deploy`
and `ACTION=up` to resume; see the [deployment guide](deployment.md) for optional
parameters and tool upgrades. The `down` and `up` commands accept
`--format json` for automation (`{"down":true}` or `{"down":false}`); only a
secret generated with `--with-secret` adds `bypass_path`. The default text output
carries no JSON fields, and caller-supplied secrets are never echoed.

`maintenance:status` reads the shared store on every invocation. It reports
`{"down":true,"since":"2026-11-11T12:30:40Z"}` while down and `{"down":false}`
while up or before a record exists. `since` is UTC in RFC3339 format and is omitted
when zero. Default text is `Application is down since <time>` or
`Application is up`. Both states exit successfully. All three commands require a
configured shared store and refuse a `memory` cache store, which only one process
can read.

The framework's [application console](application-console.md#recipe-console-application)
already handles server-side bare `./artisan` commands in a deployed release. A
console entry point written by hand must opt into
[`deployment`](../../deployment/runtime.go). When neither `--config` nor
`--env-file` is supplied, call `deployment.Detect()`. If it returns
an error, stop the invocation. If it returns `ok=true`, call
`runtime.Enter(os.Args[1:])`, then load `runtime.ConfigFile` and `runtime.EnvFile`.
Explicit flags take precedence and skip this detection entirely.

The deploy tool supplies `config/deploy-runtime.json` beside the release profile.
Detection resolves executable symlinks and accepts a regular descriptor of at most
4 KiB, with schema 1, absolute environment and work paths, and matching instance
and user names. Names follow `^[a-z][a-z0-9-]{0,30}$`. When
`FOUNDRY_DEPLOY_RUNTIME_FILE` is set, detection reads the root-owned role
descriptor it names instead.
On Linux, root entry replaces the process with `runuser` as the application user.
The restarted console detects the release again, changes to its work directory,
and sets `WEB__PUBLIC_DIR` to the release's public directory when unset.
Other non-root users are allowed subject to file permissions. Root entry on
non-Linux systems fails because `runuser` is Linux-only.

`down` publishes the record. Requests refused during a pause receive 503 with the configured
`Retry-After`. With shared error presentation, the response includes the
operator `message`. A route with its own
[error policy](http-application-errors.md#recipe-strict-error-policy) sends that
policy's 503 body instead, with neither the message nor the page below. GET and
HEAD requests to extensionless paths whose bounded `Accept` explicitly lists
`text/html` with `q>0` receive a built-in, brand-less HTML maintenance page. An empty message uses the page's default
maintenance notice. API clients keep the standard JSON error envelope, including
requests with no `Accept`, only `*/*`, or `text/html;q=0`. Both representations
send `Vary: Accept`; HTML adds a Content Security Policy allowing only the built-in
style by its SHA-256 hash. HEAD sends headers only. Operator messages are not
logged as server failures. `--with-secret` prints a generated secret (or pass
`--secret`); only its SHA-256 digest is stored. Visiting `/<secret>` sets an
HTTP-only `foundry_maintenance` cookie (12 hours by default, `maintenance.bypass_ttl`)
sealed with the application encryption keys (`encryption.key_id`/`key`), so it
admits that browser on every instance sharing those keys until the secret
changes, and the stored digest alone cannot mint one. Without application keys the
cookie is valid only on the instance that issued it. The cookie is `Secure` for
native TLS or a trusted https scheme. `--allow` admits client addresses or CIDRs.
With a global `http.TrustedProxy` the allow list matches the client it resolves;
without one it matches the socket peer, which behind a load balancer is the
balancer, so allowing its subnet would admit everyone. `--except "[METHOD ]/path[/*]"` exempts exact paths or path
prefixes for any or one method. `maintenance.exempt` and `maintenance.allow`
configure permanent exemptions. All three commands are declared with
`AllowDuringMaintenance()`; run any other command during maintenance, such as a
migration, with the explicit leading flag `app --during-maintenance migrate`.

Keep protected GET/HEAD diagnostics reachable during maintenance using exact
descriptor-derived `MaintenanceReadPaths`, or narrow exemption rules. Exemptions
preserve route auth and permissions and never reopen a draining (shutting-down)
listener. Do not exempt broad write endpoints. Start a rolling replacement only
after it is ready, remove the old instance from admission, and allow its owned
work to finish.

`http.probes.liveness`/`readiness` mount public `/up` and `/ready` routes that
report only status (see [diagnostics](production-diagnostics.md#public-probes));
they stay reachable while paused so orchestrators do not restart a paused but
healthy instance.

`ShutdownTimeout` (default 25 seconds) is one budget from the shutdown request:
the optional `StopDelay` lame-duck period (lifecycle `Stopping`, so readiness fails
while listeners keep serving and load balancers deregister the instance), kernel
drain and every cleanup share it. Keep it below the orchestrator's termination
grace (for example Kubernetes' 30-second default) and above `StopDelay` plus the
HTTP shutdown grace; configured assembly rejects budgets without room for cleanup.
A signal-initiated graceful stop returns nil from `Run`. A console built with
`console.Main` still reports the signal: after a clean stop `serve`, `queue:work` and
`schedule:work` exit 130 (`cli.Interrupted`), and 124 (`cli.TimedOut`) when work
outlasted its grace and was cut. Standard error names what was cut. In a systemd unit
of your own, set `SuccessExitStatus=130`. Do not add 124: a start that waited in vain for
a database or Redis can end with it too, and `Restart=on-failure` would then leave the
service down. In a container, 130 after a stop is not a crash.

Application shutdown drains admission before canceling managed work. HTTP grants
its configured grace, then cancels remaining handler contexts and closes ordinary
connections. Kernel/resource owners continue to account for callbacks that have
not returned. After a shutdown timeout, inspect `Done` to determine whether the
drain finished. Retain dependency ownership while work remains active.
Raw hijacked connections and background work launched after
a handler returns require an explicit application owner.

Registry/provider shutdown follows reverse dependencies. Readiness probes drain
before the dependencies they borrow. Error/trace export runs through application
cleanup so cleanup failures can be reported; exporters must own transports that
remain usable then, independently of already-closed ordinary providers. Bound
export I/O and honor its context. A callback that ignores cancellation retains
its slot and can keep shutdown incomplete; Go cannot safely terminate arbitrary
callback code.

Error `Is`, `As` and `Unwrap` methods are callbacks too. Database/storage outcome
classification and worker/pub-sub error inspection keep their operation owners
until those methods return. Panic or Goexit becomes a conservative failure;
shutdown never treats an unfinished inspection as released work. Worker backend
reserve/start/renew/finish calls follow the same rule. An uncertain backend write
still requires reconciliation, without an automatic retry. Database drivers must
also obey database/sql's own driver contract, including error methods invoked
inside that package; Foundry cannot repair internal driver state after a driver
panics or calls Goexit.

<a id="recipe-prune-services"></a>
## Housekeeping schedule

Bounded stores grow until something prunes them. `features.maintenance.enabled`
(off by default) registers leader-only housekeeping schedules in each process with
`scheduler.enabled`, and the scheduler kernel runs them when due; other processes
only validate the settings. While it is off, the scheduler process logs one warning at
start that begins with `old rows of these features stay unless the application removes
them`, and its `features` attribute lists the enabled stores that need it. Sessions and
tokens also need `application.PruneSessions(guard)` or `application.PruneTokens(guard)`
for each guard: without this declaration their rows stay when maintenance is on, and
nothing warns. An application that removes such rows itself enables maintenance and sets
`disabled` on those tasks. Every task
is one `foundry.maintenance.<task>` schedule with `WithoutOverlap` and a stable
name-derived offset within its interval (so tasks do not all start at the top of
the hour), runs on the scheduler leader (so on one server), pauses with the
maintenance gate, and removes at most `batch` rows per statement and
`max_batches` batches per run (`models.<connection>` applies that limit to each
declaration); a backlog continues at the next run. Runs that remove rows log `maintenance task pruned
records` with the task, count and whether work remained; failures are logged and
observed by the scheduler like any schedule.

| Task | Registered when | Removes |
| --- | --- | --- |
| `outbox` | `features.outbox.enabled` | Published rows completed before `retention` (30 days); never pending or failed rows |
| `idempotency` | Idempotency enabled with `config.prune_interval = 0` | Expired outcomes; otherwise the store's own pruner already runs, so it is not pruned twice |
| `audit` | Audit enabled with `config.retention_days > 0` | Entries of the configured area older than that retention |
| `jobs.archive` | `worker.archive.enabled` | Archived failed jobs older than `retention` (30 days) |
| `notifications.inbox` | `features.notifications.enabled` | Read inbox records older than `retention` (90 days); unread too with `notifications_unread` |
| `attachments` | `features.attachments.enabled` and its own `interval` set | Files of uploads that were never published, and of replaced or deleted ones whose `cleanup_grace` has passed or whose cleanup after the commit failed, through [`ReconcilePending`](attachments.md#recipe-publish-files) |
| `sessions.<guard>`, `tokens.<guard>` | Declared with `application.PruneSessions` / `PruneTokens` | Expired sessions / token families of that guard |
| `models.<connection>` | Declared with `application.PruneModels` | [Prunable models](model-pruning.md#scheduled-pruning) of one connection, selected again each run |
| declared name | Declared with `application.PruneWith` | Another store's bounded prune (challenge flows, verifications, resets, MFA factors, outbound webhook deliveries) |
| declared name | Declared with `application.PruneService` | A module-owned service's bounded prune, resolved by its typed service key during schedule construction |

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `foundation`, `webhook/outbound`.

Declared tasks are returned in `FeatureDeclarations.Pruning`; guards are
constructed there with `NewBrowserGuard`/`NewTokenGuard` because a guard's
provider, not configuration, identifies its credentials. Defaults run each task
hourly with 500-row batches, 20 batches and a 5-minute timeout. Override them for
all tasks under `features.maintenance.defaults` or per task under
`features.maintenance.<outbox|idempotency|audit|job_archive|notifications|attachments|sessions|tokens|models|custom>`
(`interval`, `batch`, `max_batches`, `timeout`, `retention`; `disabled` per task
only). `outbox`, `job_archive` and `notifications` have their own default
`retention`, which `defaults.retention` does not replace. With maintenance
enabled, Build rejects `defaults.disabled`, intervals under one second, timeouts
over a day and batches above the store's own bound (a `PruneWith` or
`PruneService` bound only where `scheduler.enabled` registers the task).

`attachments` stays off until `features.maintenance.attachments.interval` is set;
`defaults.interval` does not turn it on. An application that schedules
`ReconcilePending` itself can therefore move to the task when it wants: set the
interval and delete its own job and schedule, or its `PruneService` declaration. A
declaration that is also named `attachments` would stop the build as a duplicate. The
default batch is 100 uploads, which `defaults.batch` does not replace.
`retention` does not apply: the grace periods of `features.attachments.config` decide
when a file may be removed. An upload that cannot be cleaned fails the run, which the
scheduler reports. The uploads after it are still cleaned: in the same run, or in a
later one when nothing in a whole batch could be cleaned.

Audit applies its batch size but not `max_batches`; one run
removes every expired batch within its timeout. Cache backends and datatable
export artifacts own their cleanup and are not scheduled. Outbound webhooks
(`webhook/outbound`) are constructed by the application rather than configured
assembly, so declare their delivery retention yourself:

<!-- compiled-source: tests/fixtures/consumer/background/pruning.go#prune-retained-service -->
```go
func RetainedWebhookPruning(service *outbound.Service) application.Pruning {
	return application.PruneWith("webhooks.deliveries", outbound.MaxPruneBatch, func(ctx context.Context, limit int) (int64, error) {
		removed, err := service.PruneDeliveries(ctx, 30*24*time.Hour, limit)
		return int64(removed), err
	})
}
```

Use `PruneWith` when you already have the store, including a database connection
obtained in the `Features` callback. Its closure must not resolve dependencies
through that callback's `Services` at run time. The constructor resolver is sealed
when construction ends.

For a module-owned service, use `PruneService` with the key that the module
registers. For example, if `WebhooksKey` has type
`foundation.Key[*outbound.Service]`, return this declaration in
`FeatureDeclarations.Pruning`:

<!-- compiled-source: tests/fixtures/consumer/background/pruning.go#prune-owned-service -->
```go
var WebhooksKey = foundation.NewKey[*outbound.Service]("background.webhooks")

func WebhookPruning(application.Services) (application.FeatureDeclarations, error) {
	return application.FeatureDeclarations{Pruning: []application.Pruning{
		application.PruneService("webhooks.deliveries", outbound.MaxPruneBatch, WebhooksKey,
			func(ctx context.Context, service *outbound.Service, limit int) (int64, error) {
				removed, err := service.PruneDeliveries(ctx, 30*24*time.Hour, limit)
				return int64(removed), err
			}),
	}}, nil
}

func ConfigureWebhookPruning(builder *application.Builder, requires []foundation.ProviderID, construct func(foundation.Resolver) (*outbound.Service, error)) *application.Builder {
	module := outbound.Module("background.webhooks", WebhooksKey, requires, construct)
	return builder.Register(module).Features(WebhookPruning)
}
```

For an enabled task, `PruneService` resolves the service during schedule
construction at Build and retains it for scheduled runs. A missing service or
dependency cycle fails Build before any pruning runs, but only in a process that
schedules the task: a process with `scheduler.enabled` false, or with the task or
maintenance disabled, builds without resolving it, so check the scheduler role
when deploying.
Both constructors use the
`features.maintenance.custom` settings and reject a configured batch above
`maxBatch`.

```toml
[features.maintenance]
enabled = true
[features.maintenance.outbox]
retention = '168h'
interval = '30m'
```

### Webhook capture retention and loss

Applications that declare `Builder.CaptureWebhooks` add the framework migrations
`foundry.webhook_capture/000001_create_webhook_captures` and
`000002_add_response_headers` to the ordinary migration targets; apply them
before the release serves traffic. Capture does not
use `features.maintenance`: the capture store prunes its own table beside the
HTTP kernel at startup, every 10 minutes and every minute while behind, by age
and then down to `features.webhook_capture.config.max_rows`. A missing table
logs `webhook capture table is unavailable` once and serving continues.
Captures that could not be stored are logged as `webhook captures were not
stored` with counts by reason only.

After removing the declaration or disabling capture, register
`application.WebhookCaptureCommand()` in the CLI registry and run
`webhook-captures prune` to count rows past retention, then add `--apply` to
delete them. `--before <RFC 3339>` purges everything older than an explicit
instant; rolling the framework back keeps the table. See
[webhook capture](webhooks.md#recipe-webhook-capture).

### Outbound capture retention and loss

With outbound capture enabled and a database configured, the application stores
captures from `httpclient.Module` calls that pass the configured exclusions in
`foundry_outbound_captures` (apply
`foundry.outbound_capture/000001_create_outbound_captures`). Every process
writes its own captures; retention runs beside every kernel except CLI and
deletes rows older than `features.outbound_capture.config.retention`, then
keeps the newest `config.max_rows` per client. A missing table logs `outbound
capture table is unavailable` once, at the first retention pass or capture, and
calls continue.
Captures that could not be stored are logged as `outbound captures were not
stored` with counts by reason, at most once a minute. Register
`application.OutboundCaptureCommand()` to run `outbound-captures prune`, and
add a deny-list rule for chatty clients before raising `config.max_rows`. See
[outbound capture](http-client.md#recipe-outbound-capture).

## Resource pressure

| Shared resource | Default | Exhaustion/lifetime behavior |
| --- | --- | --- |
| HTTP accepted connections | 4096 | Capacity is reserved before Accept; additional peers wait in the OS backlog. A hijacked connection retains its slot until Close. |
| HTTP active requests | 1024 | Excess requests receive 503; cancellation does not free a still-running handler's slot. |
| HTTP maintenance read paths | At most 16 configured paths | Exact unescaped GET/HEAD matches only. |
| Readiness callbacks | 8 across a registry, at most 64 probes by default | Probes in one check run concurrently; requests wait within their deadlines; an unfinished callback retains capacity. |
| Readiness time budgets | 3 seconds total, 1 second per probe | Each probe has its own deadline. Dependency failure/cancellation changes readiness, not liveness. |
| Maintenance rules | 64 exemptions and 64 networks each for configuration and shared state; configured exemptions include the GET and HEAD rules added for public probes | Message at most 512 bytes; Retry-After at most one day; poll 100ms-10m. |
| Diagnostics HTTP operations | 8 | Capacity exhaustion returns 503 before probes start. |
| Active observation spans | 65536 | New observations are dropped and counted; domain work is not rejected solely for missing telemetry. |
| Metric series / recent entries | 512 / 128 | New excess series are counted as dropped; recent entries overwrite the oldest ring entry. |
| Error queue / trace queue | 128 / 512 | Separate nonblocking queues drop and count excess metadata. |
| Export workers / callback timeout | 2 and 3 seconds per family | Ignored cancellation retains the actual callback owner; queues remain bounded. |

These are configurable finite defaults, not workload sizing claims. Combined
database connection limits are explicitly selected with routing configuration;
pool, job, schedule, socket, storage and client limits retain their subsystem
configuration. Account for all instances, pools and independent registries when
sizing a deployment. Use [native measurements](developer-resource-measurements.md)
for developer-tool working sets, separately from application load evidence.

Inspect dropped series/spans/reports/traces, export failures, active owners and
dependency state together. A blocked telemetry sink must not grow application
queues or inject raw payloads into metrics. Repair a sink before increasing its
budget. A high-cardinality name is a declaration problem: use a stable registered
operation name, keeping request/trace IDs only in bounded entries and correlated
logs. Do not label metrics by raw URL, model key or user identity.

## Trace trust and data minimization

HTTP requests begin new roots by default. Enable `TrustTraceContext` only at an
explicitly trusted ingress; malformed or duplicate parents produce a new root,
and invalid vendor state is discarded independently. Enabling sampling controls
trace export, not authentication. Keep `httpclient.Config.PropagateTrace`
disabled for destinations that should not receive trace metadata. Enabled propagation may send
vendor state. Logs, error reports and recent entries omit that vendor state.

Queued trace propagation is optional; all captures use `jobs.CurrentEnvelopeVersion`.
Follow the [envelope activation requirements](job-trace-rollout.md): stop old writers
and convert retained older formats before activating current readers.
Retain old application payload handlers while old work remains. Do not regenerate
an ambiguous outbox operation under the same ID with different captured trace or
payload bytes; reconcile and retry the original captured operation.

Protected diagnostics do not expose an environment dump or unrestricted
configuration/error output. They expose bounded operational metadata, and a
`runtime/pprof` profiler only when `diagnostics.Config.Profiling` is enabled and a
Profile route is explicitly bound under operator authorization. Use normal
log redaction for custom sinks and `logging.Correlate` for context-aware custom
handlers; `logging.JSON` already applies correlation. Scope log access and
retention like other operational data.

<a id="recipe-recover-operations"></a>
## Recovery evidence

After a fault, record the failed operation, lifecycle/admission state, queue or
transaction outcome and actual owner completion. For storage and outbox, preserve
their explicit applied/unknown outcome and reconciliation references privately.
Do not equate an error with a safe retry. Apply reviewed forward database
migrations and scoped repairs; never reset an existing database as a recovery
shortcut. Rerun affected integration/contract checks after a repair and retain
their real results. See [release checks](../release-checklist.md) for final
verification and compatibility evidence.
