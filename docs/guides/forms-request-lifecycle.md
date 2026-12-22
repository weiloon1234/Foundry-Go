# Typed forms and request lifecycle

Typed forms support URL-encoded bodies and opt-in preparation/authorization.
The [public consumer](../../tests/fixtures/consumer/requestflow/forms.go) contains
the complete declarations, handlers and shared rules below.

## Declare one concrete form

The application owns `Account` and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `http` as `foundryhttp`, `validation`, `value`.

<!-- compiled-source: tests/fixtures/consumer/requestflow/forms.go#submission-form -->
```go
//foundry:form
type Submission struct {
	Name    string                 `form:"name"`
	Title   value.Optional[string] `form:"title"`
	Blocked value.Optional[string] `form:"blocked"`
	Tags    []string               `form:"tags[]"`
}
```

Generation produces `SubmissionDescriptor()` and `SubmissionValidationFields()`.
The descriptor is `http.Query[Submission]`: the existing typed URL scalar bindings
are reused by `http.FormBody(SubmissionDescriptor())`. Pass that body to
`http.DefineEndpoint` with your route, independent query descriptor and response.
Generated validation fields retain both the DTO and field value types. Share
ordinary `validation.Rule[string]` values across form, query, JSON and multipart
fields without repeating the domain rule definitions.

The body media type is exactly `application/x-www-form-urlencoded`. UTF-8 charset
and identity content encoding are supported; unsupported media, charset or
compression returns 415. Percent decoding is strict; `+` means a space. Duplicate
scalar fields reject, while repeated fields retain order. Unknown names produce
redacted diagnostics. A query field never satisfies a body field with the same
name. Errors retain `/query/...` and `/body/...` source paths.

Omission leaves `value.Optional` unset. `title` and `title=` supply empty text;
`title=null` supplies the text "null". Nullable text has no implicit form encoding:
use JSON when omission/null/value are all needed. Structural decoding failures
return 400; decoded values rejected by domain rules return 422.

`EndpointLimits.Form` has separate byte, pair and issue caps. A byte overflow
returns 413, including chunked input; pair overflow returns 400. The parser has a
flat grammar, so wire nesting depth is zero. Dots/brackets are literal declared
names. `MergeQueries` and `EmbedQuery` compose concrete Go fields explicitly;
they never interpret arbitrary PHP-style nested keys. Kernel body limits remain
an additional ceiling. A zero `Form` budget is inactive; a form endpoint requires
positive form limits.

## Normalize, authorize, validate

`Prepare` supplies the default title. The endpoint rejects a supplied `Blocked` field.

<!-- compiled-source: tests/fixtures/consumer/requestflow/forms.go#submission-contracts -->
```go
//foundry:dto http=response
type Reply struct {
	Name  string   `json:"name"`
	Title string   `json:"title"`
	Query string   `json:"query"`
	Tags  []string `json:"tags,omitzero"`
}

// The URL query uses its own typed value, even where a wire name matches a body field.
type Search struct{ Name value.Optional[string] }
type Request = foundryhttp.Input[foundryhttp.NoPath, Search, Submission]

var NameRules = validation.All(validation.NonBlank[string](), validation.MinLength[string](2), validation.MaxLength[string](40))
```

The form endpoint registers each body rule once:

<!-- compiled-source: tests/fixtures/consumer/requestflow/guide_recipes.go#form-endpoint -->
```go
func formEndpoint(access foundryhttp.Access) foundryhttp.Endpoint[foundryhttp.NoPath, Search, Submission, Reply] {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "forms.submit", Method: foundryhttp.POST, Access: access}, foundryhttp.StaticPath("/form"))
	search := foundryhttp.DefineQuery(foundryhttp.OptionalQueryParam("name", foundryhttp.StringQuery[string](), func(q *Search) *value.Optional[string] { return &q.Name }))
	form := foundryhttp.DefineEndpoint(route, search, foundryhttp.FormBody(SubmissionDescriptor()), ReplyResponse(201))
	fields := SubmissionValidationFields()
	return foundryhttp.ValidateBody(form,
		validation.Rules(fields.Name, NameRules),
		validation.Rules(fields.Title, validation.Required(validation.MinLength[string](2))),
		validation.Rules(fields.Blocked, validation.Absent[string]()),
	)
}
```

`Prepare` normalizes the request into a search and a submission and returns an error when it cannot:

<!-- compiled-source: tests/fixtures/consumer/requestflow/forms.go#prepare-submission -->
```go
func Prepare(_ context.Context, input Request) (Search, Submission, error) {
	body := input.Body
	body.Name = strings.TrimSpace(body.Name)
	if !body.Title.IsSet() {
		body.Title = value.Set("Member")
	}
	return input.Query, body, nil
}
```

`preparedSubmission` attaches `Prepare` and the application's authorization callback to a form endpoint:

<!-- compiled-source: tests/fixtures/consumer/requestflow/guide_recipes.go#forms-request-lifecycle-2 -->
```go
func preparedSubmission(authorizeSubmission func(context.Context, Submission) error) foundryhttp.Endpoint[foundryhttp.NoPath, Search, Submission, Reply] {
	form := formEndpoint(foundryhttp.Public)
	form = foundryhttp.PrepareEndpoint(form, Prepare)
	form = foundryhttp.AuthorizeEndpoint(form, func(ctx context.Context, input Request) error {
		return authorizeSubmission(ctx, input.Body)
	})
	return form
}
```

