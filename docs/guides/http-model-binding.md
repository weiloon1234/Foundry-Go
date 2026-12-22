# Typed route-model binding

<a id="agent-entry"></a>
## Agent entry

- [Scope and authorize resources](#recipe-scoped-resource-policy)

- Resolve: [Typed resource lookup](#recipe-bind-resource)
- Authenticate: [Resource authorization](#recipe-authenticated-binding)

<a id="recipe-bind-resource"></a>
## Resolve a typed resource

Further reading: [Nested resources](scoped-model-binding.md).

Model binding resolves decoded path keys into concrete models before a domain
handler runs. The original endpoint still owns parsing, validation, middleware,
errors, URL generation and the explicit response DTO.

The application owns `models.User` (a `//foundry:model` with a generated table `models.Users`, its `Status` field and the `models.StatusActive` value), `UserPath` (a generated path struct with one `User model.ID[models.User]` field), `UserResponse` (its response DTO with the generated `UserResponseResponse` descriptor) and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`, `http` as `foundryhttp`, `http/modelbinding`, `model`, `value`.

The request type of a bound handler carries the original input and the loaded model:

<!-- compiled-source: tests/fixtures/consumer/httpmodels/bindings.go#http-model-binding-show-request -->
```go
type ShowRequest = modelbinding.Input[UserPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.User]
```

A resolver loads the model from the path. `ShowEndpoint` is the application's ordinary typed endpoint for the user route (`foundryhttp.Endpoint[UserPath, NoQuery, NoBody, UserResponse]`) and `ShowHandler` the domain handler, `func(context.Context, ShowRequest) (UserResponse, error)`. Bind the resolver to the endpoint and register it:

<!-- compiled-source: tests/fixtures/consumer/httpmodels/bindings.go#http-model-binding-user-by-id -->
```go
func UserByID(db database.Executor) modelbinding.Resolver[UserPath, models.User] {
	return modelbinding.ByKey(db, orm.Keyed(models.Users.Query().Where(orm.Eq(models.Users.Status, models.StatusActive)), models.Users.Key()),
		func(p UserPath) model.ID[models.User] { return p.User })
}

func Router(db database.Executor, show ShowEndpoint, handle ShowHandler) (*foundryhttp.Router, error) {
	showUserBinding := foundryhttp.ForBinding(show)

	showUserEndpoint := UserByID(db)
	bound := modelbinding.Bind(showUserBinding, showUserEndpoint)

	return foundryhttp.NewRouter(bound.Handle(handle))
}
```

`show` is an ordinary typed endpoint. Its response is the generated
`UserResponseResponse(200)` contract. `handle` receives `ShowRequest`:
`in.Request` retains the original path/query/body values, and `in.Model` is the
loaded `models.User`. There is no second lookup in the handler. Application
assembly supplies the database; no global request or dependency container is
required inside a model.

## Query behavior

`ByKey` consumes `orm.Keyed(query, table.Key())` and calls its `Find` once. The model and primary-key
types remain intact, including named numeric/string natural keys. The supplied
query retains filters, soft-delete visibility, eager relations and retrieval
hooks. Eager loads and hooks can perform their normal additional queries; one
binding resolution does not promise exactly one SQL statement in those cases.

A malformed path key returns 400 before database access. An omitted lookup result
returns 404. An existing model outside the declared filter or parent scope also
appears absent. Database failures and failed retrieval hooks remain errors and
never become an absent model. Framework endpoints resolve the model at their
binding stage (`HandleBound`): after request authorization and before
validation, as Laravel resolves route bindings before a FormRequest's rules. A
missing model is therefore 404, and a `modelbinding.AuthorizeResource` resource denial 403,
even when the body would also fail validation (422). The handler receives the
model from that single lookup. A custom handler transport opts into resolution after validation with
`http.AfterValidation(custom)`; an undeclared binding stage is not inferred. Idempotent model-bound endpoints resolve inside their
preparation, after validation. Signature checks on a `SignedEndpoint` still
happen before any path decoding or model resolution.

`WithMissing` replaces the default 404 for an omitted result, for example with a
declared application error or a 410 for archived resources. Use `modelbinding.WithMissing(UserByID(db), handler)`, where `handler` has type
`func(context.Context, UserPath) error` and returns a declared
application error.

The callback receives the decoded path, runs in an owned callback (panics become
internal errors) and is never invoked for lookup failures. Returning nil keeps 404.

There is no implicit transaction or row lock. Model writes and any required
transaction-scoped reads remain part of the domain operation. Locked query types
cannot be passed to `ByKey`, since their execution contract requires a transaction.
A later request resolves the model again; bindings retain no cross-request cache.

## Custom keys and parent scopes

Use `Define` for a slug, tenant-aware query, alternate key or child route. The
callback returns `value.Optional[Model]`, preserving the same missing/error rules.
A child resolver uses ordinary typed predicates (`models.Order` is the application's model with a `BuyerID` owner field):

<!-- compiled-source: tests/fixtures/consumer/httpmodels/bindings.go#http-model-binding-order-within-user -->
```go
// A child resolver supplies its domain ownership scope through ordinary typed
// predicates. An existing child outside the supplied parent resolves as absent.
type OrderPath struct {
	User  model.ID[models.User]
	Order model.ID[models.Order]
}

func OrderWithinUser(db database.Executor) modelbinding.Resolver[OrderPath, models.Order] {
	return modelbinding.Define(func(ctx context.Context, p OrderPath) (value.Optional[models.Order], error) {
		return orm.Keyed(models.Orders.Query().Where(orm.Eq(models.Orders.BuyerID, p.User)), models.Orders.Key()).Find(ctx, db, p.Order)
	})
}
```

If domain logic needs a loaded parent before constructing the child's query,
call `modelbinding.Resolve(parent, ctx, path)` with its typed resolver in the
custom callback, then use that concrete parent in the child scope. Return failures immediately. There is
no guessed relationship name, string field lookup or raw SQL involved. Permission
checks remain explicit domain/auth policies; matching a route key alone does not
authorize access.

## Models, getters and response DTOs

Loaded fields retain their stored values. Choose stored fields or typed getters
explicitly while constructing the declared response DTO, following the handwritten
field documentation and [getter contracts](model-accessors.md) and [mutator contracts](model-mutators.md).
Model binding does not run getters implicitly or add model fields to the public
wire schema. Endpoint inspection remains the original transport contract.

Configure the original endpoint's scope, validation, limits, middleware and signer
before `Bind`. Continue using that descriptor for typed URL generation. Both
ordinary and signed endpoints share the same binding adapter.

## Failure and cancellation

Resolver callbacks receive the request context and must support concurrent
requests. `Resolve` returns no partial model when a lookup fails or cancellation
is observed. Panics and `runtime.Goexit` are contained as internal failures.
Cancellation never abandons an active callback or releases its resources early;
cooperative database cancellation and the existing HTTP timeouts still apply.

Zero resolvers, nil executors/queries/selectors, a nil missing handler and
invalid query declarations reject registration. Registration validates the whole
declaration once — each nested ancestor exactly once — without resolving a model
or opening a transaction; requests then resolve without revalidating. A direct
`Resolve` call validates once per call and resolves nested parents without
revalidating each level. Custom resolver errors preserve private causes;
response classification follows the endpoint's existing error declarations.

`modelbinding.ValidateResolver(resolver)` runs that declaration check on its own
without invoking the lookup; for `ByKey` it calls the supplied query's `Validate`
method, so a test can reject a bad resolver early. `modelbinding.DescribeEndpoint(endpoint)` and
`modelbinding.DescribeAuthenticatedEndpoint(endpoint)` validate a model-binding
endpoint the same way and return its transport `http.EndpointInfo`; the stored
model never becomes a request or response DTO. Both `Handle` methods already
perform the corresponding checks, so these are for tooling and tests.


## Typed authentication composition

`BindAuthenticated(transport, resolver)` combines a required or optional typed
authentication transport with a distinct bound resource. Its handler receives
`(context.Context, Subject, Input[P,Q,B,Resource])`. Required transports retain
their concrete authenticated model; optional transports retain `value.Optional[M]`.
Pass the explicit capability for the transport family:

| Endpoint | Binding capability |
| --- | --- |
| Ordinary | `http.ForBinding(endpoint)` |
| Signed | `http.ForSignedBinding(endpoint)` |
| Required actor | `http.ForAuthenticatedBinding(endpoint)` |
| Optional actor | `http.ForOptionalBinding(endpoint)` |
| Signed required actor | `http.ForSignedAuthenticatedBinding(endpoint)` |
| Signed optional actor | `http.ForSignedOptionalBinding(endpoint)` |

`modelbinding.Transport` and `modelbinding.AuthenticatedTransport` require
`Validate`, `Description` and `HandleBound`. A custom staged transport implements
these methods directly. A custom handler transport explicitly selects
`http.AfterValidation(custom)` or `http.AfterAuthenticatedValidation(custom)`;
its handler position determines when the resource resolves.

Authentication, token scopes, permissions and signatures execute before decoding
or model resolution. The shared resolver still runs once per request, at the
binding stage before validation; resource policies remain explicit. See [authentication composition](authentication.md#signed-endpoints-and-bound-resources).


Replay binding is explicit. Construct the HTTP replay descriptor with
`http.Idempotent`, `http.IdempotentSigned`, or `http.IdempotentAuthenticated`, then
pass it and the resolver to `modelbinding.BindIdempotent` or
`modelbinding.BindAuthenticatedIdempotent`. Configure a resource policy with
`modelbinding.AuthorizeIdempotentResource` or
`modelbinding.AuthorizeAuthenticatedIdempotentResource`. Ordinary bound endpoints
carry no replay capability. Optional actors, signed authenticated endpoints, and
custom handler transports do not supply these concrete replay descriptors.

Resource resolution and policy checks still run on every replay attempt before
claiming or replaying an outcome. Replay binding retains its existing position
after input validation. Ordinary binding runs before validation. Custom handler
transports explicitly select late binding through `http.AfterValidation` or
`http.AfterAuthenticatedValidation`; custom staged transports implement the
required `HandleBound` capability directly.

<a id="recipe-authenticated-binding"></a>
## Bind an authenticated resource

Resource policy runs before domain behavior.

The application owns `models.User`, `models.Order`, `OrderPath` (a path struct with one `Order model.ID[models.Order]` field) and `ReadOrder`, its `auth.Policy` of a user reading an order. Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `fault`, `http` as `foundryhttp`, `http/modelbinding`. The concrete types the route is built from are:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composed_routes.go#bound-order-aliases -->
```go
type OrderInput = modelbinding.Input[OrderPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.Order]
type OrderEndpoint = foundryhttp.AuthenticatedEndpoint[OrderPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.User, foundryhttp.NoContent]
type OrderTransport = modelbinding.AuthenticatedTransport[OrderPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.User, foundryhttp.NoContent]
```

Compose the authenticated transport with the resource and apply the policy before domain behavior:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composed_routes.go#authenticated-resource -->
```go
func BoundOrder(endpoint OrderTransport, resolver modelbinding.Resolver[OrderPath, models.Order], guard auth.Guard[models.User], read func(context.Context, models.User, models.Order) error) foundryhttp.RouteRegistration {
	if read == nil {
		return foundryhttp.InvalidRouteRegistration(fault.New(fault.Invalid, "order route requires domain behavior"))
	}
	return modelbinding.BindAuthenticated(endpoint, resolver).Handle(func(ctx context.Context, subject models.User, input OrderInput) (foundryhttp.NoContent, error) {
		if err := ReadOrder.Authorize(ctx, guard, input.Model); err != nil {
			return foundryhttp.NoContent{}, err
		}
		return foundryhttp.NoContent{}, read(ctx, subject, input.Model)
	})
}
```

<a id="recipe-scoped-resource-policy"></a>
## Scope and authorize resources

Resolve the resource inside the authenticated actor's ownership scope. A missing
or differently owned record is 404. The resource policy runs before the handler;
a policy or lookup error denies access. Keep counts and validation lookups under
the same actor or tenant constraint.

`OrderEndpoint`, `OrderInput`, `OrderPath`, `ReadOrder` and the framework imports are those of [the authenticated resource above](#recipe-authenticated-binding); `endpoint` is the order route configured with its declared scopes and permission, and `binding` the guard's `foundryhttp.GuardBinding[models.User]`. Framework imports also include `database`, `database/orm` and `value`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#scoped-resource-policy -->
```go
func ScopedOrderRoute(db database.Executor, endpoint OrderEndpoint, binding foundryhttp.GuardBinding[models.User], read func(context.Context, models.User, models.Order) error) foundryhttp.RouteRegistration {
	guard := binding.Guard()
	resolver := modelbinding.Define(func(ctx context.Context, path OrderPath) (value.Optional[models.Order], error) {
		actor, err := guard.Require(ctx)
		if err != nil {
			return value.Optional[models.Order]{}, err
		}
		return orm.Keyed(models.Orders.Query().Where(orm.Eq(models.Orders.BuyerID, actor.ID)), models.Orders.Key()).Find(ctx, db, path.Order)
	})

	endpointBinding := foundryhttp.ForAuthenticatedBinding(endpoint)
	bound := modelbinding.BindAuthenticated(endpointBinding, resolver)

	authorized := modelbinding.AuthorizeAuthenticatedResource(bound, func(ctx context.Context, _ models.User, in OrderInput) error {
		return ReadOrder.Authorize(ctx, guard, in.Model)
	})
	return authorized.Handle(func(ctx context.Context, actor models.User, in OrderInput) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, read(ctx, actor, in.Model)
	})
}
```

For nested resources, use the typed relation helpers in
[scoped model binding](scoped-model-binding.md).
