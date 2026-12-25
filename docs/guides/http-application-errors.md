# Application HTTP errors

<a id="agent-entry"></a>
## Agent entry

- Configure: [Scope error presentation](#recipe-strict-error-policy)
- Translate: [Domain causes to public errors](#recipe-translate-errors)
- Declare: [Public structured failures](#recipe-error-details)
- Handle: [Client error narrowing](#recipe-client-narrowing)

## Declare a scope error DTO

Declare one exported field of type `http.ErrorCode` with an explicit JSON name.
The generator emits the ordinary JSON descriptor and a typed error-shape helper.
The helper keeps the concrete DTO type when passed to `http.DefineErrorPolicy`.
The field name becomes the property clients receive.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/error_shapes.go#strict-error-dtos -->

```go
//foundry:dto http=error
type ServiceFailure struct {
	Code foundryhttp.ErrorCode `json:"code"`
}

//foundry:dto http=error
type QueueFailure struct {
	Reason foundryhttp.ErrorCode `json:"reason"`
}
```

<a id="recipe-strict-error-policy"></a>
## Apply an error policy to a scope

A scope can specify the complete JSON failure body for its typed operations.
Declare each source once in `MapFailures(target, firstSource, ...)`. Map all 17
built-in HTTP codes and the five idempotency codes in every policy. Use `IdempotencySource` for a canonical idempotency
code on either side of a mapping. The target may also be a built-in HTTP code or
a plain application declaration. Built-in and idempotency spellings are reserved.

The service policy below uses the same wire code for quota denial, internal
failure and service unavailability. In each case the client receives exactly
`{"code":"temporarily_unavailable"}`, without a trailing newline. The HTTP
statuses remain 429, 500 and 503 respectively. The original failure
continues to determine diagnostics, challenges and retry headers.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/work_requests.go#strict-service-policy -->
```go
var notAuthorized = foundryhttp.DefineError("not_authorized", 403, "Not authorized.")
var approvalDenied = foundryhttp.DefineError("approval_denied", 403, "An external reviewer owns this approval.")
var alreadyApproved = foundryhttp.DefineError("already_approved", 409, "Reservation already approved.")
var purposeMismatch = foundryhttp.DefineError("purpose_mismatch", 409, "The work belongs to a different purpose.")
var unknownReservation = foundryhttp.DefineError("reservation_unknown", 409, "Unknown reservation.")
var reservationConflict = foundryhttp.DefineError("reservation_conflict", 409, "Reservation conflict.")
var approvalRequired = foundryhttp.DefineError("approval_required", 409, "Approval required.")
var temporarilyUnavailable = foundryhttp.DefineError("temporarily_unavailable", 429, "Temporarily unavailable.")
var requestTooLarge = foundryhttp.DefineError("too_large", 413, "Request too large.")
var unsupportedContent = foundryhttp.DefineError("content_type", 415, "Unsupported content type.")

func workServiceScope(parent foundryhttp.Scope) foundryhttp.Scope {
	id := foundryhttp.IdempotencySource
	return foundryhttp.DefineScope("/service", "service").Within(parent).WithNoStore().WithErrorPolicy(
		foundryhttp.DefineErrorPolicy(ServiceFailureErrorShape(),
			foundryhttp.MapFailures(invalidInput, foundryhttp.BadRequest, foundryhttp.ValidationFailed, id(idem.BadKey)),
			foundryhttp.MapFailures(requestTooLarge, foundryhttp.PayloadTooLarge),
			foundryhttp.MapFailures(unsupportedContent, foundryhttp.UnsupportedMediaType),
			foundryhttp.MapFailures(temporarilyUnavailable, foundryhttp.RateLimited, foundryhttp.InternalError, foundryhttp.Unavailable,
				id(idem.Capacity), id(idem.Unavailable)),
			foundryhttp.MapFailures(notAuthorized, foundryhttp.Unauthenticated, foundryhttp.Forbidden, foundryhttp.MFARequired),
			foundryhttp.MapFailures(invalidInput, foundryhttp.NotFound, foundryhttp.MethodNotAllowed, foundryhttp.NotAcceptable,
				foundryhttp.RequestTimeout, foundryhttp.PreconditionFailed, foundryhttp.RangeNotSatisfiable),
			foundryhttp.MapFailures(reservationConflict, foundryhttp.Conflict, id(idem.Mismatch), id(idem.InProgress)),
		))
}
```

Declare each directly returnable application failure with `Errors(...)` on the
endpoint that admits it. Returning that declaration preserves its status and
code. Framework input validation keeps status 422 even when it maps to
`invalid_request` alongside malformed-input 400. Returning a mapping-only target,
an undeclared application error, or the same code with different metadata produces the mapped internal 500. This also
applies to errors returned by an early locale or rate-key callback. A returned
declaration may retain a private cause. For instance, an admitted business 409
with `idempotency.Capacity` as its cause remains that 409. The store's own quota
decision produces a 429.

The queue scope uses a different one-field DTO. Its probe declares `queue_busy`
as a direct 409. The policy uses `invalid_request` only as a mapping target.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/error_shapes.go#strict-queue-policy -->
```go
var queueBusy = foundryhttp.DefineError("queue_busy", 409, "Queue is busy.")
var invalidInput = foundryhttp.DefineError("invalid_request", 400, "Invalid request.")

func queueScope(parent foundryhttp.Scope) foundryhttp.Scope {
	id := foundryhttp.IdempotencySource
	return foundryhttp.DefineScope("/queues", "queues").Within(parent).WithErrorPolicy(
		foundryhttp.DefineErrorPolicy(QueueFailureErrorShape(),
			foundryhttp.MapFailures(invalidInput, foundryhttp.BadRequest, foundryhttp.Conflict,
				foundryhttp.Forbidden, foundryhttp.MethodNotAllowed, foundryhttp.MFARequired,
				foundryhttp.NotAcceptable, foundryhttp.NotFound, foundryhttp.PayloadTooLarge,
				foundryhttp.PreconditionFailed, foundryhttp.RangeNotSatisfiable, foundryhttp.RequestTimeout,
				foundryhttp.Unauthenticated, foundryhttp.UnsupportedMediaType, foundryhttp.ValidationFailed,
				id(idempotency.BadKey), id(idempotency.Mismatch)),
			foundryhttp.MapFailures(foundryhttp.RateLimited, foundryhttp.RateLimited, id(idempotency.Capacity)),
			foundryhttp.MapFailures(foundryhttp.Unavailable, foundryhttp.InternalError, foundryhttp.Unavailable, id(idempotency.Unavailable)),
			foundryhttp.MapFailures(id(idempotency.InProgress), id(idempotency.InProgress)),
		))
}

func queueRegistration(parent foundryhttp.Scope) foundryhttp.RouteRegistration {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "probe", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/probe"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), QueueStatusResponse(200),
		foundryhttp.Within(queueScope(parent)), foundryhttp.Errors(queueBusy))
	return endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (QueueStatus, error) {
		return QueueStatus{}, queueBusy
	})
}
```

A child inherits its parent's policy and can replace it once with a complete
policy of its own. Inherited `WithNoStore()` survives replacement. It requires
an effective policy on the concrete operation and can be specified before or
after the policy. It pins `Cache-Control: no-store` on success, errors, HEAD
and idempotent replays. A public cache header supplied by the endpoint cannot
make a conditional GET eligible for 304.

Register plain WebSocket routes in a scope without an effective error policy because their HTTP upgrade uses a raw route.

Apply per-operation authorization, direct declarations, quotas and input limits
alongside the scope. These remain properties of each concrete route. The example
also tightens its success-response budget. Registration validates every distinct
mapped and directly declared error against that operation's response limits.
Keep endpoints that transmit typed details or use the shared envelope on an
ordinary scope. Routes outside the configured scopes retain their existing
presentation.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/work_requests.go#work-request-options -->
```go
type workRoute struct {
	name    foundryhttp.RouteID
	query   foundryhttp.Query[workHeaders]
	path    string
	bodyMax int64
	ip      ratelimit.Declaration[netip.Addr]
}

func defineWorkRoute(name foundryhttp.RouteID, query foundryhttp.Query[workHeaders], path string, bodyMax int64) workRoute {
	return workRoute{name, query, path, bodyMax, ratelimit.Define(ratelimit.Name("work-"+string(name)), keyspace.TextKeys[netip.Addr](), ratelimit.PerMinute(32))}
}

func (r workRoute) register(scope foundryhttp.Scope, store *ratelimit.Store, limits foundryhttp.EndpointLimits,
	handle workHandler, direct ...foundryhttp.ErrorDeclarationOption) foundryhttp.RouteRegistration {
	limiter, err := r.ip.Bind(store)
	if err != nil {
		return foundryhttp.InvalidRouteRegistration(err)
	}
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: r.name, Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath(r.path))
	endpoint := foundryhttp.DefineEndpoint(route, r.query, foundryhttp.JSONBody(contract.StringJSON[string]()), QueueStatusResponse(200),
		foundryhttp.Within(scope), foundryhttp.Use(foundryhttp.RateLimitByIP(limiter)), foundryhttp.BodyLimit(r.bodyMax), foundryhttp.Limits(limits), foundryhttp.Errors(direct...))
	return foundryhttp.ValidateBody(endpoint, validation.NonBlank[string]()).Handle(handle)
}
```

Each complete, body-bearing failure Foundry writes for a selected strict
operation uses the declared JSON shape and identity encoding. HEAD sends only
headers. A disconnect, hijack or write failure can leave the body incomplete.
After a commitment attempt Foundry ends a failed response without appending a
second document. Logs and observers retain their existing source and route
attribution. When the kernel has assigned a request ID it remains available
in the usual header.

## Overview

Further reading: [Localized messages](validation-messages.md).

Declare a public error once and reuse the value in the endpoint and handler. The declaration owns a semantic `ErrorCode`, a status from 400 through
599, and static public text. This is the same metadata the router exports.

The application owns `models.User`, the string-backed enum `localization.Status` (the state of a member; any application enum works) and its service. The transport and helper types the recipes use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `http` as `foundryhttp`, `model`.

<!-- compiled-source: tests/fixtures/consumer/httpendpoints/errors.go#declared-seat-error -->
```go
var SeatUnavailable = foundryhttp.DefineError("seats.unavailable", 409, "The selected seat is no longer available.")

var Reserve = func() foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.NoContent] {
	seatsReserveRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "seats.reserve", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/seats/reserve"))
	seatsReserveEndpoint := foundryhttp.DefineEndpoint(
		seatsReserveRoute,
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204),
	)
	return foundryhttp.ConfigureEndpoint(seatsReserveEndpoint, foundryhttp.Errors(SeatUnavailable))
}()
```

A thin handler calls a service. At the HTTP boundary, return `SeatUnavailable`
directly, or `SeatUnavailable.WithCause(err)` to retain an internal cause.
To answer a service's domain error without handler code, use
[translation](#recipe-translate-errors).
`errors.Is(err, SeatUnavailable)` checks the declaration and ordinary
`errors.As`/`errors.Is` can inspect wrapped causes. A cause's text never supplies
the public response message. Declarations and their wrapping errors format only
the public code. Wrapping and joining retain the existing outer/first
classification rules. Prefer declaration values over string comparisons.

A typed endpoint exposes only its declared application errors. An undeclared
custom error, including the same code with different metadata, becomes a safe
internal failure and is diagnosed in the request logger. The same check covers
middleware registered on that route. Built-in errors remain available through
[the shared error catalog](http-requests.md); they need no `Errors` entry.
`ErrorCode("seats.unavailable")` alone does not create a declaration.

`foundryhttp.InspectEndpoint(endpoint)` and `Router.Endpoints()` include application error
metadata. `Router.ErrorDefinitions()` returns a deterministic catalog containing
built-in and endpoint-declared errors, plus the applicable targets of strict
policies. Returned metadata is owned; editing a
snapshot cannot change runtime behavior. Duplicate codes in one endpoint and
conflicting definitions across endpoints reject router assembly. Multiple
endpoints can reuse the same declaration. [OpenAPI and TypeScript exporters](client-contracts.md) publish these registered error contracts.

In locale-enabled applications, a declared error's public message can be
translated. `SeatUnavailable.MessageDefinition()` returns its parameter-free
catalog signature, `http.error.seats.unavailable`; add it to
`application.FeatureDeclarations.Messages` and supply translations in `Catalog`,
as for the built-in `http.error.<code>` keys described in
[validation messages](validation-messages.md). Locales without a translation keep
the declared message. Code, status and exported metadata never change.

Zero/invalid declarations reject assembly and produce safe internal failures if
passed directly to `WriteError`. Public text must be nonblank, valid UTF-8,
NUL-free and at most 16KiB. Built-in codes are reserved. Declare only text that
is appropriate to expose, including for explicitly declared 5xx failures.
Arbitrary internal Go errors still use the generic internal-error response.
[Localized error messages](localization.md) resolve declared message keys through the request locale and shared catalog.

Raw handlers may call `WriteError` explicitly with a valid **plain** declaration.
Raw handlers and external native wrappers own their responses. Foundry selects
strict presentation before a supported global middleware chain on a matched
typed operation. Pass the strict `*http.Router` itself to `ApplyMiddleware` or server
assembly. A struct embedding that router is refused because its `ServeHTTP`
can start another dispatch. Forwarding through `http.HandlerFunc(router.ServeHTTP)` or
`struct{ http.Handler }` hides the router from outer middleware. With identity encoding
refused, outer compression can send a shared-envelope 406 where direct registration
sends the shaped 409. Model and private-cause values never become fields in the public failure envelope.

The ordinary HTTP adapter preserves HEAD behavior, correlation and policy
headers, safe cache defaults, and ownership of custom error methods. Error
classification contains panic and `runtime.Goexit` before committing a response.
It waits for the custom method to finish and never formats an application cause.

<a id="recipe-translate-errors"></a>
## Translate domain causes

Services return domain errors, and an endpoint answers 500 for any error it does
not recognise, including `database.NotFound`. `http.TranslateErrors` is one
endpoint option that declares and maps those failures together, so a handler
needs no mapping code of its own. Each `http.AnswerWith(answer, causes...)` takes
a built-in `http.ErrorCode` or an `ErrorDeclaration` and one or more causes, for
example `http.AnswerWith(http.NotFound, database.NotFound)`. Declare the value
once and pass it to every endpoint that shares it.

Here `registrationClosed` is the application's domain error:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/member_create.go#translate-domain-errors -->
```go
// MemberCreateErrors maps the domain failures that need no payload. The answering
// declaration is published with the endpoint, so Errors does not repeat it.
var MemberCreateErrors = foundryhttp.TranslateErrors(
	foundryhttp.AnswerWith(RegistrationClosed, registrationClosed),
)
```

- Translation applies to an error returned by the handler, by a preparation
  callback or by the function that opens a `Download`, an inline file or a
  `StreamFrom` body. A record that is gone when its file is opened answers as the
  handler's own `database.NotFound` does. Request authorization callbacks, binding
  callbacks and the producer of an event stream, which runs after the response has
  started, are never translated.
- Errors that already classify win: declared HTTP errors, validation,
  authentication, authorization, cancellation and overload.
- Causes are matched as `errors.Is` does, in declaration order, within the
  bounded inspection. An incomplete inspection stays a 500.
- The answer keeps the original error as its cause for logs and `errors.Is`.
- An error carrying `database.CommitUnknown` or `database.AfterCommitFailed` stays
  a 500, unless the matched cause is that code itself: the write may be, or is,
  committed.
- Answering `ErrorDeclaration` values are published with the endpoint. Listing
  the same definition in `http.Errors` as well is accepted once.
- Validation or registration refuses a missing answer, no causes, a nil cause,
  a cause translated twice and an answer with status 500 or above.
- A `DetailedErrorDeclaration` needs a payload and does not compile as an answer.
  Map that failure in the handler, as below.

The option belongs to endpoints, including authenticated, idempotent and signed
ones. Scopes and raw routes do not accept it, and an endpoint without it is
unchanged.

<a id="recipe-error-details"></a>
## Typed details

Use a concrete DTO for a failure that needs public structured data. Its root
must be directly a non-nullable object. Alias, scalar, array, map, dynamic
and nullable roots are refused. A details type cannot be the error envelope
itself. Nested fields retain the normal DTO rules.

`MemberExistsDetails` and `MemberConflictState` are `//foundry:dto` structs, so `foundry generate` produces the `MemberExistsDetailsJSON` descriptor used below. The block also uses `errors` and `context` from the standard library, `localization.Status` and `models.User`.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/member_create.go#http-application-errors-member-exists-details -->
```go
//foundry:dto
type MemberExistsDetails struct {
	ExistingMemberID model.ID[models.User] `json:"existing_member_id"`
	Existing         MemberConflictState   `json:"existing"`
}

//foundry:dto
type MemberConflictState struct {
	Name  string              `json:"name"`
	State localization.Status `json:"state"`
}

var MemberExists = foundryhttp.DefineErrorDetails(
	"member_exists", 409, "The member already exists.", MemberExistsDetailsJSON(),
)
var RegistrationClosed = foundryhttp.DefineError(
	"registration_closed", 409, "Registration is closed.",
)
```

Run the normal [generator](flat-routes.md#generated-helpers) to produce the descriptor.
`CreateMember` is the application's request body (`//foundry:dto http=body` with a `Name string`), `MemberCreated` its response (`//foundry:dto http=response` with an `ID model.ID[models.User]`), and `CreateMemberBody` and `MemberCreatedResponse` their generated descriptors. The exact error declarations belong to the endpoint's error contract:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/member_create.go#declare-error-endpoint -->
```go
var MemberCreate = func() foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, CreateMember, MemberCreated] {
	membersCreateRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "members.create", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/members"))
	return foundryhttp.DefineEndpoint(
		membersCreateRoute,
		foundryhttp.EmptyQuery(), CreateMemberBody(), MemberCreatedResponse(201),
		foundryhttp.Errors(MemberExists), MemberCreateErrors,
	)
}()
```

A failure with public details needs a payload, so map it in the handler; `MemberCreateErrors` from [translation](#recipe-translate-errors) answers the others. `createMember(name)` is the application's service call: it returns `*existingMember` (with `ID`, `Name` and `State` fields) when the name exists and `registrationClosed` when registration is closed, both domain errors that know nothing of HTTP. The entries in this example are public; applications check current resource authorization before disclosing details.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/member_create.go#map-domain-errors -->
```go
func HandleMemberCreate(_ context.Context, in foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, CreateMember]) (MemberCreated, error) {
	id, err := createMember(in.Body.Name)
	var existing *existingMember
	if errors.As(err, &existing) {
		// These entries are public. Real handlers check current resource
		// authorization before exposing an existing member's identity or state.
		return MemberCreated{}, MemberExists.New(MemberExistsDetails{ExistingMemberID: existing.ID, Existing: MemberConflictState{Name: existing.Name, State: existing.State}}).WithCause(err)
	}
	return MemberCreated{ID: id}, err
}
```

`MemberExists.New` requires the declared payload type; the declaration itself is not an error.
Do not mutate a bound payload before the response is written.

`MemberExists.Matches(err)` identifies this exact declaration and schema through
wrappers. It does not extract the payload. `errors.Is` and `errors.As` still find
the cause. Formatting and server diagnostics never expose payload or cause text;
the response contains only declared public text and successfully encoded details.
`Validate`, `Description` and `MessageDefinition` work as for plain declarations.

Services should return domain errors. Map them to these declarations at the HTTP
boundary: with `TranslateErrors`, or as `HandleMemberCreate` does with `errors.As`
when the answer needs a payload. This keeps a service usable
from commands, jobs or MCP without depending on HTTP status codes or requiring a
transport payload extraction API. A model-owned identifier prevents mixing Go
owners; it does **not** authorize disclosure. Check current resource and tenant
authorization before exposing the existing record's identifier or state.

A typed endpoint or a plain WebSocket admission can send details only when it declares that exact
code, status, message, details type and schema. An undeclared or mismatched error,
an unmatched request, or a raw route without declared admission errors fails closed to `internal_error` without
details. Encoding failures, panics, and whole-envelope size or depth overruns do
the same and are reported as server failures. Encoding runs once and is independent
of request cancellation, so a canceled context does not turn a valid 409 into 500.
Outer classification still wins: `http.Conflict.WithCause(detailed)` returns
409 `conflict` without details.

Router assembly refuses details on status 401, details on HEAD endpoints,
password output in details, and conflicting definitions or schemas for one code.
A plain declaration and a detailed declaration for the same code conflict.
Assembly also refuses response byte, node or depth limits below the declared
error's static floor: its envelope with empty details and the depth required by
the details schema. Larger payloads and localized messages can still exceed the
limits at runtime. The encoder reserves envelope work from the shared Steps budget.
Manifest readers repeat the relevant checks, including for hand-made documents.
Status 401 cannot carry details. The authenticated TypeScript transport may
discard a 401 body and replay the request when it receives a bare `Bearer`
challenge in `WWW-Authenticate`. Keep authentication failures separate from
business conflicts.

<a id="recipe-client-narrowing"></a>
## Client narrowing

`isOperationError(operation, error)` tells whether a caught error is an answer
that this operation declares: it checks the status, the code and the body. It
types the error, so a misspelled field and a code that the operation never
returns do not compile. Narrowing the code then selects the payload of a detailed
error; plain variants have no `details` property. Every entry exports the guard
for its own operations, and all entries use the same `APIError` class.
A HEAD answer has no body, so `isOperationError` never matches a HEAD operation;
read `error.status` of the `APIError`.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/error-details.ts#http-application-errors-example-2 -->
```typescript
export async function createMember(api: sdk.API, name: string) {
  try {
    return (await api.membersCreate({ body: { name } })).id;
  } catch (error) {
    if (sdk.isOperationError("membersCreate", error) && error.code === sdk.ErrorCode.MemberExists) {
      return error.response.details.existing_member_id;
    }
    throw error;
  }
}
```

`sdk` is the generated client entry, and the operation name `membersCreate` and its codes belong to the example application: they stand for the operations and codes of your own client. A form's submit action catches the same
narrowable error. Missing or malformed required details produce
`ResponseContractError`; tolerant enum decoding preserves newer server cases as
`UnknownEnumValue`. The guard validates the current received envelope each time.
Status alone cannot identify a business outcome; keep other failures explicit and never cast an
unknown response into a declared error. See [form outcomes](client-forms.md#recipe-form-outcomes)
for response-contract failures and uncertain mutation results.
`APIError` remains extensible for application metadata, causes and stack traces.

`error instanceof APIError` leaves `response` as `any`, because the class does not
know the operation. In code that handles the errors of any operation, assign it to
the type of the error body, and the compiler checks what follows:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/error-details.ts#shared-error-text -->
```typescript
export function failureText(error: unknown): string | undefined {
  if (!(error instanceof sdk.APIError)) return undefined;
  const response: sdk.ErrorResponse | undefined = error.response;
  return response?.message;
}
```

An operation with a [strict error policy](#recipe-strict-error-policy) answers with
its own body instead of `ErrorResponse`. Narrow it with `isOperationError`.

A rejected idempotent operation is not replayed. A detailed 409 from inside the
[idempotent runner](idempotent-operations.md) rolls back the business write, outbox entry
and claim. It consumes no retained-outcome quota. A same-key retry executes
against current state and can return different current details. Only a successful
committed result is stored for replay; do not treat a rejection as a durable
cached answer.
