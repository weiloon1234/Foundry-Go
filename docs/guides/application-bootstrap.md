# Application bootstrap

A [compact runnable example](consumer-startup-acceptance.md) needs no external service.
`application.New(settings)` assembles the configured providers, router and selected
HTTP kernel. `foundry.New().Register(...).Build(...)` is the
narrow advanced entry point.

The independent [executable consumer](../../tests/fixtures/consumer/bootstrap/cmd/serve/main.go)
loads concrete settings and runs this ordinary path.

`bootstrap` is the application's assembly package. Its
[loading helper](../../tests/fixtures/consumer/bootstrap/settings.go) has the contract
`bootstrap.Load(path string, overrides ...config.Override[bootstrap.Settings]) (bootstrap.Settings, error)`.
It combines application defaults, optional TOML, explicit environment lookup and
typed overrides into the application's `Settings`, whose `App` field contains
`application.Settings`. An empty path uses the defaults and environment without a TOML file.

The same package's `bootstrap.Build(ctx context.Context, settings bootstrap.Settings, options ...application.Option) (*application.App, error)`
validates the application's required inputs, calls `application.New(settings.App, ...)`
with its table declarations and options, registers its HTTP routes, and returns
`Builder.Build(ctx)`. These are application helpers; the framework constructor is
`application.New`.

The application owns `Member`, `models.User`, `models.Order`, and `models.WriteRecord` and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `auth`, `database/orm`, `foundation`, `http` as `foundryhttp`, `validation`.

Inputs: `ctx context.Context`, `configPath string`.

<!-- compiled-source: tests/fixtures/consumer/bootstrap/cmd/serve/main.go#application-bootstrap-1 -->
```go
settings, err := bootstrap.Load(configPath)
if err != nil {
	return err
}
app, err := bootstrap.Build(ctx, settings)
if err != nil {
	return err
}
// A signal is a graceful stop: Run drains within the application shutdown
// budget and returns nil, or the task/cleanup failures it observed.
return app.Run(ctx, foundation.HTTP)
```

A signal cancels `ctx`; `Run` then drains within `Settings.ShutdownTimeout` and
returns nil for a clean graceful stop, so the executable needs no second
`Shutdown` call. `ShutdownTimeout` (default 25s) is the whole budget: the optional
`StopDelay` lame-duck period (readiness fails while listeners keep serving), the
HTTP `Server.ShutdownTimeout` grace (default 10s) and every cleanup share it.
Build rejects a budget where `StopDelay` plus an enabled listener's grace (plus the
WebSocket drain for a dedicated realtime listener) is not shorter than
`ShutdownTimeout`. `StartupTimeout` optionally bounds provider boot.
When the application owns its default logging channel, lifecycle records go
to that channel while it is open. Before it opens and after it closes,
the bootstrap logger writes to standard error. This includes
`application starting`, the final `application stopped` record, and
`application shutdown started` if startup stops before the channel opens.
A borrowed default logger receives every lifecycle record. Diagnostics are redacted.
A shutdown that exceeded its budget reports `fault.Timeout` when it completes,
also when a cleanup returned its own error.

