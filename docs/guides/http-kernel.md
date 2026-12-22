# HTTP kernel

The HTTP kernel integrates standard `net/http` handlers with Foundry's
[application lifecycle](foundation.md). This guide covers server ownership and
request deadlines. [Typed endpoints](http-endpoints.md)
compose generated input and response contracts on this same kernel.

## Application registration

Declare a typed server key and register `http.Module` with a handler constructor.
The constructor receives the existing `foundation.Resolver`; resolve concrete
domain services once here and pass them to handlers. It runs during `Build`,
without binding a port. Only `app.Run(ctx, foundation.HTTP)` binds the listener,
after all providers have booted. Selecting a worker or another kernel leaves the
HTTP listener unopened.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `foundation`, the root package `github.com/weiloon1234/Foundry-Go` as `foundry`, `http` as `foundryhttp`. Standard-library aliases: `net/http` as `stdhttp`.

Inputs: `ctx context.Context`, `handler stdhttp.Handler`.

<!-- compiled-source: tests/fixtures/consumer/httpkernel/server_recipe.go#http-kernel-1 -->
```go
serverKey := foundation.NewKey[*foundryhttp.Server]("app.http")
config := foundryhttp.DefaultServerConfig()
config.Address = "127.0.0.1:8080"
module := foundryhttp.Module("http", serverKey, config,
	func(resolver foundation.Resolver) (stdhttp.Handler, error) {
		return handler, nil
	},
)
app, err := foundry.New().Register(module).Build(ctx)
if err != nil {
	return err
}
return app.Run(ctx, foundation.HTTP)
```

Here `foundryhttp` imports `github.com/weiloon1234/Foundry-Go/http`, `stdhttp` imports
`net/http`, and `foundry` imports the framework root. This is native handler
interoperability; it does not infer request/response schemas or expose model
fields as JSON. The independent [consumer fixture](../../tests/fixtures/consumer/httpkernel/kernel_test.go)
compiles public registration and tests injected service ownership through real TCP
requests.

`Prepare(handler, config, logger)` supports standalone server ownership. It needs
an explicit `*slog.Logger` and opens no resources. Start it with `server.Run(ctx)`.
A module-created server must run through its application. Both forms permit only
one startup attempt; prepare a new server for a deliberate retry.

## Configuration and readiness

`DefaultServerConfig` returns explicit defaults that may be modified before
construction. Timeouts and `MaxHeaderBytes` must be positive. Read/write/header
and idle timeouts bound native connection I/O. `RequestTimeout` separately bounds
the request context after admission. It defaults to 25 seconds, leaving time
within the default 30-second native write timeout for a cooperative response.
Earlier parent deadlines remain in effect. Completion cancels the derived
context and releases its timer without canceling its parent.

Cooperative handlers, database operations and outbound calls receive the same
context. Its expiry does not kill Go computations or release application
resources while code is still using them. Native I/O deadlines and connection
shutdown own blocked network operations. Raw handlers own their timeout response.
Typed endpoints return 408 only when the deadline expires while the request is
still being read or decoded; a later deadline is the server's own budget and
returns 503, and a handler's completed success or returned error is never
replaced by a timeout (see [typed endpoints](http-endpoints.md)). A timeout does
not undo committed domain work.
[Request-body limits, attribution and typed error responses](http-requests.md)
apply independently of the context deadline.

The kernel applies `RequestTimeout` and `MaxBodyBytes` as defaults. A route
declared with `Timeout` or `BodyLimit` replaces them after route matching:
a longer route deadline starts at admission, keeps request values, client
disconnect and forced-shutdown cancellation, and extends the native connection
read/write deadlines by the same slack the kernel configuration has. A router
that declares larger body limits raises only the kernel's early declared-length
check. Every other route keeps the `MaxBodyBytes` limit: a larger declared length
gets 413 before the handler runs, and reading a body without a declared length
fails past the limit. `ApplyMiddleware` retains this router ceiling.

