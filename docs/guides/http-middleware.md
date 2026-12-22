# HTTP middleware

<a id="agent-entry"></a>
## Agent entry

- [Declare and attach middleware](#recipe-attach-middleware)
- [Attach a credential quota](#recipe-credential-quota)
- [Protect credential stores](redis.md#recipe-credential-stores)
- [Make an operation replayable](idempotent-operations.md#recipe-idempotent-endpoint)
- [Configure request locales](validation-messages.md#recipe-configure-messages)

<a id="recipe-attach-middleware"></a>
## Declare and attach middleware

Foundry composes native `net/http` wrappers with typed middleware identities.
Declare dependencies in a constructor, then attach the result to a route or
scope.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `http` as `foundryhttp`, `ratelimit`. Standard-library aliases: `net/http` as `stdhttp`.

`UpdateEndpoint` is the application's typed endpoint for one route (`foundryhttp.Endpoint[Path, Query, Body, Response]` with its own concrete types) and `UpdateHandler` is its handler, `func(context.Context, foundryhttp.Input[Path, Query, Body]) (Response, error)`.

Attach a scope's middleware to an endpoint and register it:

<!-- compiled-source: tests/fixtures/consumer/httpmiddleware/router.go#middleware-scope -->
```go
const RouteTrace foundryhttp.MiddlewareID = "app.route-trace"

var trace = foundryhttp.DefineMiddleware(RouteTrace, func(next stdhttp.Handler) (stdhttp.Handler, error) {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if matched, ok := foundryhttp.MatchedRoute(r.Context()); ok {
			w.Header().Set("X-Matched-Route", string(matched.ID))
		}
		next.ServeHTTP(w, r)
	}), nil
})

var API = foundryhttp.DefineScope("/api", "api").WithMiddleware(trace)

func Router(update UpdateEndpoint, handle UpdateHandler) (*foundryhttp.Router, error) {
	scoped := foundryhttp.ConfigureEndpoint(update, foundryhttp.Within(API))
	return foundryhttp.NewRouter(scoped.Handle(handle))
}
```

For one route, configure its policy before declaring its endpoint:

<!-- compiled-source: tests/fixtures/consumer/httpmiddleware/router.go#middleware-route -->
```go
func Probe(policy foundryhttp.Middleware) foundryhttp.RouteRegistration {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{
		ID: "probe", Method: foundryhttp.GET, Access: foundryhttp.Public,
	}, foundryhttp.StaticPath("/probe"))
	route = foundryhttp.ConfigureRoute(route, foundryhttp.Use(policy))

	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204))
	return endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	})
}
```

The returned endpoint retains the same concrete path/query/body/response types.
Use it for named URLs as well as registration, so prefixes have one source of
truth. `Use(...)` in `ConfigureRoute` or `ConfigureEndpoint` appends to the route's
chain; nested scopes compose parent, child and route chains in that order.

The first middleware is outermost: request execution follows declaration order
and response execution unwinds in reverse. There is no hidden priority sorting.
Factories run inside-out during assembly, once for each chain that holds the
middleware: a scope's factory runs once per route, so create shared state outside
it. They may return configuration errors and must not start I/O or background
goroutines. Duplicate IDs in one composed chain, invalid declarations,
constructor failures and empty handlers fail assembly before a router is
returned.

Route middleware executes after native route matching and before parameter/body
decoding. `MatchedRoute` is available even when middleware short-circuits. It
contains owned route metadata and middleware IDs. A matched route is a routing
fact, not authentication or authorization. A wrapper cannot change the endpoint's
declared access contract merely by adding a header or context value.

For configured global policy, use the application builder:

<!-- compiled-source: tests/fixtures/consumer/httpmiddleware/router.go#middleware-global -->
```go
func GlobalApplication(ctx context.Context, settings application.Settings, policies ...foundryhttp.Middleware) (*application.App, error) {
	return application.New(settings).Use(policies...).Build(ctx)
}
```

Use `ApplyMiddleware(router, ...)` for global transport policy that must also
cover redirects, missing routes and method errors. Global wrappers run before
route matching, so they do not yet have `MatchedRoute`. Route inspection lists
route/scope middleware; it does not infer arbitrary wrappers outside the router.

Assembly rejects these ordering and coverage faults with an actionable error:

- A policy that reads [trusted proxy](http-trusted-proxy.md) results — rate
  limits, CSRF, `PublicURLs`, browser sessions and credential-request checks —
  declared before `TrustedProxy` in one chain, or a route that installs
  `TrustedProxy` beneath such a global policy. Declare `TrustedProxy` first.
- A router whose signed routes, `PublicLinks` pagination or `RequirePublicURLs()`
  routes are not covered by [`PublicURLs`](http-public-urls.md) in the same
  `ApplyMiddleware` call or on the route itself.
- `PublicURLs` declared after `RequirePublicURLs()` in one chain.

The ordering checks inspect the chain applied directly around a router and each
route's own chain. Wrap the router once with the complete global chain. The
idempotent-response requirement applies at every `ApplyMiddleware` call around
an idempotent router, including an already wrapped router or a parent that
dispatches to one through `DefineFallback`. See [idempotent operations](idempotent-operations.md).

On ordinary routes an application wrapper receives the writer supplied by its
outer transport. A custom wrapper that
replaces it must preserve the optional capabilities it needs, such as flushing
or hijacking. Request handling is synchronous: do not use the writer after
`ServeHTTP` returns. Kernel request deadlines, body limits and draining remain
outside application middleware, and middleware does not open implicit database
transactions. Built-in [CORS](http-cors.md), [trusted proxies](http-trusted-proxy.md)
and [security headers](http-security-headers.md) use this same assembly API.

## Migrate global middleware to strict scopes

Foundry checks each strict operation's full chain at assembly, including
global, nested, inherited and actor middleware. Strict routes accept audited
framework configurations that preserve dispatch inputs, request context and the
final response writer. A custom wrapper or raw handler can write its own status
or body. Adding the first strict route under an opaque global wrapper therefore
fails assembly with the middleware ID and the affected operation.

Move a session-page, SSR or other custom wrapper onto the ordinary scopes that
need it. Use the framework facility for trusted proxy, sticky reads, rate
limiting or security headers. Replace a strict scope's cache-only wrapper with
`WithNoStore()`. Keep groups that still use the shared envelope on their
existing cache middleware. When using `ApplyMiddleware`, preserve the router
through Foundry wrappers. An external native wrapper or upstream proxy that
answers directly owns the result clients receive.

On strict operations, custom rate-key and locale callbacks get an isolated
request view with the callback context, method, URL, host, request target,
headers and the available client/peer attribution. Use these callbacks to
return a key, a language preference or an error. Mutating the view cannot
reroute the request. Body reads, `GetBody`, mutable form data and trailers are
unavailable at this stage. Put body-dependent work after bounded decoding.

A selected strict failure bypasses conditional and compression negotiation,
including when the client refuses identity encoding. A prepared success may
still become a shaped 406 or 503. Session and refresh cookies staged for a
success are published only if the final status permits them. An applicable
endpoint 401 can still clear its refresh cookie.

Configured locale selection belongs to [validation messages](validation-messages.md#recipe-configure-messages).
Cookie-authenticated unsafe requests also need [origin and CSRF protection](browser-sessions.md); CORS does not provide that protection.
Use the [typed idempotency adapter](idempotent-operations.md#recipe-idempotent-endpoint) for supported replayable operations. Middleware must not decode the request body or implement a second replay store.

<a id="recipe-credential-quota"></a>
## Typed rate limiting

`CredentialGroup` attaches an IP rate limit to a route scope nested under `parent`; `limiter` is the application's bound typed quota:

<!-- compiled-source: tests/fixtures/consumer/httpmiddleware/router.go#middleware-credential-group -->
```go
func CredentialGroup(parent foundryhttp.Scope, limiter ratelimit.Limiter[netip.Addr]) foundryhttp.Scope {
	return foundryhttp.DefineScope("/credentials", "credentials").Within(parent).
		WithMiddleware(foundryhttp.RateLimitByIP(limiter))
}
```

Use [RateLimit or RateLimitByIP](rate-limiting.md) with a bound typed quota. The
framework reuses trusted attribution, emits shared 429/503 error contracts, and
keeps the native handler inputs after admission. Install TrustedProxy first when
forwarded IP attribution is required; assembly rejects the reverse order.

`RateLimitByIP` keys IPv4 clients per address and IPv6 clients per /64 network,
because one IPv6 subscriber usually controls a whole /64. Use
`RateLimitByIPWith(limiter, foundryhttp.IPRateLimitOptions{IPv6Prefix: 56})` to
change the grouping (IPv4 1–32, IPv6 1–128; zero selects the default).

Every 429 from `RateLimit` or `RateLimitByIP` carries `Retry-After` (at least one
second) together with `X-RateLimit-Limit`, `X-RateLimit-Remaining` and
`X-RateLimit-Reset`. A handler that calls a limiter itself can return
`foundryhttp.RateLimitExceeded(decision)` (optionally wrapped); the shared error
writer then sends the same headers from that denied decision. An allowed
decision passed to it is an internal error. A bare `RateLimited` error carries
no retry information, so its 429 has no `Retry-After`.
