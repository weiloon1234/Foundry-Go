# Protected production diagnostics

`diagnostics.Runtime` borrows the application's recorder, its maintenance gate and
an explicit `health.Registry`. It starts no listener or background task and does
not dump configuration, credentials, SQL or arbitrary error messages. Readiness and
status report the application gate's mode even when observability is disabled.

For an already built app, call `diagnostics.New(app, probes, config)`. During
normal application assembly, register `health.Module`, then `diagnostics.Module`
with the readiness service key and its provider in `requires`. Resolve the
diagnostics service in the ordinary HTTP handler factory. The module binds the
actual application lifecycle during boot; a view resolved during Build reports
`Prepared`. See the [consumer composition](../../tests/fixtures/consumer/tooling/production.go).

`diagnostics.Route` accepts only a concrete authenticated GET route with no path
parameters. Apply `Permissions` and any required token scopes using the normal
typed authentication API before binding. Anonymous/public/optional-auth route
types cannot be substituted. Authentication and permission checks run before any
readiness probe or diagnostics capacity acquisition. HEAD uses the same policy
and status while omitting the body.

| Endpoint | Behavior |
| --- | --- |
| Liveness | Reads lifecycle state only; dependency failure and maintenance do not fail it. A stopped app returns 503. |
| Readiness | Requires a running app, serving maintenance gate and successful configured probes; otherwise returns 503. |
| Status | Returns lifecycle state and the bounded observation snapshot. |
| Metrics | Writes the recorder's Prometheus text snapshot. |
| Profile | Opt-in `runtime/pprof` capture; see below. |

All responses use `Cache-Control: no-store`. Dependency error payloads never enter
readiness output. The runtime checks lifecycle and maintenance again after the
dependency check. A ready result requires a running app and a serving gate at
that point. Dependency checks start only while the application is running and the
gate is serving. `diagnostics.Route` never creates a public route.

## Local failure text

Production diagnostics never include error text. `http.failure_text.enabled`
(`settings.HTTP.FailureText.Enabled`, off by default) adds the error chain's
messages, bounded to 4 KiB, as `error_text` to the log record of a request's
server failure, a job attempt that failed in a worker and a failed scheduled run,
for local diagnosis. A worker or scheduler process uses it with `http.enabled` off. It never
reaches the response, the queue, observations, telemetry or error reporters.
`Build` refuses it in every process unless the namespace environment
is exactly `development` or `testing`, and no other key overrides that. See
[see why a request failed](isolated-http-tests.md#recipe-failure-cause).

## Public probes

`diagnostics.PublicProbe(runtime, id, path, endpoint, options...)` registers an
unauthenticated GET route for load balancers and orchestrators, for the Liveness
and Readiness endpoints only. Liveness performs no dependency checks. Readiness
applies the lifecycle, maintenance and dependency rules above. It reads lifecycle
and maintenance state live and caches only the dependency result from one check
reused for `diagnostics.ReadinessCache(ttl)` (default one second, 100ms to one
minute). The request that finds the result expired starts a shared check. Other
requests get the previous answer if one is available. The probe timeout bounds
the check, which continues if the initiating request cancels. Application
shutdown cancels the check. Public probes do
not use the diagnostics operation slots of authenticated routes. Bodies are only
`{"status":"up"}`/`{"status":"down"}` or `{"status":"ready"}`/`{"status":"unavailable"}`
with 200/503; no states, probe IDs or errors are exposed. Configured assembly
mounts them with `http.probes.liveness = true` (path `/up`) and
`http.probes.readiness = true` (path `/ready`, cached for
`http.probes.readiness_cache`); both paths are exempt from a paused gate, so a
paused instance stays live while reporting unavailable. Readiness fails during the
lame-duck stop delay because the application is in `Stopping`.

## Profiling

The Profile endpoint serves `runtime/pprof` data through an authenticated
`diagnostics.Route`. It is disabled unless `diagnostics.Config.Profiling` is true;
binding it otherwise fails route registration. `net/http/pprof` is not imported,
so nothing is registered on `http.DefaultServeMux`. Query parameters: `name`
(`heap` by default, `goroutine`, `allocs`, `block`, `mutex`, `threadcreate`, `cpu`
or `trace`), `seconds` (1-20, default 5, for `cpu`/`trace`) and `debug=1` for the
text form of named profiles. Unknown or repeated parameters return 400. One
profile runs at a time per runtime; another request, or a process-wide profiler
already in use, returns 503 with `Retry-After`. Capture holds a diagnostics slot
for its duration, so keep `seconds` below the route's request timeout.

Diagnostics callbacks borrow dependencies, so those dependencies must remain alive
until native HTTP handler ownership drains. The readiness module additionally
owns context-ignoring probe callbacks after a timed-out readiness request returns.
The diagnostics HTTP adapter allows `Config.MaxConcurrent` simultaneous
operations: 8 with `diagnostics.DefaultConfig()`, 64 at most. A zero `Config` is
refused. Exhaustion returns 503 without blocking. Probe slots,
recorder series/queues and HTTP connection/request ceilings have separate bounds.

## Find the process that holds a lock

This query names the PostgreSQL session that a waiting one waits for. Run it as a
superuser or as a member of `pg_read_all_stats`; another role sees the details of its own
sessions only:

```sql
SELECT waiting.pid AS waiting_pid, holding.pid AS holding_pid,
       holding.usename, holding.datname, holding.application_name, holding.client_port,
       holding.state, now() - holding.xact_start AS transaction_age
FROM pg_stat_activity AS waiting
CROSS JOIN LATERAL unnest(pg_blocking_pids(waiting.pid)) AS blocker (pid)
JOIN pg_stat_activity AS holding ON holding.pid = blocker.pid;
```

On a server of the deploy tools, `usename` and `datname` name the project and the
environment, because each has its own role and database. `client_port` leads to the
process. On the machine where the application runs, with the port in place of `54321`:

```sh
sudo ss -tnp 'sport = :54321'
```

The output ends with the name and `pid` of the process. `systemctl status PID` then names
its unit, such as the server, the worker or the scheduler.

`services.database.slow_query_threshold` logs each statement that takes at least this long.
When application code started it, `call_site` names the file and line. The setting applies to
every connection that has no `slow_query_threshold` of its own. On a managed server set it with
`ACTION=config`, for example `APP__SERVICES__DATABASE__SLOW_QUERY_THRESHOLD=1s`: the deploy tools
write the connections themselves. See
[statement instrumentation](database-runtime.md#statement-instrumentation).

## Access during maintenance

Add protected diagnostics URLs to `ServerConfig.MaintenanceReadPaths` so operators
can inspect a paused application through its existing listener. Derive the URLs
from the same route descriptors used for registration. Up to 16 exact canonical,
unescaped static paths are allowed. This exception accepts only GET/HEAD and
continues to enforce auth, policies, body/header limits and request capacity.
It does not permit writes or override actual server shutdown. Prefixes, encoded
aliases and caller-controlled headers do not create an exception.

Readiness and liveness answer different questions: a database outage should remove
an instance from serving traffic without continually restarting a healthy process.
Inspect explicit dependency diagnostics under the same operational authorization
when deciding whether a failed readiness dependency needs repair.

See [readiness and maintenance](readiness-and-maintenance.md) and
[shared observations](observability.md) for callback ownership and export budgets.