Its [Build function](../../tests/fixtures/consumer/bootstrap/settings.go) calls
`application.New(settings.App).HTTP(...)`. The HTTP callback constructs domain
handlers from `application.Services`; it contains no pool, router/server, adapter
factory, SDK import or shutdown registration. Additional `.HTTP` callbacks add
route declarations; duplicate/ambiguous routes fail together. `.Register` and
`.RegisterPlugin` retain the existing extension graph. Plugins may contribute
routes through `application.RouterKey`; ordinary and contributed routes use one
router and the same validation. `.SPA(id, assetsKey, config)` adds a browser
portal's client-route fallback to that router; see
[SPA fallbacks with application.New](http-assets.md#spa-fallbacks-with-applicationnew).

## ORM table validation

`models.Tables` is the application's table-list helper. It returns a fresh
`[]orm.CheckedTable` containing the thin `.Table` handles from its generated tables.
Register generated ORM declarations explicitly at application construction:

<!-- compiled-source: tests/fixtures/goway/models/tables.go#application-table-list -->
```go
// Tables returns an owned list of declarations for startup validation.
// Example: application.WithTables(models.Tables()...).
func Tables() []orm.CheckedTable {
	return []orm.CheckedTable{Users.Table, Orders.Table, WriteRecords.Table}
}
```

Inputs: `ctx context.Context`, `settings application.Settings`.

<!-- compiled-source: tests/fixtures/goway/guideadapters/guide_bootstrap.go#application-bootstrap-2 -->
```go
return application.New(settings, application.WithTables(models.Tables()...)).Build(ctx)
```

`WithTables` reuses `orm.Check` and reports the list's declaration errors through
`Build` before provider or handler construction. It snapshots the list and keeps
validation local to the application; no process-wide table registry is created.
Convert the thin `.Table` handles to `orm.CheckedTable` inside the model declaration
package and return a fresh slice from `models.Tables()`. This keeps concrete table
namespaces out of bootstrap; see the [declaration helper](../../tests/fixtures/goway/models/tables.go).
Generated table declarations are immutable after initialization. `orm.Check` contains failures
for each declaration and deferred column check, preserving the remaining diagnostics in declaration order. Custom
enum marshaler errors use safe messages while retaining their causes for
`errors.Is`/`errors.As`. Tests can call `orm.Check` directly. `Builder.Models`
registers extension-slot declarations.

## Configuration and dependencies

`Settings.TimeZone` defaults to `temporal.UTC`. The [application timezone guide](application-timezone.md)
covers `s.Time()`, `s.Calendar()`, log timestamps/rollover and export defaults.

Handwritten Go settings are the type/default source. `//foundry:config` generates
schemas and concrete override keys. TOML/environment provide deployment values;
loading is explicit through the existing `config/toml.LoadFile` or schema loader.
No Go file is executed from a runtime config path, and no model path is scanned.
`bootstrap.Load` demonstrates optional TOML, explicit `os.LookupEnv`, an environment
prefix and generated typed overrides. Configuration is copied when the builder
is created. Build validates without opening a listener, file or database pool.
Run/Start uses the existing reverse-order application lifecycle; migrations remain
explicit. `app.Migrations()` exposes runnable framework and application definitions,
merged by physical database and schema. Its snapshots retain disabled history for
`migrate.New`; `app.MigrationHistory()` also lists disabled-only targets.
`app.RunDatabaseCommand` runs one parsed database command against the selected
connection. Migration and seed commands do not boot providers. `prune run` uses
the assembled database with its model observers, borrowing a running application
or starting it for a one-shot CLI run. See
[application migration targets](migrations-and-seeding.md#application-migration-targets).

`services.Database()`, `.Cache()`, `.Disk()` and `.RedisConnection()` resolve their
configured defaults. Named alternatives remain under `.Databases`, `.Caches`,
`.Storage` and `.Redis`. `.Image()` returns the configured default image engine;
`Image.Enabled` controls its ownership. `application.Resolve(services, domainKey)`
is the explicit escape hatch for a registered domain service. Custom application
settings remain concrete constructor arguments, as `bootstrap.Routes` demonstrates.

<a id="application-services"></a>
### Application services

`application.Service` registers a domain service built by one constructor. The
provider takes the key's name, requires `application.Provider` and any further
providers passed after the constructor, and builds the service once during Build.
`Directory` is the application's own type:

<!-- compiled-source: tests/fixtures/consumer/bootstrap/guide_service.go#application-service -->
```go
// Directory reads members through the application's default database.
type Directory struct {
	database *database.DB
}

// DirectoryKey identifies the one Directory of an application.
var DirectoryKey = foundation.NewKey[*Directory]("members.directory")

func registerDirectory(builder *application.Builder) {
	builder.Register(application.Service(DirectoryKey, func(services application.Services) (*Directory, error) {
		db, err := services.Database()
		if err != nil {
			return nil, err
		}
		return &Directory{database: db}, nil
	}))
}
```

Resolve it elsewhere with `application.Resolve(services, DirectoryKey)`. Take the
concrete handles the service needs from `services` inside the constructor; do not
retain `services` itself. A nil constructor, an invalid key, a repeated key and a
missing required provider fail Build and name the declaration. A service that
acquires resources at boot or releases them at shutdown stays a
`foundation.Module` with `OnRegister` and `OnBoot` (see
[resource ownership](foundation.md#resource-ownership-and-shutdown)).

Operational features (probes, fleet maintenance, housekeeping schedules, sticky
reads, the failed-job archive, queued listeners, MFA and encryption keys, metrics
and logging sinks) are enabled from settings alone; see the
[configured operational features](supporting-services.md#configured-operational-features)
reference.

Handlers receive `context.Context` for cancellation and attribution, their typed
input, and their concrete authenticated model. Shared config/services enter the
constructor. There is no mutable `ctx.global` or dynamic `ctx.session.actor` bag.

## Request policies and typed actors

`HTTP.Server` reuses the existing timeouts, body, request and connection limits.
The standard security headers are on by default. `.Use` wraps the whole router,
including 404/405 responses; custom middleware runs in declaration order. The
server establishes request identity, observation, admission and body/context
limits outside that chain. When a database connection with a read pool sets
`sticky_read_window`, `database.StickyReadsHandler` wraps the whole chain so each
request reads its own writes. Default security headers precede custom middleware;
put an explicitly configured trusted-proxy policy before CORS/browser policies
when operating behind a trusted edge. No forwarding headers are trusted by default.

`Member` and `Profile` below are the application's actor model and response DTO.

The profile endpoint returns this public response DTO. Generate its response descriptor beside the declaration.

<!-- compiled-source: tests/fixtures/consumer/bootstrap/routes.go#profile-response -->
```go
//foundry:dto http=response
type Profile struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}
```

`ProfileInput` and the handler below combine the route, query and body types of the profile endpoint:

<!-- compiled-source: tests/fixtures/consumer/bootstrap/guide_assembly.go#profile-handler-contract -->
```go
// ProfileInput combines the route, query and body types of the profile endpoint.
type ProfileInput = foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]
type profileService interface {
	Profile(context.Context, Member, ProfileInput) (Profile, error)
}
```

Bind a model-specific default once per route group:

Inputs: `ctx context.Context`, `cookieAuthentication *foundryhttp.Authentication`, `memberGuard auth.Guard[Member]`, `profileEndpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, Profile]`, `service profileService`.

<!-- compiled-source: tests/fixtures/consumer/bootstrap/guide_assembly.go#application-bootstrap-3 -->
```go
members, err := foundryhttp.BindGuard(cookieAuthentication, memberGuard)
if err != nil {
	return foundryhttp.RouteRegistration{}, err
}
route := foundryhttp.Authenticated(profileEndpoint, members, members.AnyActor()).Handle(
	func(ctx context.Context, actor Member, input ProfileInput) (Profile, error) {
		return service.Profile(ctx, actor, input)
	},
)
```

`AnyActor()` is the rule of this profile route because being signed in as a member is the whole decision; a route that reads or changes other data names a scope and a permission instead.

Another actor model gets its own `GuardBinding[Operator]`. `members.Select(guard)`
returns an alternative binding of the same model without mutating the default.
The compiler rejects another actor type. Existing access-scope and resource
permission APIs remain separate from authentication.

`http.NewCookieAuthentication(registry, csrfConfig, sources...)` protects every
selected cookie guard, including routes named `/api/...`. Existing browser-session
adapters already enforce CSRF and cookie ownership. Ordinary application assembly
rejects cookie routes lacking that protection or explicit CSRF middleware.
Bearer-only `http.NewAuthentication` needs no browser-session state or Origin on
unsafe calls. CORS does not grant CSRF trust. The executable fixture's explicit
static credential verifier is acceptance-only; use persistent token/session
services for production authentication.

## Realtime assembly

`Realtime.Enabled` constructs the hub from `.Realtime(...)` declarations. By default
it owns a dedicated listener (`Realtime.HTTP`) and the WebSocket kernel. Set
`Realtime.Shared` to serve upgrades at `Realtime.Path` on the application HTTP
listener instead: boot confirms the distributed subscription, `foundation.HTTP`
serves both, `App.RealtimeReady` reports the HTTP address, and sockets drain when
the application lifetime ends. Sockets then hold HTTP request/connection capacity
for their lifetime, so size `HTTP.Server.MaxConcurrentRequests`/`MaxConnections`
accordingly. `App.RunKernels(ctx, foundation.HTTP, foundation.Worker)` adds a
worker to the same process.

`Services.RealtimePublisher()` returns a `websocket.PublisherSource` for HTTP
handlers and jobs: the hub in a realtime process, or, with `Realtime.Publisher`
enabled (and `Realtime.Enabled` off, for example in a worker), a managed
cross-process publisher built from the same declarations and cluster connection
and closed at shutdown. A local realtime connection cannot publish across processes.

### Publishing from workers

A worker or scheduler that publishes but serves no sockets shares the HTTP
process's configuration and overrides a few settings for its own process.
Publishing across processes needs a cluster connection (a `redis` driver in
`services.realtime.connections`): a `local` connection only reaches sockets in its
own process.

| Setting | HTTP process | Worker or scheduler |
| --- | --- | --- |
| `http.enabled` | `true` | `false` |
| `realtime.enabled` | `true` | `false` |
| `realtime.shared` | `true`, or `false` for a dedicated listener | `false` |
| `realtime.publisher` | `false` | `true` |
| `realtime.connection` | the cluster connection | the same connection |

Keep the base file for the HTTP process and set the worker's values in its
environment or as [typed overrides](generated-configuration.md) in its entry
point, for example `APP__REALTIME__ENABLED=false`, `APP__REALTIME__SHARED=false`
and `APP__REALTIME__PUBLISHER=true` with prefix `APP`. Both processes register the
same `.Realtime(...)` declarations, and handlers and jobs publish through
`Services.RealtimePublisher()` in either. Build rejects combinations that cannot
work instead of switching modes: `realtime.shared` without both realtime and
HTTP, a hub and a publisher in one process, a publisher on a local connection,
and realtime declarations with neither a hub nor a publisher enabled.

`settings.RealtimeConnection()` returns the settings of the connection that
realtime uses: the one that `realtime.connection` names, or
`services.realtime.default` when that is empty. Use it for rules of your own, for
example to refuse the `local` driver in production.

## Access logging and completion hooks

`HTTP.Server.AccessLog` defaults to true in application settings. `Log.Default`
selects one of `Log.Channels`; leaf settings select `logging.Stderr`,
`logging.Stdout`, `logging.File` or `logging.Syslog`, level and source
annotation. Named stacks and supporting services are described in
[the supporting services guide](supporting-services.md). `application.New` binds
no [custom handler](logging.md#custom-handlers).
File paths are absolute; the parent must already exist. Startup opens an append
file with private permissions for a new file. Build never touches it; application
shutdown closes it after borrowers. File sinks provide [automatic rotation and
retention](logging.md), with daily/20 MiB rollover and 14-file/14-day retention.
`application.WithLogger` borrows the default logger; other configured channels
retain their owned lifecycle.
No process-global logger changes.

Automatic events contain request ID, declared route ID, bounded method, status,
outcome, duration, response byte count and HTTP hijack status. They exclude raw
URLs/queries, headers, bodies, credentials and error payloads. An empty route ID
means no declaration matched. HTTP hijack completion describes handoff, not the
later WebSocket connection lifetime.

When the framework sends its error response, the record also has `error_code`, for
example `validation_failed`. Under a strict contract it is the framework's own
code, before the mapping to the public one. The 503 of a liveness or readiness
probe is a status report, not an error response, and has none. Two refusals have
the general code `bad_request`, so `reason` says what is wrong with the deployment:

| `reason` | What to do |
| --- | --- |
| `https_required` | The request must arrive over HTTPS. Behind a proxy, list the proxy and its scheme header in [`http.TrustedProxy`](http-trusted-proxy.md). |
| `proxy_headers_invalid` | A trusted proxy sent a scheme or host header that cannot be used. Correct the proxy's configuration. |

`http.server.access_log_actor` (`HTTP.Server.AccessLogActor`, off by default) adds
the account that the request acted as: `guard`, `actor_type` (the model's table,
such as `users`) and `actor_id` (the key). During an impersonation this is the
impersonated account, not the person behind it. It covers every request that a
route's guard authenticated, also on a route with optional authentication, and
also when the route then refused it with 403. A WebSocket upgrade names no actor,
because its guards run later for each channel. So `realtime.http.access_log_actor`
has no effect. The log then holds personal data, so apply your retention rules to
it. Metrics, observers and telemetry never receive the actor.

`.ObserveHTTP(http.RequestObserverFunc(...))` receives the same typed completion
snapshot, including early rejection. It runs synchronously within request
ownership; cancellation cannot release dependencies before it returns. Its context
may already be cancelled. Panics/Goexit are isolated and later observers still
run. Keep callbacks bounded; use middleware for request behavior and existing
provider lifecycle hooks for startup/shutdown. Requests arriving after shutdown
has sealed handler ownership are rejected without invoking completion extensions.

The [consumer test](../../tests/fixtures/consumer/bootstrap/bootstrap_test.go)
exercises two actor models over native HTTP, explicit PostgreSQL tables, default
cache, multipart upload, an image plan and the configured storage disk. These are
framework acceptance fixtures, not a generated starter application.

## Build cost

Configured assembly imports its supported database, cloud, image and
HTTP implementations even when deployment settings disable them. Runtime-disabled
features acquire no resources, but still contribute to Go compilation. Keep using
narrow feature imports and the advanced builder when that build-size tradeoff
matters.

### Observing framework database statements

Pass `application.WithQueryObserver(observer)` alongside other `application.New`
options. It applies to all configured named primary/read pools and database-command
pools, with no process-global observer. Nil and duplicate observers fail before
startup. Keep the callback fast and thread-safe; it borrows the database observer's
existing panic isolation and argument redaction. See [database query observation](database-runtime.md#application-query-observation).
