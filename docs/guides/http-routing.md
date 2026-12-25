# Typed routes and named URLs

Route descriptors bind a semantic ID, method and concrete path type. Reuse one
descriptor for registration and URL generation. The independent
[consumer fixture](../../tests/fixtures/consumer/httpkernel/routes_test.go)
demonstrates this API through real HTTP requests.

For ordinary path structs, [generate the bindings](http-path-generation.md) from
`//foundry:path` declarations. The explicit primitives below remain useful for
custom `PathCodec` implementations.

The application owns `Member` and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `http` as `foundryhttp`, `model`. Standard-library aliases: `net/http` as `stdhttp`.

<!-- compiled-source: tests/fixtures/consumer/httpkernel/route_recipe.go#member-url-path -->
```go
// MemberPath binds the URL segment to the concrete member key.
type MemberPath struct {
	Member model.ID[Member]
}
```

Inputs: `member Member`.

<!-- compiled-source: tests/fixtures/consumer/httpkernel/route_recipe.go#http-routing-1 -->
```go
MemberShow := foundryhttp.DefineRoute(
	foundryhttp.RouteSpec{
		ID:     "members.show",
		Method: foundryhttp.GET,
		Access: foundryhttp.Public,
	},
	foundryhttp.DefinePath("/members/{member}",
		foundryhttp.Param("member", foundryhttp.ModelIDPath[Member](),
			func(path *MemberPath) *model.ID[Member] { return &path.Member }),
	),
)
MemberShow = foundryhttp.ConfigureRoute(MemberShow, foundryhttp.Within(foundryhttp.DefineScope("/api", "api")))

// The URL is /api/members/<member UUID>.
return foundryhttp.RouteURL(MemberShow, MemberPath{Member: member.ID})
```

Here `Member` is the consumer's model, `model` is Foundry's model package and
`foundryhttp` aliases Foundry's HTTP package. An ID owned by a different model
cannot be assigned to `MemberPath.Member`. Another concrete path type cannot be
passed to `foundryhttp.RouteURL` for `MemberShow` or to its handler. The path codec
rejects zero model IDs at runtime. Decoding an ID does not fetch its model or
authorize access.

## Explicit registration

`foundryhttp.HandleRaw(MemberShow, handler)` requires a
`func(http.ResponseWriter, *http.Request, MemberPath)` callback. The native
transport objects remain available while the path is already decoded and typed.
Pass its registration to `foundryhttp.NewRouter`. The returned router is a
standard `http.Handler`, suitable for the [HTTP kernel](http-kernel.md) or standard
HTTP testing tools.

`HandleRaw` explicitly leaves request bodies and response payloads under handler
control. Route inspection records that boundary as `Raw: true`; client exporters
cannot infer a typed DTO from arbitrary response writes. [Typed endpoints](http-endpoints.md) reuse these route/path declarations with
generated request/response descriptors, automatic validation and a concrete
domain handler. The common generator emits
the field selectors above from handwritten path structs, using the same runtime
primitives and grammar.

`NewRouter` validates all registrations before returning a usable router. Duplicate
route IDs, missing parameter bindings, invalid declarations and ambiguous native
patterns return ordinary classifiable errors. A refused endpoint or raw route names its
method, path and ID, for example
`GET /countries (countries.index): invalid: endpoint requires a handler`.
When the mistake is in the route itself, in its scope or in an option before `Within`,
the path and name of the scope can be missing. A duplicate ID and an ambiguous pattern
name only the ID. Registration order cannot choose a
winner for an ambiguous overlap. There is no global router or default mux mutation.

Every route explicitly declares `Public` or `Guarded`. A guarded declaration may
construct URLs, but handler registration requires the matching typed
[authentication adapter](authentication.md). Unbound guarded routes and unknown
access values are rejected. Ordinary typed endpoints support required or optional authentication. [Authenticated raw routes and signed endpoints](authentication.md) preserve the same concrete actor and route contracts.

<a id="recipe-route-guard-alternatives"></a>
## Guard alternatives

A guarded route can require any complete scope/permission alternative through
`http.AnyOf(http.AllOf(...), ...)`. Pass the same `AccessRule[M]` to typed endpoints,
native routes, signed endpoints and pagination. Each branch retains the actor's
model type. `Scopes` and `Permissions` inside one branch mean AND; branches mean OR.

