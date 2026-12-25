# Typed HTTP endpoints

<a id="agent-entry"></a>
## Agent entry

- Compose: [Routes, preparation and handlers](#recipe-compose-endpoint)
- Declare input: [Omission and null](http-presence.md#recipe-presence)
- Bind resources: [Scoped lookup](http-model-binding.md#recipe-bind-resource)
- Authenticate: [Resource binding](http-model-binding.md#recipe-authenticated-binding)
- List: [Numbered pages](http-pagination.md#recipe-numbered-page)
- Map failures: [Public details](http-application-errors.md#recipe-error-details)

<a id="recipe-compose-endpoint"></a>
## Compose a typed endpoint

Further reading: [Guards](authentication.md), [Middleware](http-middleware.md).

Related guides: [Typed validation](validation.md) covers generated field rules and endpoint integration;
[route-model binding](http-model-binding.md), [pagination adapters](http-pagination.md) and [middleware](http-middleware.md) cover the rest of an endpoint's pipeline.

An endpoint combines a route, query declaration, request body and response
descriptor. Write each route-declaring call in its own statement, passing the
previous value first. See [staged route declarations](flat-routes.md) for the
rule and the application gate. Generated descriptors retain the application types throughout
decoding, handler invocation, response encoding and inspection.

`models.Status` is the application's string-backed `//foundry:enum`, with `StatusActive = "active"` and `StatusDisabled = "disabled"`; generate its enum descriptor with the model package. `UserPath` (a `//foundry:path` struct with a `User` ID), `UpdateUser` (a `//foundry:dto http=body` struct of optional fields), `UserResponse` and their generated functions (`UserPathDescriptor`, `UpdateUserBody`, `UserResponseResponse`, `UpdateUserValidationFields`) are the application's own.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `http` as `foundryhttp`, `model`, `validation`, `value`.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/guide.go#compose-endpoint -->
```go
type UpdateService interface {
	UpdateValues(context.Context, model.ID[models.User], UpdateUser) (UserResponse, error)
}

func GuideRouter(service UpdateService) (*foundryhttp.Router, error) {
	api := foundryhttp.DefineScope("/api", "api")
	users := foundryhttp.DefineScope("/members", "members").Within(api)

	route := foundryhttp.DefineRoute(
		foundryhttp.RouteSpec{ID: "update", Method: foundryhttp.PATCH, Access: foundryhttp.Public},
		UserPathDescriptor(),
	)
	route = foundryhttp.ConfigureRoute(route, foundryhttp.Within(users))

	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(),
		UpdateUserBody(), UserResponseResponse(200))
	endpoint = foundryhttp.ValidateBody(endpoint,
		validation.Rules(UpdateUserValidationFields().Email, validation.Optional(validation.NonBlank[string]())))
	endpoint = foundryhttp.PrepareEndpoint(endpoint, func(_ context.Context, in foundryhttp.Input[UserPath, foundryhttp.NoQuery, UpdateUser]) (foundryhttp.NoQuery, UpdateUser, error) {
		if email, present := in.Body.Email.Get(); present {
			in.Body.Email = value.Set(strings.TrimSpace(email))
		}
		return in.Query, in.Body, nil
	})
	return foundryhttp.NewRouter(endpoint.Handle(func(ctx context.Context, in foundryhttp.Input[UserPath, foundryhttp.NoQuery, UpdateUser]) (UserResponse, error) {
		return service.UpdateValues(ctx, in.Path.User, in.Body)
	}))
}
```

The handler passes decoded values to an injected service. Services accept domain
values and return domain errors; the HTTP adapter owns transport input and public error mapping.
Preparation runs before validation. The
framework owns the wire handling; the service owns business behavior and database
transaction boundaries. The example's public route does not establish an
authentication policy. For a concrete authenticated model parameter, use the
[typed authentication adapter](authentication.md) with an explicitly guarded route.

`Input[P,Q,B]` preserves path, parameter and body values. Parameters include
declared URL query fields and request headers in the same concrete `Q`.
A JSON field cannot replace a
path field with the same name. Its concrete path ID retains its model owner;
body optionals retain omission and explicit-null semantics. Registering a
handler with a different path, query, body or response type fails compilation.
Returning a persistence model does not automatically make it a response DTO.

## Typed request headers

Declare the headers an endpoint reads alongside its query fields. Both bind into
`Input.Query`, so preparation, authorization, binding and validation receive the
same concrete type without changing the handler signature.

The application owns `models.User` and `models.Order` and any generated tables or identities used below.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#client-parameters-input -->
```go
// ClientParameters combines URL search with application headers.
type ClientParameters struct {
	Search  string
	Version string
	Device  value.Optional[string]
}
```

`clientParameters` declares the typed query and header parameters of an endpoint:

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#http-endpoints-2 -->
```go
func clientParameters() foundryhttp.Query[ClientParameters] {
	parameters := foundryhttp.DefineQuery(
		foundryhttp.QueryParam("search", foundryhttp.StringQuery[string](), func(q *ClientParameters) *string { return &q.Search }),
		foundryhttp.HeaderParam("X-App-Version", foundryhttp.StringQuery[string](), func(q *ClientParameters) *string { return &q.Version }),
		foundryhttp.OptionalHeaderParam("X-Device-ID", foundryhttp.StringQuery[string](), func(q *ClientParameters) *value.Optional[string] { return &q.Device }),
	)

	return parameters
}
```

Pass `clientParameters()` as the query argument to `DefineEndpoint`. Header names match
case-insensitively; inspection uses canonical casing such as `X-Device-Id`.
Names must be ASCII HTTP tokens. A query field and a header may have the same
wire spelling and bind different fields. Selectors must point to distinct fields
when the inputs are independent. `MergeQueries` and `EmbedQuery` preserve both
sources. `QueryParameters` inspects only query fields; `RequestHeaderParameters`
and `EndpointInfo.Headers` expose headers. Form and multipart text descriptors
reject header bindings.

`HeaderParam` requires exactly one field value; `OptionalHeaderParam` preserves
absence separately from a supplied empty string. Repeated field lines are
rejected, even when equal. Commas are ordinary text, not an implicit list. The
boundary trims outer spaces and tabs, accepts ASCII plus interior tabs, and
applies the same scalar codecs as query values without URL unescaping.
Use a concrete text codec for an application-specific value grammar.

Use `ValidateHeaders(endpoint, rules...)` for semantic rules. It validates `Q` under
the `headers` location. Keep query rules in `ValidateQuery`. Take the selectors from
the generated `<Name>ValidationFields()` of a [`//foundry:query` struct](model-generation.md);
a handwritten `validation.DefineField` takes the declared parameter name or the
canonical header name, which becomes the path of its issues. Missing, malformed
or oversized headers produce 400 issues at `/headers/<Canonical-Name>`;
semantic rules retain the usual 422 response. See
[header limits and lifecycle](http-requests.md#declared-request-header-limits).

`EncodeRequestHeaders(parameters, ctx, input, limits.Headers)` returns an owned
`net/http.Header` map for an outbound request. It preserves optional empty values
and applies the same budgets, rejecting controls, non-ASCII and outer whitespace
that would change during transport. `EncodeQuery`, endpoint URLs, signed URLs
and ticket URLs remain query-only. A URL signature does not authenticate headers;
authorization must treat them as caller-supplied hints.

Every entered endpoint adds its declared names to `Vary`, including absent
optional headers. Existing entries and `Vary: *` are preserved. This applies to
successes, endpoint errors, HEAD, 304 and idempotent replays. Middleware that
rejects a request before endpoint entry has not used these dependencies.
`Vary` does not make personalized responses safe for shared caching: set the
appropriate private/no-store cache policy. High-cardinality device or tenant
hints can reduce cache reuse.

Header declarations do not change CORS. Browser applications must include
permitted names in `CORSConfig.Headers` or use `AnyHeaders`. Preflight middleware
applies its configured origin, method and header policy. Required header checks run on
actual requests, not preflights. Browser restrictions may also prevent sending
otherwise valid HTTP headers.

Framework and transport-owned names fail registration, including credentials,
cookies, content/framing headers, conditionals, Origin, Sec-*, proxy/tracing
inputs and Idempotency-Key. The static policy cannot discover application
configuration: do not declare configured `ClientIPHeader`,
`ProxyOriginHeaders`, `ProxySchemeHeader` names or third-party middleware inputs.

## Payload contracts and URL generation

`JSONBody` uses the generated DTO's strict JSON contract. Unknown fields,
duplicates, wrong scalar representations, invalid enums and inappropriate nulls
are rejected before the handler runs. This is transport decoding; an accepted
email-shaped string still needs the application's declared business validation.

`EmptyBody()` has type `Body[NoBody]` and rejects request content. `EmptyQuery()`
has type `Query[NoQuery]` and rejects undeclared query keys. Typed GET and HEAD
endpoints require empty request bodies. Use the explicit raw adapter for native
HTTP behavior outside these typed payload contracts.

A generated response helper declares a body-bearing 2xx success status and a
concrete JSON response type through the existing `JSONResponse` adapter. `EmptyResponse(204)` and `EmptyResponse(205)` require a handler
returning `NoContent`. Failed domain operations return ordinary Go errors;
Foundry's existing typed error codes determine their safe HTTP response.

`JSONResponses(descriptor, 200, 201)` declares several success statuses, primary
first (two to eight unique body-bearing 2xx statuses), for example an upsert.
The handler returns `Statused[R]{Status, Value}` and selects one; zero selects
the primary status. An undeclared status is a 500 and nothing is published.
Metadata (`EndpointInfo.Statuses`), OpenAPI and the TypeScript client expose
every declared status; the client returns `{ status, body }`. Idempotent
endpoints keep one status, because a replay reproduces it.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#member-upsert-contracts -->
```go
// Member carries the display name submitted to the upsert endpoint.
//
//foundry:dto http=body
type Member struct {
	Name string `json:"name"`
}

// Request keeps the upsert body concrete through the handler.
type Request = foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, Member]

// MemberStore reports whether an upsert inserted a new member.
type MemberStore interface {
	Upsert(context.Context, Member) (Member, bool, error)
}
```

Inputs: `route foundryhttp.Route[foundryhttp.NoPath]`, `members MemberStore`.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#http-endpoints-3 -->
```go
var Upsert = foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), MemberBody(), foundryhttp.JSONResponses(MemberJSON(), 200, 201))
registration := Upsert.Handle(func(ctx context.Context, in Request) (foundryhttp.Statused[Member], error) {
	member, created, err := members.Upsert(ctx, in.Body)
	if created {
		return foundryhttp.Statused[Member]{Status: 201, Value: member}, err
	}
	return foundryhttp.Statused[Member]{Value: member}, err
})
```

`RedirectResponse(303)` declares a bodiless redirect (301, 302, 303, 307 or 308),
typically after a browser form submission. The handler returns a `Redirect` from
`RedirectToRoute(route, path)`, `RedirectToEndpoint(ctx, endpoint, path, query)`
or `RedirectTo(location)`. Every target is a relative URL on this origin: it
starts with one `/` (never `//` or `/\`), uses printable ASCII without spaces or
backslashes and has no scheme or host, so request input cannot create an open
redirect. An invalid target is a 500. A browser session established by the
handler is published with the redirect. Metadata marks it `Redirect`; OpenAPI
describes the `Location` header and the TypeScript client returns the location
instead of following it.

`RawRequestBody("application/octet-stream", ...)` declares a streaming request
body of up to 16 media types. The handler receives a `RawBody`, an `io.Reader`
with `MediaType()` (the request's Content-Type) and `Length()` (the declared
Content-Length, unset when chunked). Nothing is buffered in advance. A request
whose Content-Type does not match a declared media type, or whose encoding is not
identity, is 415 before any hook runs; a declared length above
`EndpointLimits.Raw.Bytes` (default 2 MiB) is 413. Reads stop at that limit and
the route body limit. The handler can return classified read errors as-is (413
oversized, 408 when the request context has ended, 400 for other transfer
failures). The `RawBody` reader stops accepting reads when the endpoint returns. Preparation, authorization and validation receive it but
must not read it. For large uploads raise `EndpointLimits.Raw.Bytes`, the route's
`BodyLimit` and `Timeout` together. OpenAPI publishes binary content per
media type, and the TypeScript client sends a `Blob`, `ArrayBuffer`, typed array
or `ReadableStream`.

The URL and validation recipes use these concrete transport declarations; run `foundry generate` after declaring them.

The path type:

<!-- compiled-source: tests/fixtures/consumer/httpkernel/path_declarations.go#user-path-declaration -->
```go
//foundry:path pattern=/users/{user}
type UserPath struct {
	User model.ID[models.User]
}
```

The query type:

<!-- compiled-source: tests/fixtures/consumer/httpquery/floats.go#floating-url-types -->
```go
type Latitude float32
type Distance float64
type Distances []Distance

//foundry:query
type NearbyInput struct {
	Latitude  Latitude
	Maximum   value.Optional[Distance]
	Distances Distances `query:"distance"`
}

//foundry:path pattern=/positions/{latitude}
type PositionPath struct{ Latitude Latitude }
```

The request and response types:

<!-- compiled-source: tests/fixtures/consumer/httpdto/dto.go#patch-presence -->
```go
//foundry:dto http=body
type UpdateUser struct {
	Email    value.Optional[string]                 `json:"email,omitzero"`
	Nickname value.Optional[value.Nullable[string]] `json:"nickname,omitzero"`
	State    value.Optional[models.Status]          `json:"state,omitzero"`
}
```



A response DTO declares its wire contract with `//foundry:dto`:

<!-- compiled-source: tests/fixtures/consumer/httpdto/dto.go#user-response-contract -->
```go
//foundry:dto http=response
type UserResponse struct {
	ID    model.ID[models.User] `json:"id"`
	Email string                `json:"email"`
	State models.Status         `json:"state"`
}
```

Here `models.User` is your application model, and `models.Status` is its string-backed enum with the `StatusActive` member.
`UserPath`, `NearbyInput`, `UpdateUser` and `UserResponse` are the declarations above, written in one application package; the recipe below uses them by those names.

Inputs: `ctx context.Context`, `Update foundryhttp.Endpoint[UserPath, NearbyInput, UpdateUser, UserResponse]`, `path UserPath`, `query NearbyInput`.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#http-endpoints-4 -->
```go
scoped := foundryhttp.ConfigureEndpoint(Update, foundryhttp.Within(foundryhttp.DefineScope("/api", "api")))
return scoped.URL(ctx, path, query)
```

`URL` combines the existing path and query codecs, escaping each source using its
own URL rules. The result is relative and does not use an incoming host. `Within`
shares route scope naming and path-prefix behavior.

## Bounds, failure and ownership

`DefaultEndpointLimits()` supplies query, header and payload budgets. Pass changed
values with the `Limits` endpoint option to `DefineEndpoint` or
`ConfigureEndpoint`, which return an independent endpoint declaration. Query
limits bound bytes, pairs and issues.
Body and response JSON limits bound bytes, depth, wire nodes, traversal steps and
issues. Request bodies default to the kernel's 2 MiB body size. Responses default
to 32 MiB and 1,048,576 wire nodes (`DefaultResponseBytes`, `DefaultResponseNodes`),
enough for ordinary list pages. A response over its limits is a 500 whose
redacted diagnostic names `EndpointLimits.Response` and the exceeded byte, depth
or node bound. The HTTP kernel's body ceiling remains an additional input bound.

`EndpointHeaders(func(ctx, result R) ([]ResponseHeader, error))` derives response
metadata from the handler's successful result before the response is encoded,
for example a `Location` for a created resource with `RouteLocation(route, path)`
or `EndpointLocation(ctx, endpoint, path, query)`, which reuse typed URL
generation. Allowed names are `Location`, `Content-Location`, `Content-Language`,
`Cache-Control`, `Expires`, `Last-Modified`, `Link` and `Vary` (which adds to
framework values), plus application `X-*` headers other than proxy, framework
and security headers such as `X-Accel-*`, `X-Sendfile`, `X-Forwarded-*`,
`X-Request-Id` and `X-Frame-Options`. Values must be valid `HeaderValue`s; only
`Link` and `Vary` may repeat, and at most 16 headers apply. A returned error or a
rejected header is a 500 and no success is published. JSON and empty responses
support it; idempotent endpoints use `IdempotentHeaders`, whose
headers are replayed exactly. Headers never change the status; declare
alternatives with `JSONResponses`.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#order-location-contracts -->
```go
// OrderReply carries the created resource identity.
type OrderReply struct{ ID model.ID[models.Order] }

// OrderPath binds the order identity used in a Location URL.
type OrderPath struct{ Order model.ID[models.Order] }
```

Inputs: `endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, OrderReply]`, `ShowOrder foundryhttp.Route[OrderPath]`.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/endpoint_recipes.go#http-endpoints-5 -->
```go
created := foundryhttp.EndpointHeaders(endpoint, func(_ context.Context, order OrderReply) ([]foundryhttp.ResponseHeader, error) {
	location, err := foundryhttp.RouteLocation(ShowOrder, OrderPath{Order: order.ID})
	return []foundryhttp.ResponseHeader{location}, err
})
```

`Timeout(d)` replaces the kernel `RequestTimeout` for one endpoint's route,
for example a long report or upload; a longer timeout also extends the native
connection read/write deadlines for that request. `BodyLimit(n)` replaces the
kernel `MaxBodyBytes` for that route only, so an upload endpoint can accept large
files without raising the server-wide default. Raise the matching endpoint payload
limit too (for example `EndpointLimits.Multipart.Bytes`). Both are applied after
route matching, are bounded by `MaxRouteTimeout` (24 hours) and `MaxRouteBodyBytes`,
and are reported by `RouteInfo.Timeout` and `RouteInfo.MaxBodyBytes`. They are
server policy and are not exported to client manifests.

The multipart example uses these declarations in its own upload package; `body` is `ProfileInputBody(directory)`, where `directory` is the temporary-upload directory.

<!-- compiled-source: tests/fixtures/consumer/httpuploads/forms.go#multipart-input -->
```go
type Gallery []foundryhttp.UploadedFile

type Settings struct {
	Caption string                                 `json:"caption"`
	Note    value.Optional[value.Nullable[string]] `json:"note,omitzero"`
}

//foundry:multipart http=body
type ProfileInput struct {
	Title      value.Optional[string]
	Attachment foundryhttp.UploadedFile `form:"document"`
	Photos     Gallery
	Tags       []string                 `form:"tags[]"`
	Settings   value.Optional[Settings] `form:",json"`
}
```

Inputs: `route foundryhttp.Route[foundryhttp.NoPath]`, `body foundryhttp.Body[ProfileInput]`.

<!-- compiled-source: tests/fixtures/consumer/httpuploads/http_endpoints_recipe.go#http-endpoints-6 -->
```go
limits := foundryhttp.DefaultEndpointLimits()
limits.Multipart.Bytes, limits.Multipart.FileBytes = 520<<20, 512<<20

upload := foundryhttp.DefineEndpoint(
	route, foundryhttp.EmptyQuery(), body, foundryhttp.EmptyResponse(204),
	foundryhttp.Limits(limits), // Allow multipart overhead beyond the 512 MiB file.
	foundryhttp.BodyLimit(520<<20),
	foundryhttp.Timeout(10*time.Minute),
)
```

JSON input requires one Content-Type declaration: `application/json` or an
application media type with the `+json` suffix. A supplied charset must be UTF-8.
Compressed input is not implicitly decompressed by this adapter. Known oversized
bodies fail before reading; streamed bodies are read through bounded readers.

Malformed input returns 400; unsupported media returns 415; oversized bodies
return 413. Public field issues use JSON Pointer paths beginning with `/path`,
`/query`, `/headers` or `/body`. Unknown submitted names and received values are not echoed.
Internal causes remain available for diagnostics.

Custom readers, codecs and handlers finish before their owned resources are
released. Handlers, response preparation and application hooks (preparation,
authorization, file sources) run through an isolated boundary: panics and Goexit
become internal failures. JSON conversion and error classification also contain
Goexit. Path/query codecs, body reads and URL generation run on the request
goroutine without a per-call goroutine: a panic becomes an internal failure, while `runtime.Goexit`
ends that goroutine as any Go call does; the kernel still releases the request. Cancellation is checked around the stages and after callbacks
return; an uncooperative callback is not abandoned. Native I/O timeouts and
connection shutdown own blocked network I/O.

The handler's outcome is authoritative. A returned error, including a declared
application error, is published as returned even if the deadline expired. A
successful result is encoded (detached from cancellation, still bounded by its
limits) and written even if the deadline expired after the handler returned;
only an actual write failure can then prevent delivery. Credential-bearing
responses are the exception: a token or MFA response is not published when the
request context has ended by the time it is encoded, and a browser-session cookie
when it has ended by the time the cookie is published, even when issuance
completed. The request fails with 503 and the client obtains a fresh credential.
A context that ends after that check does not stop the publication.
A deadline while the
request body, query or multipart form is still being read or decoded returns
408 `request_timeout`, because the client was too slow. A deadline after
decoding that interrupts preparation, authorization, validation or a file-source
open is the server's own budget and returns 503
`unavailable`. A handler error that wraps a context deadline or cancellation
also maps to 503 unless an explicit HTTP classification takes precedence.
Timeout responses do not reverse domain work that has already committed.

Responses are encoded and checked against their declaration before success
headers are written. Encoding failures return a safe internal error without
exposing output field issues. HEAD retains representation headers and omits the
body. A failed or short native write after commit aborts the request instead of
attempting a second response.

## Inspection

`foundryhttp.InspectEndpoint(endpoint)` and `Router.Endpoints()` expose owned snapshots of the
same JSON graphs used at runtime. Router snapshots are ordered by route ID. Raw
handlers remain in `Routes()` without acquiring guessed payload schemas.

Endpoint metadata includes JSON bodies/responses and query cardinality.
Path/query scalar schemas reuse their typed codecs; the [normalized client manifest](client-contracts.md) exports the registered contracts. Model lookup uses the explicit binding adapter. Authorization and business validation do not follow merely from declared input types.

## Documentation and examples

`Documentation(RouteDocumentation{Summary, Description, Tags, Deprecated})`
in a route or endpoint constructor (or `ConfigureRoute`/`ConfigureEndpoint`) adds bounded, human-facing documentation to
`RouteInfo.Documentation`. It never changes matching, access or limits.
`BodyExample(endpoint, value)` and `ResponseExample(endpoint, value)` encode a typed example
through the endpoint's own JSON contracts when declared; an example that fails
its contract, or an example for a non-JSON payload, makes `ValidateEndpoint` fail. The
encoded bytes appear as `PayloadInfo.Example`. Client exports publish both, as
described in [client contracts](client-contracts.md#operation-documentation-examples-and-servers).
Pass `http.InvalidEndpointOption(cause)` to `ConfigureEndpoint` to retain a
construction failure for validation. It preserves an error already recorded on
the route, and a nil cause records an invalid declaration.