Global response wrappers such as `Compression`, `ETags` and `BrowserSessions` run
outside the router but observe the matched route's effective budget: while the
route runs, its own deadline (for example a `Timeout` event stream or long
download) applies instead of the kernel `RequestTimeout`; once a typed handler
succeeded, an error response is being written (`WriteError`) or a route's
handler returned, only client disconnect and forced shutdown end the delivery. Work after an expired deadline, such as opening a
download source, keeps that real cancellation.

Every 5xx shared error response (a typed endpoint failure or `WriteError`) is
logged with a redacted diagnostic except admission rejections: capacity exhaustion (`fault.Overloaded`), a closing
server (`fault.Closed`) and the unavailable responses for draining and maintenance
are counted as rejected request outcomes but are neither described nor logged per
request, which would amplify load while the server is saturated. A request whose
client already went away is not logged either. A 5xx status that a raw handler
writes itself does not produce this diagnostic.

For an operating-system-assigned port use `127.0.0.1:0`. Resolve the module's
server key and call `server.Ready(ctx)` to await the actual bound address or the
startup error. The caller can cancel this wait. Readiness records a successful
bind; it is not a continuing health check or a trusted public origin. The current
server binds plain TCP HTTP; TLS and proxy configuration require their explicit
transport integration.

## Shutdown and raw handler behavior

Kernel cancellation stops new handler admission and begins the configured
shutdown grace. Active request contexts retain their values and remain usable
during that grace, subject to their existing request deadlines. If the shutdown
grace expires, Foundry cancels them and closes ordinary server
connections. `Run` still waits for admitted handlers to actually exit, keeping
their application dependencies alive. `Done` closes only at that point. An
application caller's shorter shutdown deadline bounds its wait, not ownership.

Raw handlers receive the standard response writer, which the kernel may wrap to
observe the response. Streaming and `ResponseController` capabilities are
preserved. A panic aborts the response and produces a
safe diagnostic without the panic payload; `http.ErrAbortHandler` remains silent.
Foundry does not append an error document to a response a raw handler may already
have started. Typed endpoints prepare responses before committing headers. The
[built-in typed error response](http-requests.md) is available to raw handlers.

A hijacked connection is no longer owned by the standard server. Foundry retains
the synchronous handler's lifetime and applies the same grace to its context.
Raw code must own and close a hijacked connection, and work it launches after
returning needs a separate application lifecycle owner. Framework-managed
WebSockets and their distributed shutdown are owned by the realtime hub.
[Plain WebSockets](websocket-plain.md) are drained by this server's shutdown. These
boundaries follow the standard server's [shutdown contract](https://pkg.go.dev/net/http#Server.Shutdown).

Focused race tests cover normal requests, graceful completion, forced connection
closure with unfinished handlers, hijacked handler cancellation, binding failure,
single-use startup, raw panic/abort/Goexit, and application dependency retention.
Production admission: `MaxConnections` defaults
to 4,096 accepted connections and reserves capacity before native Accept, including
slow header readers. Additional peers wait in the OS listen backlog. Hijacks keep
their connection permit until their explicit owner closes them. The listener's
closure stops admission without claiming those transferred connections have ended.
`MaxConcurrentRequests` defaults to 1,024 live handlers. A request that finds no
free slot waits in arrival order for at most min(`RequestTimeout`, 5s); if none
frees, or its context ends during the wait, it returns 503 `unavailable` with
`Retry-After: 1`. Shutdown ends waits immediately, without `Retry-After`. Routes
with their own [upload pool](http-uploads.md) (`MultipartAdmission`) are bounded by
that pool instead.
Cancelled handlers retain their slot until actual return. Zero on either field
selects its default; both have a maximum of 1,048,576. These are configurable
resource ceilings, not a claim that every maximum fits every host. Handler
lifetime and drain tracking use atomic counters rather than a shared lock.

Server configuration snapshots its maintenance-path slice. Read-only operational
exceptions, trace trust and shared metrics are described in
[production diagnostics](production-diagnostics.md) and
[observability](observability.md). Native optional writer capabilities remain
available through the same response-control adapter used by compression and ETags.
