# Readiness and maintenance

Readiness checks and maintenance admission share the application lifecycle.

<a id="agent-entry"></a>
## Agent entry

- [Declare dependency readiness](#recipe-declare-readiness)
- [Pause or resume admission](#recipe-maintenance-admission)
- [Operate a fleet](production-operations.md#recipe-rolling-termination)

<a id="recipe-declare-readiness"></a>
## Declare dependency readiness

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`.

Use the feature callback to return concrete dependency probes. Resolve dependencies
at construction and retain them in the probes. Configured health must be enabled
for these probes to run. Public probes expose status only; dependency identities
and typed states belong behind diagnostic authorization.

<!-- compiled-source: tests/fixtures/consumer/tooling/readiness.go#feature-readiness -->
```go
func WithDatabaseReadiness(builder *application.Builder) *application.Builder {
	return builder.Features(func(services application.Services) (application.FeatureDeclarations, error) {
		db, err := services.Database()
		if err != nil {
			return application.FeatureDeclarations{}, err
		}
		return application.FeatureDeclarations{Readiness: db.ReadinessProbes("database.primary", "database.read")}, nil
	})
}
```

`health.Registry` owns typed dependency probes. `NewRegistry` validates IDs,
duplicates and resource bounds without running checks. `Check(ctx)` returns a
report in declaration order, with `Up`, `Down`, `TimedOut`, `Cancelled`,
`CallbackFailed` or `Closed` states. A dependency error makes readiness false;
its message and unwrapped cause are absent from reports. A cancelled whole
check returns its context error and the result states gathered so far.

Probes within one check run concurrently, each under its own `ProbeTimeout` and
all under one `CheckTimeout`; results keep declaration order, so one slow
dependency does not delay the others. `MaxConcurrent` bounds accepted callbacks
across every concurrent readiness request. A probe that ignores its timeout keeps
its slot until it actually exits. Other probes wait for a slot within their own
deadlines. `Close` seals admission; its context bounds the caller's wait. `Done`
closes only after all callbacks have exited.

`health.Module` resolves probes through the normal service graph. Declare the
probed providers in `requires` so readiness callbacks drain before those shared
resources close. It creates no separate server. Database
`ReadinessProbes(primary, read)` supplies checks for the primary and configured
read endpoint. See the [consumer composition](../../tests/fixtures/consumer/tooling/routing.go).

`health/checks` adapts other services using only their public APIs:
`checks.Disk(id, disk, checks.DiskProbeKey())` stats one (normally absent) object
key through the disk's read path and never writes or lists. A missing key or a
403 counts as answered: without `s3:ListBucket`, S3 answers 403 for a missing
key, and a HEAD response carries no error code to tell that apart from rejected
credentials, so the probe proves only that the endpoint answers (a network
failure is Down) while credential failures surface through ordinary operations.
A HEAD of a missing S3 bucket returns the same plain 404 as a missing key, so the
probe reports Up for a wrong bucket name; `deploy:storage-probe` writes, reads
and deletes, and finds it. Grant `s3:GetObject` on the probe key plus
`s3:ListBucket` (it may be limited to the key's prefix) to receive 404s instead.
`checks.Mailer(id, mailer)` reports whether a mailer still admits submissions
without contacting its transport, because mail drivers expose submission only.
The realtime hub's `Hub.Probe` reports its local serving/cluster-stream state. Configured assembly
adds database/Redis probes and, when realtime is enabled, the `realtime` hub probe
with `features.health.configured_connections`; `configured_storage` and
`configured_mail` add disk and mailer probes.

Readiness reports describe dependency availability. Process liveness and the
application's startup/draining state are separate inputs to the final transport
response; a dependency outage alone must not trigger a process restart loop.

<a id="recipe-maintenance-admission"></a>
## Control maintenance admission

Inputs: `app *application.App`, `paused bool`.

Pause or resume new work:

<!-- compiled-source: tests/fixtures/consumer/tooling/readiness.go#pause-admission -->
```go
app.Maintenance().Set(paused)
```

`Set` changes only this process. With a shared maintenance store that holds a
record, a later poll replaces it with that record; use `maintenance.Publish` or
the `down` and `up` commands for a change that lasts across the fleet.

`maintenance.Gate` controls new work admission. Its zero value serves normally.
`Set(true)` pauses, `Set(false)` resumes, and `Drain()` permanently closes
admission. `Apply(state)` applies an operator `maintenance.State` (down flag,
Retry-After, public message, bypass secret digest, allowed networks and
exemption rules); `maintenance.New(policy)` adds configured exemptions and
networks. `Admit()` returns immediately for request transports; `Wait(ctx)`
allows workers to wait for resumed admission without polling. A gate does not
cancel existing work, dispose resources, create goroutines or bypass auth.
Every application owns exactly one gate, whether or not observability is enabled;
`foundation.WithMaintenance` supplies it, the runtime context carries it
(`maintenance.FromContext`), and a configured recorder shares it. Managed kernels
consult it. HTTP rejects new requests with 503. With the shared presentation,
while paused, GET and HEAD requests
to extensionless paths whose bounded `Accept` explicitly lists `text/html` with
`q>0` receive a built-in, brand-less HTML maintenance page with the escaped operator
message or a default notice. API clients keep the standard JSON error envelope.
Both representations send `Vary: Accept` and configured `Retry-After`; HTML adds a
Content Security Policy permitting only the built-in style by its SHA-256 hash.
HEAD sends headers only.

A pause signs nobody out. While it lasts, a
[generated portal session](client-contracts.md#recipe-session-coordination) that needs
a new access token rejects the call with the 503 and keeps its session. Open portals
go on with the first call after `up`, also in a tab that was loaded during the pause.

For a selected strict operation, the kernel sends the mapped `unavailable`
code at 503 even when a browser requests HTML. The JSON contains only the
declared field. Operator text and request IDs stay out of the body. A pause
retains its configured `Retry-After` (up to 86,400 seconds), `Vary: Accept` and
maintenance reporting. A successful bypass exchange still returns a 303 and
cookie. Configured applications use the same trusted-proxy declaration for the
maintenance allow-network decision and the downstream IP quota.

Draining and capacity refusal also use the selected operation's mapped 503.
After admission seals, Foundry can write the prepared response without
creating a request ID or reserving a handler slot. Shutdown waits for previously
admitted callbacks, writes and observation to finish within its grace period.
A callback or transport write can outlast that wait.

Workers wait before reserving jobs; schedules stop admitting occurrences
without advancing their pending time, then apply their existing catch-up policy
on resume. A schedule declared with `EvenInMaintenanceMode` is still admitted.
The CLI kernel rejects execution before constructing a command handler unless the
command is declared with `AllowDuringMaintenance()` or invoked with the leading
`--during-maintenance` flag (never while draining). `console.Standalone` and
`console.Configured` commands run outside an application, so maintenance does not
stop them. WebSockets
reject new upgrades and domain messages while allowing existing peers to
unsubscribe and release resources. These checks preserve admitted work and do not
retroactively revoke a reservation or active callback.

A `maintenance.Store` shares one State across a fleet. `maintenance/cachestore`
stores it in any configured cache store (Redis or PostgreSQL for several hosts;
a configured `maintenance.store` cannot use the `null` driver, which retains
nothing, and the `down`, `up` and `maintenance:status` commands refuse a `memory`
store, which only one process can read);
`maintenance.Watch` polls it into the local gate, which remains the only thing
admission reads. An absent record leaves the local gate unchanged, and a store
outage keeps the last applied state. `maintenance.Publish` saves and applies a
State in the issuing process. Exemptions, allowed networks and bypass cookies only
affect a paused gate: draining still rejects everything.

HTTP admission runs before the middleware chain. With
`http.WithAdmissionProxy(trustedProxy)` (configured applications pass their global
`TrustedProxy` automatically) allowed networks match the client address that
`TrustedProxy` resolves and the bypass cookie is `Secure` when the trusted public
scheme is https; without it they match the socket peer and native TLS, so behind
a load balancer an allowed private subnet would admit every client. A bypass
cookie is sealed with `Policy.Keys` (configured applications use their encryption
key ring) and bound to the secret's digest, so reading the shared store, which
holds only the digest, never lets anyone mint one, and every instance sharing the
keys accepts it. Without keys a cookie is signed with a key local to the issuing
process and is valid only there.

Application shutdown drains the gate before cancelling managed work. A manually
drained standalone scheduler admits nothing further; its owner still calls Stop.
Pausing does not suspend lease renewal, heartbeats, response consumption or other
infrastructure needed by already admitted work. HTTP diagnostics exceptions are
explicit GET/HEAD paths and preserve normal authorization. See
[protected diagnostics](production-diagnostics.md) and
[shared observations](observability.md).