Existing credential, signature, CSRF and transport admission runs first, then
path/query/body decoding. Preparation returns only query and body; the adapter
retains path identity. The order is decode, prohibited-input check, preparation,
request authorization, binding (model binding and its resource policy), validation,
then the handler, as a Laravel FormRequest authorizes before its rules. A denied caller therefore never
reaches validation rules that query the database, such as `Unique` or `Exists`,
except in the conditions and providers that the prohibited-input check runs
(below). An idempotent model binding, or one behind `http.AfterValidation` or
`http.AfterAuthenticatedValidation`, runs its resource policy after validation,
so a caller that policy denies does reach those rules.
Authorization receives prepared input that validation has not yet checked; treat
it as structurally decoded but unvalidated. Validation uses the prepared values.
Preparation cannot repair invalid syntax or a missing codec-required field.
Declare a field Optional if preparation supplies its default.

`http.HandleBound(endpoint, bind)` exposes the binding stage directly.
Authenticated and signed forms use their corresponding typed functions.
For model binding, pass `http.ForBinding(endpoint)` to `modelbinding.Bind`. `bind`
receives the prepared, authorized input, resolves request state such as a model,
and returns the handler that completes the request, closing over that state so
no second lookup is needed. Its error is published as returned (for example 404),
and validation and the handler do not run. [Model binding](http-model-binding.md)
uses it.

Built-in `Prohibited`/`Absent` rules also check the original decoded input before
preparation. Their conditions evaluate the original input on this preflight and
the prepared input during normal validation. Thus normalization cannot erase a
forbidden supplied field. The preflight precedes authorization and runs the
`When`/`Unless` conditions and `Provide` callbacks that enclose a `Prohibited`
or `Absent` rule, including any database query in them. It is not an element
identity mapping across arbitrary collection transforms. Use explicit domain
rules for application-specific policy.

Preparation and authorization callbacks must not perform business writes. Their
input is borrowed: copy referenced maps/slices before changing them. Preserve
Optional/Nullable state unless an explicit application transformation changes it.
Callbacks return ordinary errors; use declared safe HTTP errors for intentional
denials. A returned error is authoritative even if the request was canceled
while the callback ran. Unexpected errors, panic and Goexit produce internal
errors. A deadline that has already expired before or after a callback returns
503, because the request was fully read. Cancellation waits for callback exit
before releasing owned multipart files. Callbacks should observe their context
to finish promptly.

`PrepareEndpoint` and `AuthorizeEndpoint` each replace their own prior callback
on an independent endpoint value. `ValidateBody`, `ValidateQuery`, `ValidatePath`,
`ValidateHeaders`, and `ValidateInput` add rules in declaration order; they do not
replace earlier validation.
An explicitly nil callback fails registration. Without hooks, existing behavior
is unchanged. Configure hooks before applying signing or resource-binding adapters.

## Concrete guard actors

`Account` is the concrete actor type of the guarded form:

<!-- compiled-source: tests/fixtures/consumer/requestflow/forms.go#submission-actor -->
```go
type Account struct {
	ID      int64
	Enabled bool
}
```

Inputs: `binding foundryhttp.GuardBinding[Account]`, `scopes auth.AccessScopes[Account]`, `accountPolicy func(context.Context, Account, Submission) error`.

<!-- compiled-source: tests/fixtures/consumer/requestflow/guide_recipes.go#forms-request-lifecycle-3 -->
```go
form := formEndpoint(foundryhttp.Guarded)
prepared := foundryhttp.PrepareEndpoint(form, Prepare)
secured := foundryhttp.Authenticated(prepared, binding, foundryhttp.AllOf(foundryhttp.Scopes(scopes)))
secured = foundryhttp.AuthorizeActor(secured, func(ctx context.Context, actor Account, input Request) error {
	return accountPolicy(ctx, actor, input.Body)
})
```

The route declares Guarded access and a submission scope with `AllOf(Scopes(scopes))`.
The scope preserves the token ceiling; `AuthorizeActor` also decides whether this actor
may submit this request. A named guard chooses its concrete model
at assembly; no context cast is needed. `http.OptionallyAuthenticated` instead
passes `value.Optional[Account]` to its authorization hook and handler. Missing
credentials may be anonymous; invalid supplied credentials fail before decoding.
Authentication is not loaded a second time for authorization. `AuthorizeActor` and `AuthorizeOptionalActor` each replace their own actor callback;
they retain any endpoint-level authorization. The actor hook
runs at the request-authorization stage, after any endpoint-level authorization
and before validation, on idempotent replays too. A resource-specific policy
belongs after resource binding, where the loaded resource is available.

## Generated clients

The manifest records form fields and the optional preparation stage. OpenAPI
uses the exact form media type, explicit scalar/repeated properties and
`x-foundry-request-preparation`. Regenerate manifests and SDKs together.
The TypeScript SDK uses URLSearchParams escaping, retains repetition and bounds
wire bytes/pairs before transport. It does not stringify nested objects.

For endpoints with preparation, `validateRequest` still checks structural codecs
but reports `complete: false` with `request_preparation` skipped. Server validation
is authoritative after normalization; a client cannot reproduce an arbitrary Go
callback. Form and query scalar budgets are independent of the JSON body budget.