See the [typed declaration and failure semantics](authentication.md#recipe-any-of-guards).
Requirements run before request decoding. Passing a branch does not bypass model
binding, tenant/resource authorization or a table's policy. Do not implement OR
by catching `Forbidden` from an arbitrary callback: authority failures can also
match that error. The framework distinguishes scope mismatch and normal permission
denial from terminal failures at their existing auth owners.

## Path values and scopes

`StringPath[T]()` retains ordinary or named string types such as `MemberCode`.
`IntegerPath[T]()` checks the concrete signed/unsigned integer width, preserving
named natural-key types. Integer input uses canonical decimal spelling without
whitespace, a plus sign or leading zeroes. `ModelIDPath[M]()` retains UUID ownership.
`BoolPath[T]()` accepts exactly `true` or `false`. `TextPath[T, *T]()` reuses
existing text codecs, including enum membership, exact decimals and temporal
representations. Custom `PathCodec[V]` implementations provide typed `Parse` and `Format` methods.
`FloatPath[T]()` preserves native/named floats with finite-value checks and
destination-width rounding. Codecs and field selectors must be deterministic
and safe for concurrent use. See [URL scalar and callback behavior](http-url-scalars.md)
for float syntax, error recovery and cancellation ownership.

`StaticPath("/health")` declares an exact path with the concrete `NoPath` type.
Parameters use `{name}`. A final `{rest...}` explicitly matches a subtree and can
receive empty text. An ordinary trailing slash matches exactly, including `/`;
it does not implicitly register a subtree.

`DefineScope("/api", "api")` supplies literal path and route-ID prefixes.
`Within` returns a new descriptor, leaving the original intact. Scopes can nest;
reuse the returned route so URLs include the same prefixes as registration.
Path prefixes with parameters belong in a concrete typed path declaration.
Within a scope, an empty pattern such as `StaticPath("")` names the scope root
itself (`/api`), while `"/"` keeps its exact trailing slash (`/api/`). An empty
pattern is invalid outside a nonempty path scope.

URL generation produces a relative path and escapes parameter values once.
Slashes inside a single parameter are encoded. A single parameter rejects an
empty value, control characters, invalid UTF-8, and values equal to `.`, `..`,
or `/`. A value such as `../../etc/passwd` can occupy one encoded segment.
Validate the decoded value before using it as a file name. Incoming encoded
slash-only segments return 400 before route selection. Catch-all values retain
their segment boundaries and reject `.`, `..`, and empty interior or trailing
segments. No incoming Host or forwarding header chooses the URL origin.

## Native behavior and inspection

The native Go router owns method matching, pattern precedence and canonical
redirects. GET also matches HEAD; an explicit HEAD route can override that match.
CONNECT tunneling is outside this origin-form route API. The legacy
`GODEBUG=httpmuxgo121=1` router mode is rejected because it disables these method
and wildcard contracts.

Outside a fallback, unmatched paths and methods use Foundry's shared JSON error envelope.
A 405 retains the native `Allow` header. Malformed path input returns 400, while
a broken field selector returns a private 500. When run through the kernel, its
safe diagnostic retains the injected logger, route ID and request ID. Panic
payloads are scrubbed before logging. The kernel adds the same request
identity described in [HTTP request handling](http-requests.md). HEAD error
responses omit their bodies. Native relative redirects retain their method and
query semantics.

### Strict operation selection

A router with strict operations looks up the native match using the request's
actual method, host and URL before Foundry admission. An implicit HEAD follows
GET and an explicit HEAD route takes precedence. Only an actual OPTIONS route
can select its own policy during a CORS preflight. The requested method in a
preflight header does not select an operation. A native redirect keeps its
original owner. A slash-only escaped segment is ambiguous, while an encoded
slash inside a parameter can be a valid match.

A strict scope makes no claim on every URL under its prefix. A typed binding
can return a shaped 404 on a matched operation. An unknown path still reaches
the existing fallback, SPA or shared 404, and a wrong method retains the shared
405 and native `Allow`. An ordinary upload whose redirect destination is full
can receive the existing shared 503. A redirect to a strict upload does not
reserve its capacity. The canonical strict upload receives that operation's
presentation if admission rejects it.

Selection makes the policy available for early responses. Dispatch publishes
`MatchedRoute`, actor and audit attribution at their usual stages. For a
standalone server, retain the router for `manifest.Sources.HTTP`, serve the
wrapped handler, and pass the same trusted-proxy declaration to
`WithAdmissionProxy` during server preparation. The configured builder does
this when global `TrustedProxy` middleware is installed.

The example places four work-service operations under a strict policy. The
three application operations keep the shared body and their scope-local
cache middleware. The queue probe has its own strict policy. Each work route
keeps its typed header, direct errors, limiter and 4 KiB or 64 KiB request
ceiling. The service's typed JSON successes use at most 16 KiB and 31 child
levels, preserving any tighter limits. The middle application operation uses
an empty relative path so it matches the scope root exactly.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/work_requests.go#configured-work-requests -->
```go
// WorkApplication assembles public work reservations and their client contracts.
func WorkApplication(ctx context.Context, settings application.Settings, proxy foundryhttp.TrustedProxyConfig, store *ratelimit.Store, verify WorkInvitation) (*application.App, error) {
	if verify == nil {
		return nil, errors.New("work application requires an invitation verifier")
	}
	parent := foundryhttp.DefineScope("/api/work/v1", "work")
	service := workServiceScope(parent)
	applications := foundryhttp.DefineScope("/applications", "applications").Within(parent).WithMiddleware(workApplicationNoStore)
	reservations := &workReservations{byPurpose: map[string]map[string]bool{"build": {}, "review": {}, "external-review": {}}}
	ordinary := foundryhttp.DefaultEndpointLimits()
	strict := ordinary
	strict.Response.Bytes = min(strict.Response.Bytes, 16_384)
	strict.Response.Depth = min(strict.Response.Depth, 31)
	return application.New(settings).Use(foundryhttp.TrustedProxy(proxy)).HTTP(func(application.Services) ([]foundryhttp.RouteRegistration, error) {
		return []foundryhttp.RouteRegistration{
			reserveWork.register(service, store, strict, reservations.reserve, notAuthorized, reservationConflict, purposeMismatch, temporarilyUnavailable),
			approveWork.register(service, store, strict, reservations.approve, unknownReservation, approvalDenied, alreadyApproved),
			inspectWork.register(service, store, strict, reservations.status, unknownReservation),
			releaseWork.register(service, store, strict, reservations.release, unknownReservation, approvalRequired),
			startWork.register(applications, store, ordinary, verify.application(reservations.reserve), invitationRequired, invitationInvalid, purposeUnavailable, nameTooLong, nameInvalid, applicationExists),
			submitWork.register(applications, store, ordinary, verify.application(reservations.approve), invitationRequired, invitationInvalid, purposeUnavailable, nameTooLong, nameInvalid, applicationExists, unknownReservation),
			statusWork.register(applications, store, ordinary, verify.application(reservations.status), invitationRequired, invitationInvalid, purposeUnavailable, nameTooLong, nameInvalid, unknownReservation),
			queueRegistration(parent),
		}, nil
	}).Build(ctx)
}
```

`router.WithFallbacks(declarations...)` returns an independent router view with
unmatched-request owners. Use `DefineFallback` for a native `net/http.Handler`,
or `AssetMount.Fallback` for assets with SPA/navigation composition.

<!-- compiled-source: tests/fixtures/consumer/httpassets/fallback.go#router-fallback -->
```go
func RouterFallback(router *foundryhttp.Router, handler stdhttp.Handler) (*foundryhttp.Router, error) {
	root, err := foundryhttp.ParsePathPrefix("/")
	if err != nil {
		return nil, err
	}
	api, err := foundryhttp.ParsePathPrefix("/api")
	if err != nil {
		return nil, err
	}
	config := foundryhttp.DefaultFallbackConfig()
	config.Exclude = []foundryhttp.PathPrefix{api}
	return router.WithFallbacks(foundryhttp.DefineFallback("pages.missing", root, handler, config))
}
```

Native route matches and redirects run first. A native 405 retains its exact
`Allow`; fallback methods never enter the native route table. Only a native 404
selects a fallback. A handler-generated 404 is final.

The most specific covering fallback or SPA owns the request. Its method mismatch,
exclusion or missing resource returns the ordinary JSON 404 without trying an
outer owner. `FallbackConfig.Methods` is exact: GET does not imply HEAD.
`DefaultFallbackConfig()` explicitly declares GET and HEAD. Other methods,
including OPTIONS, keep ordinary routing behavior unless explicitly declared.
Existing CORS middleware and explicit OPTIONS routes retain precedence. Custom
handlers own response status, headers and HEAD body handling.

Construct prefixes with `ParsePathPrefix`. Empty, relative, encoded, wildcard
and noncanonical prefixes are invalid; `/` is valid. Exclusions match the prefix
itself and descendants at segment boundaries: `/api` excludes `/api/orders`,
not `/apix`. Exclusions apply only to their declaration: excluding `/admin` on a
root fallback does not disable a separately declared `/admin` owner. Put reserved
API exclusions on the owner that could otherwise answer them.

Declarations snapshot method/exclusion slices. Registration rejects invalid or
empty methods, duplicate methods/exclusions, zero prefixes, duplicate fallback
prefixes and duplicate route IDs. There are at most 64 fallback declarations and
64 exclusions per declaration. Assets accept only GET/HEAD. An asset fallback
and SPA can share a prefix; a raw fallback and SPA cannot. See
[asset composition](http-assets.md#recipe-declare-fallbacks).

Fallbacks receive the original request without typed-tail decoding, so a trailing
slash such as `/account/orders/` reaches the proxy or SPA. Ordinary typed-tail
canonicalization is unchanged. Global middleware applies to fallbacks; use
`ApplyMiddleware` for raw-handler middleware or retain `AssetMount.WithMiddleware`
for assets. `MatchedRoute`, request observation and audit attribution identify
the selected fallback. `RouteInfo.FallbackDetails` supplies owned prefix, exact
method and exclusion snapshots; it is inspection-only (`json:"-"`). Fallbacks do
not become OpenAPI or client operations.

Configured applications use `Builder.Fallback` with `application.FallbackRoutes`,
a Build-time factory like `application.Routes`. Resolve retained services there;
factories must perform no I/O. Build checks the assembled graph before provider
boot and rejects fallback declarations when HTTP is disabled.

`Router.Routes()` returns metadata sorted by route ID. `MatchedRoute(ctx)` returns
the selected route's metadata inside its handler. Both return independent
snapshots, including parameter-name slices. Route metadata comes from the same
declaration used by runtime matching and URL generation. `Router.Endpoints()` exposes the registered typed payload, validation and error
metadata; see [endpoint inspection](http-endpoints.md). [OpenAPI and TypeScript exporters](client-contracts.md) consume the registered metadata.


## Direct router embedding

A configured server bounds the request line and headers with the native
`MaxHeaderBytes` setting, which defaults to 32 KiB plus Go's native framing
allowance. If you construct requests yourself and call a router or an
`ApplyMiddleware` handler directly, apply a finite ingress limit before
dispatch. Bound every representation before escaping or splitting a path or
cloning headers. This example uses a combined 32 KiB budget. The embedding
handler owns the 431 response.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/direct_router.go#bounded-direct-router -->
```go
// serveDirect accepts a caller-constructed request before it reaches the router
// or an ApplyMiddleware handler. Account for every stored representation of the
// target, since synthetic requests can supply inconsistent ones.
func serveDirect(next stdhttp.Handler, w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if !fitsDirectIngress(r) {
		w.WriteHeader(stdhttp.StatusRequestHeaderFieldsTooLarge)
		return
	}
	next.ServeHTTP(w, r)
}

func fitsDirectIngress(r *stdhttp.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	remaining := 32 << 10
	charge := func(text string) bool {
		// Charge a separator even for an empty header field or value.
		if len(text) >= remaining {
			return false
		}
		remaining -= len(text) + 1
		return true
	}
	u := r.URL
	for _, text := range []string{r.Method, r.Host, r.Proto, r.RequestURI, r.RemoteAddr,
		u.Scheme, u.Opaque, u.Host, u.Path, u.RawPath, u.RawQuery, u.Fragment, u.RawFragment} {
		if !charge(text) {
			return false
		}
	}
	if u.User != nil {
		password, _ := u.User.Password()
		if !charge(u.User.Username()) || !charge(password) {
			return false
		}
	}
	for _, fields := range []stdhttp.Header{r.Header, r.Trailer} {
		for name, values := range fields {
			if !charge(name) {
				return false
			}
			for _, value := range values {
				if !charge(value) {
					return false
				}
			}
		}
	}
	for _, coding := range r.TransferEncoding {
		if !charge(coding) {
			return false
		}
	}
	return true
}
```

Calling a router or an `ApplyMiddleware` handler from inside a handler with the
handler's own request context continues the same request. It shares that
request's scope and budget, and the request observer, access log and deadline
classification report the route matched last. Do this sequentially, one
dispatch at a time. Concurrent dispatches that share one request context are
not supported: they write the same request state.

Do not dispatch a route to reuse its logic. Put the shared work in a service
that both handlers receive through their constructors and call directly. A
handler that calls another route repeats matching, middleware, authentication
and response encoding for work it could call as a function, and it ties the
caller to the other route's wire format instead of its Go types.

## Foundation contributions

Use `RegisterRoute` for a raw route declaration and `RegisterEndpoint` for a
typed endpoint. Signed declarations use `RegisterSignedRoute` or
`RegisterSignedEndpoint`; replay declarations use `RegisterIdempotentEndpoint`.
Each function retains the declaration's concrete types and checks that the
factory returns the same route identity, wire types, signing policy and replay
contract. The declarations themselves have no contribution-interface methods.
