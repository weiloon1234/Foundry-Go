# Model-first authentication

In the examples, `models` is the application's model package. Its models and
stored references come from the application's declarations and `foundry generate`.

Typed providers, guards, permissions and policies resolve concrete models once per request. HTTP adapters retain model and resource ownership through ordinary, signed and native handlers.

<a id="agent-entry"></a>
## Agent entry

- [Declare a model provider](#recipe-declare-provider)
- [Register actor guards](#recipe-register-guards)
- [Declare token scopes](access-scopes.md#recipe-access-scopes)
- [Declare permissions](#recipe-declare-permission)
- [Require any complete alternative](#recipe-any-of-guards)
- [Declare resource policies](#recipe-resource-policy)
- [Bind a guard to HTTP](#recipe-bind-guard)
- [State who may call a guarded route](#recipe-access-rule)
- [Construct password login](#recipe-password-login)
- [Share credential protection](redis.md#recipe-credential-stores)
- [Protect password login](login-lockout.md#recipe-password-lockout)
- [Scope resource access](http-model-binding.md#recipe-scoped-resource-policy)
- [Deliver tokens](tokens.md#recipe-token-delivery)

<a id="recipe-declare-provider"></a>
## One provider, multiple guards

Declare the account with the model directive. Its generated `FoundryIdentity`
method satisfies the subject identity contract; the provider reuses the stored
key codec.

The application owns `Account`, `models.User`, `models.Order`, and `Operator` and any generated tables or identities used below.

`models.Status` is the application's string-backed `//foundry:enum`, with `StatusActive = "active"` and `StatusDisabled = "disabled"`; generate its enum descriptor with the model package.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `attribution`, `auth`, `testkit/auth` as `authtest`, `database`, `fault`, `http` as `foundryhttp`, `model`, `http/modelbinding`, `database/orm`, `auth/password`, `auth/ormauth`, `ratelimit`, `secret`, `auth/session`, `auth/token`, `value`. Standard-library aliases: `net/http` as `stdhttp`.

<!-- compiled-source: tests/fixtures/goway/modelguide/account.go#account-provider -->
```go
//foundry:model table=guide_accounts var=Accounts key=ID
type Account struct {
	ID      int64
	Enabled bool
}

func AccountProvider(db database.Executor) auth.Provider[Account, int64] {
	return auth.DefineProvider("accounts", (Account{}).FoundryReference(),
		func(ctx context.Context, id int64) (value.Optional[Account], error) {
			return orm.Find(ctx, db, Accounts.Table, id)
		}, func(_ context.Context, account Account) (bool, error) { return account.Enabled, nil })
}
```

The [compiling consumer](../../tests/fixtures/consumer/authenticating/accounts.go)
uses handwritten ORM models. The [session adapter](sessions.md) supplies
PostgreSQL-backed credentials; [tokens](tokens.md) and [browser login flows](browser-sessions.md) reuse the same provider. No static-token fixture is a production login implementation.

`Provider[M, K]` retains the concrete model and stored key type. It checks the
returned model's declared stored identity against the verified identity. Omitted models
and an eligibility check returning false reject authentication. Provider failures
remain errors, even if a callback also returned a model. Read getters never change
credential identity; an Actor or a second model hydration is unnecessary.

Reuse a provider declaration across guards. Registering different declarations
with the same provider name fails. Repeated guard/policy names fail too. A new
guard with the same name cannot impersonate a registered declaration.

<a id="recipe-register-guards"></a>
## Register actor guards

Reuse the provider and register the exact guards, permissions and resource policies
that their routes use. Access scopes are declared on the token binding, not as
permission callbacks in the registry. Keep names stable across deployments.

<!-- compiled-source: tests/fixtures/consumer/authenticating/accounts.go#resource-policy -->
```go
var ReadOrder = auth.DefinePolicy("orders.read", func(_ context.Context, user models.User, order models.Order) (bool, error) {
	return order.BuyerID == user.ID, nil
})
```

`ViewAccount` is a permission that holds for active users:

<!-- compiled-source: tests/fixtures/consumer/authenticating/permissions.go#declare-permission -->
```go
var ViewAccount = auth.DefinePermission("accounts.view", func(_ context.Context, user models.User) (bool, error) {
	return user.Status == models.StatusActive, nil
})
```

`AccountGuards` registers the user guards from a provider, a token strategy and a
session strategy:

<!-- compiled-source: tests/fixtures/consumer/authenticating/accounts.go#register-guards -->
```go
func AccountGuards(provider auth.Provider[models.User, model.ID[models.User]], token auth.Strategy[models.User, model.ID[models.User]], session auth.Strategy[models.User, model.ID[models.User]]) (*auth.Registry, auth.Guard[models.User], auth.Guard[models.User], error) {
	api := auth.DefineGuard("users.api", provider, token)
	web := auth.DefineGuard("users.web", provider, session)
	registry, err := auth.NewRegistry(auth.DefaultConfig(), api.Registration(), web.Registration(), ReadOrder.Registration(), ViewAccount.Registration())
	return registry, api, web, err
}
```

## Strategies and credentials

`DefineStrategy[M, K](source, verify)` declares a strategy. Its `verify` receives
the `secret.String` of the named source and returns
`value.Optional[auth.Proof[M, K]]` and an error. It runs only when that source is
present. The trusted adapter must verify credentials, expiration,
revocation and any cryptographic checks before calling
`auth.NewProof(reference, auth.Authenticated)`.

A proof freezes a stored reference. Its constructor does not authenticate a
password or token. Client-supplied identities and attribution are never proofs.
`PendingMFA` proofs cannot supply models to ordinary handlers or policies; they
produce `MFARequired`. [MFA enrollment and challenge completion](mfa.md) use
separate typed operations and never pass a pending model to these guards.

`NewCredentials` snapshots named secrets. Missing sources are omitted; an empty
present source is rejected. Limits are 32 sources, 16 KiB per secret and 64 KiB
combined. Routine formatting/JSON does not expose credential/proof contents.

A transport that already exchanged a credential at a trusted boundary, such as a
WebSocket hub redeeming a [handshake ticket](websocket.md#handshake-tickets-for-bearer-token-browsers),
carries an `auth.BoundCredential` instead of a secret. `BindStrategy(strategy,
verify)` returns the strategy together with the only `Binder` that can create
its bound credentials; `Credentials.WithBound(source, bound)` attaches one, and
a source holds either a secret or a bound credential, never both. Transport
capture never creates bound credentials, a bound credential from another binder
is unauthenticated, and every new scope re-verifies it, so revocation and current
eligibility still apply. `token.Tokens` binds redeemed tickets this way. For a guard
that accepts only bound credentials, such as single-use tickets, pass a strategy
whose verifier returns `auth.Unauthenticated`: it refuses every presented secret, so
only the `Binder` can create a credential.

## Request scopes and ownership

The blocks in this section continue one scope: an `Inputs:` line names only what no earlier block in the section has introduced.

Inputs: `ctx context.Context`, `api auth.Guard[models.User]`, `web auth.Guard[models.User]`, `credentials auth.Credentials`, `readOrder auth.Policy[models.User, models.Order]`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/scope_recipes.go#manual-request-scope -->
```go
registry, err := auth.NewRegistry(auth.DefaultConfig(), api.Registration(), web.Registration(), readOrder.Registration())
if err != nil {
	return models.User{}, err
}
scope, err := registry.NewScope(ctx, credentials)
if err != nil {
	return models.User{}, err
}
defer scope.Close()
ctx = scope.Context()
return api.Require(ctx)
```

Inputs: `settings application.Settings`.

With configured `application.New` assembly, contribute policies, permissions and
hooks to the application-owned registry instead of building one:

<!-- compiled-source: tests/fixtures/consumer/authenticating/scope_recipes.go#configured-authorization -->
```go
return application.New(settings).Register(application.Authorization("app.authorization",
	application.Authorize(ViewAccount), application.Authorize(readOrder),
)).Build(ctx)
```

`application.NewBrowserGuard` and `application.NewTokenGuard` derive their
registry from `application.AuthorizationKey` with `Registry.With`, so every
contributed declaration (including `auth.RegisterAuthorization` contributions
from plugins) is available to their routes, `Permissions` and handlers. A
derived registry shares its parent's configuration and callback capacity, rejects
duplicate names, and never modifies the parent. `Services.Authorization()`
returns the shared registry.

HTTP adapters own this setup and cleanup automatically. Manual scopes are for an
explicit authorization boundary, not a process-global user or a WebSocket
connection lifetime. A new scope verifies credentials and resolves current state.
Closing it cancels and waits for its callbacks and prevents reuse, including
through `context.WithoutCancel`.

Concurrent calls coalesce once per registered guard per scope, including failed
results. Different guards remain isolated. Their declaration identity includes a
fixed provider/model and the scope freezes credential inputs; raw ID collisions
cannot share cache entries. Policies run for every resource/check, using the
scope's current model snapshot. Revocation and account/permission changes are
observed by a new scope, not continuously during the current request.

The default registry permits 128 concurrent callbacks and gives each operation
five seconds. Configure both explicitly through `auth.Config`. A burst queues for
at most min(`Timeout`, 5s) before its budget starts, then fails with
`fault.Overloaded` (HTTP 503). A callback that ignores cancellation retains its
slot until actual exit; timeout never publishes
its late model. An initiating caller's cancellation is cached as a failure; other
waiters can cancel independently. No implicit verification retry occurs. Recursive
same-guard resolution fails instead of deadlocking. A policy or guard evaluated
from within another callback of the same scope runs inside that callback's slot
instead of queueing again, so nested evaluation never waits for its own parent.

Models are Go struct values. Treat maps, slices, pointers and other reference-valued
fields returned from a scope as read-only; clone such fields before modifying them.
Callbacks must return owned models and be safe for concurrent requests. Foundry
does not invent a reflection-based deep copy or turn presentation getters into
stored values. Do not call `Close` from a callback belonging to that scope.

<a id="recipe-resource-policy"></a>
## Concrete policies and handlers

`ReadOrder` is a policy between a user and an order:

<!-- compiled-source: tests/fixtures/consumer/authenticating/accounts.go#resource-policy -->
```go
var ReadOrder = auth.DefinePolicy("orders.read", func(_ context.Context, user models.User, order models.Order) (bool, error) {
	return order.BuyerID == user.ID, nil
})
```

`CheckOrder` authorizes the guard's actor against one order:

<!-- compiled-source: tests/fixtures/consumer/authenticating/accounts.go#check-resource-policy -->
```go
func CheckOrder(ctx context.Context, guard auth.Guard[models.User], order models.Order) error {
	return ReadOrder.Authorize(ctx, guard, order)
}
```

The policy model must match the guard, and its resource type must match the
supplied value. Callers cannot substitute an unauthenticated user model.
`Allows` returns `(bool, error)`; `Authorize` converts false to `auth.Forbidden`.
Neither method caches decisions or restores authority from token claims.

A policy can explain a denial by returning `(false, auth.NewDenial(code,
message))` with a stable application code and a message safe for the caller.
`Inspect` returns an `auth.Decision` whose `Denial()` exposes it; `Authorize`
returns an error that wraps the `*auth.Denial` (read it with `errors.As`, not a
type assertion), still matches `errors.Is(err, auth.Forbidden)` and maps to HTTP
403. To publish the code, wrap it in a declared endpoint error.

## Authorization hooks

Inputs: `isSuperAdmin func(context.Context, models.User) (bool, error)`, `readOnlyMode *atomic.Bool`.

Hooks run around every policy and permission for their model type in a registry
that contains them:

<!-- compiled-source: tests/fixtures/consumer/authenticating/scope_recipes.go#policy-hooks -->
```go
superAdmin := auth.DefineBefore("users.super_admin",
	func(ctx context.Context, user models.User, _ auth.PolicyName) (auth.Verdict, error) {
		allowed, err := isSuperAdmin(ctx, user)
		if err != nil {
			return auth.Abstain, err
		}
		if allowed {
			return auth.Allow, nil
		}
		return auth.Abstain, nil
	})
readOnly := auth.DefineAfter("users.read_only",
	func(_ context.Context, _ models.User, policy auth.PolicyName) (auth.Verdict, error) {
		if readOnlyMode.Load() && policy != "orders.read" {
			return auth.Deny, nil
		}
		return auth.Abstain, nil
	})
```

`Before` hooks run in registration order; the first `Allow` or `Deny` decides
and the policy callback does not run. `After` hooks run after every allow,
including one granted by a `Before` hook, so a global kill-switch (read-only
mode, a suspension) also stops super-administrators; they can veto with `Deny`
but never turn a denial into an allow. Hooks receive
the current model and the policy name, never the resource. A hook error denies;
it never grants. Hooks share the policy registry's bounds and isolation.

`auth.DefineGuestPolicy` evaluates `value.Optional[M]`: an anonymous request
receives an omitted model instead of `auth.Unauthenticated`, while invalid,
revoked or pending credentials still fail. Hooks apply only when a model is
present.

<a id="recipe-bind-guard"></a>
## Bind a guard to HTTP

These aliases name the token service and the issued token for the application's user model:

<!-- compiled-source: tests/fixtures/consumer/authenticating/tokens.go#user-token-types -->
```go
type UserTokens = token.Tokens[models.User, model.ID[models.User]]
type IssuedUserToken = token.Issued[models.User, model.ID[models.User]]
```

`TokenBinding` binds the token guard for HTTP:

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#bind-token-guard -->
```go
func TokenBinding(tokens *UserTokens) (foundryhttp.GuardBinding[models.User], error) {
	guard := tokens.Guard()
	registry, err := auth.NewRegistry(auth.DefaultConfig(), guard.Registration(), ViewAccount.Registration(), ReadOrder.Registration())
	if err != nil {
		return foundryhttp.GuardBinding[models.User]{}, err
	}
	transport, err := foundryhttp.NewAuthentication(registry, foundryhttp.BearerCredential(guard.Source()))
	if err != nil {
		return foundryhttp.GuardBinding[models.User]{}, err
	}
	return foundryhttp.BindGuard(transport, guard)
}
```

A handler receives its transport input as `foundryhttp.Input[Path, Query, Body]`.
Response DTOs remain declared separately; stored model fields never
become an automatic JSON response. Use explicit custom getters when mapping DTOs.

<a id="recipe-access-rule"></a>
### State who may call a guarded route

Every guarded route takes an access rule alongside its binding from
`http.BindGuard(authentication, guard)`. Choose one of three decisions:

- A named rule: `http.AllOf(http.Scopes(...), http.Permissions(...))` requires every
  listed scope and permission; `http.AnyOf(...)` accepts one complete alternative.
- `binding.AnyActor()` for a read that every signed-in actor of the guard may make.
- `binding.AnyActorSigningOut()` for logout that only ends the caller's own session.

The rule follows the guard's credential kind. A token guard (bearer tokens, refresh-cookie
tokens, any strategy built from your own callback) carries scope grants, so a state-changing
route always names a scope, except that own-session logout case: a token's scopes are its
ceiling, and a resource permission alone does not express that ceiling. Registration
refuses `AnyActor()` on POST, PUT, PATCH and DELETE of a token guard, and refuses
`AnyActorSigningOut()` on every other method, where `AnyActor()` is the spelling. A session
guard (`session.New`, browser sessions, impersonation sessions) carries no scope grants, so
no scope rule can admit it: it accepts `AnyActor()` and named rules without a scope on
every method, and registration refuses `AnyActorSigningOut()` and `http.Scopes(...)` on it. Framework-owned datatable queries and export tickets travel over POST but remain
reads; `datatable.ReadAccess` and `datatable.ExportAccess` accept `AnyActor()` and refuse
`AnyActorSigningOut()`.
Applications cannot mark their own POST as a read: an application POST names a scope.

A named rule follows the same ceiling. On a token guard, a POST, PUT, PATCH or DELETE
route names a scope in every alternative: `http.AllOf(http.Permissions(...))`, and an
`http.AnyOf` with one permission-only alternative, are refused when the route registers
with `POST /profile (profile): invalid: http.Permissions(...) without http.Scopes(...) opens a state-changing route to a token of any scope: name a scope in the rule, and in every http.AnyOf alternative`.
A token's scopes are its ceiling and a permission belongs to the actor, so a permission
alone lets a token issued for reading write; with a scope named, the permission narrows
who among the scope's holders may act. A permission-only rule stays valid on GET and
HEAD routes, on every method of a session guard, and in `datatable.ReadAccess` and
`datatable.ExportAccess`.

`openProfile` declares the open read case:

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#open-profile -->
```go
func openProfile(endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.NoContent], binding foundryhttp.GuardBinding[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, binding.AnyActor())
}
```

For token logout, declare the narrower purpose explicitly (a session guard ends its own session with `AnyActor()`):

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#signing-out -->
```go
func signingOut(tokens *UserTokens, binding foundryhttp.GuardBinding[models.User]) foundryhttp.RouteRegistration {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "session.logout", Method: foundryhttp.POST, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/session/logout"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204))
	return foundryhttp.Authenticated(endpoint, binding, binding.AnyActorSigningOut()).Handle(func(ctx context.Context, _ models.User, _ ProfileInput) (foundryhttp.NoContent, error) {
		_, err := tokens.RevokeCurrent(ctx)
		return foundryhttp.NoContent{}, err
	})
}
```

Two mistakes fail to compile. Leaving the rule out is refused with this message; write
an access rule (the `have` line shows your own types):

```text
not enough arguments in call to http.Authenticated
	have ("github.com/weiloon1234/Foundry-Go/http".Endpoint["github.com/weiloon1234/Foundry-Go/http".NoPath, "github.com/weiloon1234/Foundry-Go/http".NoQuery, "github.com/weiloon1234/Foundry-Go/http".NoBody, "github.com/weiloon1234/Foundry-Go/http".NoContent], "github.com/weiloon1234/Foundry-Go/http".GuardBinding[models.User])
	want ("github.com/weiloon1234/Foundry-Go/http".Endpoint[P, Q, B, R], "github.com/weiloon1234/Foundry-Go/http".GuardBinding[M], "github.com/weiloon1234/Foundry-Go/http".AccessRule[M], ..."github.com/weiloon1234/Foundry-Go/http".ActorOption[M])
```

Passing `http.Scopes(scopes)` or `http.Permissions(...)` directly is refused with the next
message; wrap them in `http.AllOf`:

```text
in call to http.Authenticated, type "github.com/weiloon1234/Foundry-Go/http".RequirementOption[models.User] of http.Scopes(scopes) does not match inferred type "github.com/weiloon1234/Foundry-Go/http".AccessRule[models.User] for "github.com/weiloon1234/Foundry-Go/http".AccessRule[M]
```

`http.ConfigureAuthenticated` takes only `http.ActorMiddleware`, so a scope passed to it
is refused the same way, naming `ActorOption`:

```text
in call to http.ConfigureAuthenticated, type "github.com/weiloon1234/Foundry-Go/http".RequirementOption[models.User] of http.Scopes(scopes) does not match inferred type "github.com/weiloon1234/Foundry-Go/http".ActorOption[models.User] for "github.com/weiloon1234/Foundry-Go/http".ActorOption[M]
```

The rule is the same argument of `http.TicketAuthenticated`, `http.RouteAuthenticated`
(a raw route), `pagination.Authenticated` and the `Routes` of the webhook and outbound
capture viewers, and the single argument of `datatable.ReadAccess` and
`datatable.ExportAccess`. There is no second spelling: a constructor that takes a guard
instead of a binding does not exist. A rule that none of those constructors produced (a
nil value or the zero `GuardAlternative`) is refused when the route registers, and the
message names the route and the fix, for example
`GET /profile (profile): invalid: a guarded route requires an access rule: http.AllOf, http.AnyOf, binding.AnyActor() or binding.AnyActorSigningOut()`.

An unbound `Guarded` route cannot register a handler, including a raw handler.
Required authentication runs before path/query/body decoding. Use
`http.OptionallyAuthenticated` (`http.RouteOptionallyAuthenticated` for a raw route) on a
`Public` endpoint to receive `value.Optional[User]`:
only an absent credential is anonymous. Invalid, disabled, revoked or pending
credentials remain errors. An adapter validates the guard registration and source
at assembly. Route inspection includes the actual guard/provider names and
optional flag; it exposes no credential material.

Bearer sources reject repeated headers, malformed token grammar and oversized
values. Rejected bearer credentials return a `WWW-Authenticate: Bearer` challenge;
token syntax follows [RFC 6750](https://www.rfc-editor.org/rfc/rfc6750.html#section-2.1). Tokens in query strings are never used. `CookieCredential` reuses an
existing `Cookie[secret.String]` with `SecretCookie()` as its codec; parsing alone
does not implement a secure session or CSRF protection. Browsers attach cookies
to cross-site requests, so `NewAuthentication` rejects a cookie source unless
`NewCookieAuthentication` (or the browser-session adapter) supplies origin/CSRF
protection, or the source explicitly opts out with
`CookieCredential(...).WithoutOriginProtection()`, for example when another layer
validates the WebSocket `Origin` or the routes never change state. An adapter
snapshots all its configured sources, so malformed configured inputs fail the request. Use
separate adapters sharing the same registry when routes select different input
sets. The [browser session adapter](browser-sessions.md) supplies the session/cookie/CSRF
policy as one typed integration.

HTTP maps auth failures into its shared `unauthenticated`, `forbidden` and
`mfa_required` contracts. `auth.CredentialLimit` (a subject reached its session or
token cap under `RejectNew`) maps to 409 `conflict`, and
`auth.ConfirmationRequired` and `auth.ImpersonationForbidden` to 403 `forbidden`. Capacity exhaustion
(`fault.Overloaded`) and an unclassified deadline or cancellation map to 503
`unavailable`. Internal causes remain available to `errors.Is/As` but
never become response text. Ordinary domain HTTP errors are preserved. Typed ordinary, signed, model-bound and native/raw authentication adapters are
verified through independent consumer and transport tests.

<a id="recipe-declare-permission"></a>
## Typed permissions

`auth.Permission[M]` is a model-owned capability without a resource argument.
It reuses `Policy` registration, callback limits, error handling and per-check
evaluation. A `PermissionName` is distinct from an `AccessScopeName`: a token's
scope limits the credential, while a permission evaluates current domain state.

<!-- compiled-source: tests/fixtures/consumer/authenticating/permissions.go#declare-permission -->
```go
var ViewAccount = auth.DefinePermission("accounts.view", func(_ context.Context, user models.User) (bool, error) {
	return user.Status == models.StatusActive, nil
})
```

A callback can read typed role/permission relations when the domain requires
them. Foundry does not serialize the resulting decision into a permanent Actor
or token claim. Model fields are the current request snapshot; relation lookups
inside the callback evaluate whenever the permission is checked. The domain owns
its role schema and decides which stored state grants the declared capability.

Permissions and resource policies share one registry namespace. Duplicate names
fail, and a second declaration with the same name cannot impersonate the original.
`ValidateIn(registry)` permits exact registration checks during assembly without
running a callback. Ordinary `Authorize` still verifies the selected guard, and
an error from the authority never becomes an allow decision.

<!-- compiled-source: tests/fixtures/consumer/authenticating/accounts.go#profile-endpoint-type -->
```go
type ProfileEndpoint = foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.User, foundryhttp.NoContent]
```

`PermissionProfile` binds the profile declaration to its guard and requires the `ViewAccount` permission:

<!-- compiled-source: tests/fixtures/consumer/authenticating/permissions.go#configure-permission -->
```go
func PermissionProfile(endpoint ProfileDeclaration, binding foundryhttp.GuardBinding[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Permissions(ViewAccount)))
}
```

The HTTP adapter accepts a nonempty list once, takes an owned copy, validates all
registrations and rejects duplicate requirements. Every permission must pass,
in declaration order, after guard/scope admission and before input decoding.
Denial stops later checks and the handler. Resource-specific policies remain
explicit in the handler or service. Route metadata includes typed
`RequiredPermissions` alongside `RequiredScopes`; inspection returns owned copies.
The [consumer](../../tests/fixtures/consumer/authenticating/permissions.go) uses
these actual declarations in its ordinary profile route.

When a rule needs a permission and the access scope of the same name, declare
them once with `auth.NewCapability` and require it with `http.Holds`; see
[capabilities](access-scopes.md#recipe-capabilities).

<a id="recipe-any-of-guards"></a>
## Require any complete alternative

`http.AnyOf` accepts `http.AllOf` branches for the same actor model. Each branch
requires every declared scope and permission. The endpoint's guard registry must
contain the exact permission declarations, including those in later branches.

<!-- compiled-source: tests/fixtures/consumer/authenticating/any_of.go#editorial-alternatives -->
```go
func EditorialProfile(endpoint ProfileDeclaration, binding foundryhttp.GuardBinding[models.User], writeScopes, approveScopes auth.AccessScopes[models.User], write, approve auth.Permission[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AnyOf(
		foundryhttp.AllOf(foundryhttp.Scopes(writeScopes), foundryhttp.Permissions(write)),
		foundryhttp.AllOf(foundryhttp.Scopes(approveScopes), foundryhttp.Permissions(approve)),
	))
}
```

This admits either a write-scoped credential whose actor can write or an
approve-scoped credential whose actor can approve. A write scope combined with
only approve permission fails. Within a branch, scope checks precede permission
callbacks, and all route requirements precede actor middleware, input decoding
and resource lookup. Resource and tenant policies still run after route
admission.

Branches run in declaration order. A scope mismatch or normal permission denial
tries the next branch. Any observed authority error stops admission immediately.
The first complete success stops evaluation; later callbacks do not run. If all
branches deny, the response is the existing generic forbidden response. Permission
decisions and hooks are not cached across branches. Guard hydration remains once
per request.

A permission-only branch deliberately has no credential-scope restriction: it is valid
on reads of a token guard and on any route of a session guard, and registration refuses it
on a state-changing route of a token guard. A scope-only branch deliberately requires
no actor permission. Neither skips authentication or downstream resource policy.
An explicit `Scopes(empty)` or `Permissions()` is invalid, never an omitted check.

`AllOf` accepts the sealed `RequirementOption[M]` subset returned by `Scopes` and
`Permissions`; it cannot contain middleware or another `AnyOf`. `AnyOf` cannot
attach to optional authentication. Empty branches, repeated attachments, duplicate
permissions or alternatives, and zero alternatives fail declaration validation.
A single branch is valid. There are at most `http.MaxGuardAlternatives` (32)
branches, 128 total scope references and 256 total permission references, counting
repeated references in different branches.

`AnyOf` is a complete access rule: it is the only rule of the route, never
combined with another `AnyOf`, `AllOf` or `Scopes` beside it. Put a shared requirement
in each branch where it applies. A rule of one `AllOf` keeps AND semantics. Input slices and inspection metadata are owned snapshots;
`AuthenticationInfo.AnyOf` preserves the branch pairing in the manifest and clients.
See [contract alternatives](client-contracts.md#recipe-guard-contracts).

A typed denial is a normal negative decision only when it is a concrete
`*auth.Denial`, optionally wrapped by transparent single-cause context such as
`fmt.Errorf("context: %w", auth.NewDenial(...))`. Joined errors, classified wrappers,
custom-`As` projections and incomplete inspection remain terminal errors. In
particular, joining a denial with a storage failure must not enable fallback.
The auth scope retains callback ownership during bounded error inspection.

## Declare required access scopes

See [credential access scopes](access-scopes.md#recipe-access-scopes) for declarations and [HTTP scope requirements](access-scopes.md#recipe-http-scopes) for application.

<a id="recipe-password-login"></a>
## Construct password login

For a model with a generated table, `ormauth` supplies the provider and the four
mechanical password callbacks, so the application states only eligibility and the
factor policy:

<!-- compiled-source: tests/fixtures/consumer/passwords/orm_login.go#orm-password-login -->
```go
func NewORMLogin(db *database.DB, hasher *password.Hasher, requiresMFA func(context.Context, Account) (bool, error)) (*Login, error) {
	provider := ormauth.Provider("password.accounts", db, AccountRecords.Table, func(_ context.Context, account Account) (bool, error) {
		return account.Enabled, nil
	})
	binding := ormauth.PasswordModel(db, AccountRecords.Table, AccountRecords.Email, AccountRecords.Digest)
	binding.RequiresMFA = requiresMFA
	return auth.NewPasswordLogin(provider, hasher, binding, auth.DefaultConfig())
}
```

`ormauth.Provider(name, db, table, eligible)` finds by primary key.
`ormauth.PasswordModel(db, table, login, hash)` takes a queryable login column of
that table and its required `password.Hash` column; a column of another model, a
non-hash column as `hash` and a login value of another type do not compile. It
behaves as follows:

- Provider lookup and `Lookup` read `db.Primary()`, never a replica, within the
  table query's ordinary soft-delete and global-scope visibility.
- `Lock` selects the row `FOR UPDATE` by primary key in the issuance transaction.
- `Rehash` compares the old hash in the updating statement. Only a missing row
  becomes an omitted result; every other error, including any error of a write
  that committed or may have committed, is returned unchanged.
- `RequiresMFA` stays nil, so `auth.NewPasswordLogin` refuses the binding until
  the application decides.

Normalize the login value before `Authenticate`; it is compared as the column's
stored type. Replace one field for a special case, such as a `Lock` that also
checks a tenant. The model's `FoundryIdentity` must name the same table and key.
A nil database is refused where the provider or the password model is validated,
and so by `auth.NewPasswordLogin`, never with a panic.

A route that returns a token refuses a request without HTTPS by itself. Add
`foundryhttp.Use(foundryhttp.CredentialRequests())` with `foundryhttp.ConfigureRoute` to
every other `POST` route that accepts a password, such as one that changes or resets it.
Without it, such a route can accept a password over plain HTTP.

### Write the callbacks yourself

Share the stored-model provider with token and session authentication. Write the
callbacks by hand for a login that is not one column of one table, or for a
nullable hash column. The
[password fixture](../../tests/fixtures/consumer/passwords/login.go) supplies typed lookup,
locked verification and compare-and-swap rehashing. Hash provisioning passwords
before opening persistence transactions; see [password hashing](password-hashing.md).

The password recipe accepts the application's generated `AccountTable` binding as
`records`. Its `Account` declaration and password fields are shown in the
[password-hashing guide](password-hashing.md).

<!-- compiled-source: tests/fixtures/consumer/passwords/login.go#password-login -->
```go
func passwordLogin(records AccountTable, db interface {
	database.Executor
	database.Transactor
}, provider auth.Provider[Account, model.ID[Account]], hasher *password.Hasher, requiresMFA func(context.Context, Account) (bool, error)) (*auth.PasswordLogin[Account, model.ID[Account], string], error) {
	return auth.NewPasswordLogin(provider, hasher, auth.PasswordModel[Account, string]{
		Lock: func(ctx context.Context, tx *database.Tx, account Account) (value.Optional[Account], error) {
			return orm.FirstLocked(ctx, tx, orm.Lock(records.Query().Where(orm.Eq(records.Key(), account.ID))))
		},
		Lookup: func(ctx context.Context, email string) (value.Optional[Account], error) {
			return orm.First(ctx, db, records.Query().Where(orm.Eq(records.Email, email)))
		},
		Hash: func(account Account) password.Hash { return account.Digest },
		Rehash: func(ctx context.Context, account Account, old, next password.Hash) (value.Optional[Account], error) {
			updated, err := orm.Update(ctx, db, records.Query().Where(orm.Eq(records.Digest, old)), records.Key(), account.ID, orm.Set(records.Digest, next))
			if errors.Is(err, database.NotFound) {
				return value.Optional[Account]{}, nil
			}
			if err != nil {
				return value.Optional[Account]{}, err
			}
			return value.Set(updated), nil
		},
		RequiresMFA: requiresMFA,
	}, auth.DefaultConfig())
}
```

## Share credential protection stores

See [configured Redis stores](redis.md#recipe-credential-stores) and [password lockout](login-lockout.md#recipe-password-lockout).

## Automatic authenticated attribution

Typed required and optional HTTP adapters attach the successful guard's verified
stored identity and name to shared `attribution.Origin` before input decoding.
Request ID, trusted client IP and user agent remain unchanged. An anonymous
optional request stays anonymous. Invalid, disabled or pending credentials do not
reach a handler or receive authenticated provenance.

`Guard.Origin(ctx)` captures the same metadata from an explicit auth scope.
`Guard.WithAttribution(ctx)` derives a context carrying it. Both reuse the cached
guard result: no additional provider lookup, read getter or Actor hydration runs.
The identity comes from the verified result, not from later mutations to a returned
model. An inherited system/model origin cannot replace the selected guard.

Inputs: `ctx context.Context`, `api auth.Guard[models.User]`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/scope_recipes.go#attributed-operation -->
```go
ctx, err := api.WithAttribution(ctx) // CLI/worker scope already explicitly verified.
if err != nil {
	return ctx, attribution.Origin{}, err
}
// Existing audit.RecordFor and Topic.Enqueue read this attribution.
origin, err := api.Origin(ctx)
if err != nil {
	return ctx, attribution.Origin{}, err
}
```

[A matching consumer example](../../tests/fixtures/consumer/authenticating/attribution.go)
keeps model ownership on the guard and returns immutable origin metadata. Serialize
only the origin when carrying provenance across jobs/events; create a fresh
execution context and independently select/verify authority for that later work.
Neither a restored origin nor `context.WithoutCancel` revives a closed auth scope.
Credential secrets and the concrete model are absent from the origin.

Auditing and the existing transactional event outbox can capture this context;
ordinary in-process callbacks do not gain crash durability. [MFA observers](mfa.md) can map typed security notices to application events and enqueue them through the mutation transaction. The [consumer example](../../tests/fixtures/consumer/multifactor/security.go) uses the shared event outbox.

## Authentication test helpers

Import `testkit/auth` as `authtest`. `authtest.Scope(t, registry, credentials...)`
creates an ordinary production scope and closes it through test cleanup.
`authtest.Require(t, scope, guard)` asserts authentication and returns the concrete
model. Both retain real verifier, eligibility and policy behavior; no model is
injected directly into the auth cache.

Inputs: `t testing.TB`, `registry *auth.Registry`, `api auth.Guard[models.User]`, `issued session.Issued[models.User, model.ID[models.User]]`, `order models.Order`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/test_scope_recipes.go#test-credential-scope -->
```go
scope := authtest.Scope(t, registry,
	auth.Credential{Name: api.Source(), Secret: issued.Secret()},
)
user := authtest.Require(t, scope, api)
// Check resource policy independently; authentication is not authorization.
if err := ReadOrder.Authorize(scope.Context(), api, order); err != nil {
	t.Fatal(err)
}
```

Use the declared strategy's actual credential source name. For expected rejection
or anonymous tests, call `api.Require(scope.Context())` or `api.Optional(...)`
directly and inspect the error. Empty scope inputs represent absent credentials.
Integration tests should issue real session/token credentials; a focused provider
or policy test can explicitly declare a test strategy. The helpers do not skip
MFA, manufacture password proofs or grant permissions. Test cleanup closes the
scope even when later assertions fail. The
[consumer example](../../tests/fixtures/consumer/authenticating/accounts_test.go)
uses the helpers alongside its existing guard and permission declarations. The tests exercise the production authentication path.

## Signed endpoints and bound resources

The application owns the path type:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composed_routes.go#order-path -->
```go
// OrderPath carries the application order key parsed from the route.
type OrderPath struct{ Order model.ID[models.Order] }
```

Inputs: `endpoint foundryhttp.Endpoint[OrderPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.NoContent]`, `binding foundryhttp.GuardBinding[models.User]`, `signer foundryhttp.URLSigner`, `orders modelbinding.Resolver[OrderPath, models.Order]`.

Configure scopes, permissions and ordinary endpoint options, then call `SignedAuthenticated`. Pass the endpoint and resource resolver explicitly:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composition_recipes.go#signed-bound-order -->
```go
secured := foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Permissions(ViewAccount)))
signed := foundryhttp.SignedAuthenticated(secured, signer)
transport := foundryhttp.ForSignedAuthenticatedBinding(signed)
bound := modelbinding.BindAuthenticated(transport, orders)
registration := bound.Handle(func(ctx context.Context, user models.User,
	in modelbinding.Input[OrderPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.Order],
) (foundryhttp.NoContent, error) {
	return foundryhttp.NoContent{}, ReadOrder.Authorize(ctx, binding.Guard(), in.Model)
})
```

`SignedAuthenticatedEndpoint[P,Q,B,S,R]` keeps the handler subject separate from
the DTOs. `modelbinding.BindAuthenticated` accepts ordinary or signed typed auth
transports, retaining a separate type for the bound resource. With optional
authentication, `S` is `value.Optional[User]`; the handler cannot silently require
a User instead. The [independent consumer](../../tests/fixtures/consumer/authenticating/composed_routes.go)
uses actual handwritten User/Order models, their typed IDs and the existing policy.

Admission order is guard, token scope ceiling, authenticated attribution, required
permissions, URL signature (when present), decoded/validated input, then one bound
resource lookup. The handler still authorizes access to that resource. A valid
signature does not authenticate a user or grant ownership of an order. The signed
adapter reuses existing origin, route-purpose, expiry and key-rotation rules.
`PublicURLs` remains required; signed transport fields stay separate from domain
query DTOs. Signed URLs do not sign request bodies and are replayable until expiry.

Route inspection preserves signed/auth metadata and declared DTOs. Neither the
authenticated model nor the bound resource automatically becomes a public response.
Failed admission prevents path decoding and resource lookup. Failed or missing
resources never produce partially populated models for a handler.

## Authenticated native handlers

Inputs: `route foundryhttp.Route[OrderPath]`, `binding foundryhttp.GuardBinding[models.User]`, `handle func(stdhttp.ResponseWriter, *stdhttp.Request, models.User, OrderPath)`.

For native `net/http` integration, bind authentication to the typed route itself:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composition_recipes.go#authenticated-raw-route -->
```go
secured := foundryhttp.RouteAuthenticated(route, binding, foundryhttp.AllOf(foundryhttp.Permissions(ViewAccount)))
registration := foundryhttp.HandleAuthenticatedRaw(secured, func(w stdhttp.ResponseWriter,
	r *stdhttp.Request, user models.User, path OrderPath,
) {
	handle(w, r, user, path)
})
```

The constructor is `http.RouteAuthenticated`; `http.AuthenticatedRoute` is the type it
returns. Calling the type name as the constructor is refused with this message, which
names no replacement, so write `RouteAuthenticated`:

```text
cannot use generic type http.AuthenticatedRoute without instantiation
```

`http.RouteOptionallyAuthenticated` supplies `value.Optional[User]` and requires a Public
route declaration. Required authentication requires Guarded. Unbound guarded
routes remain rejected. Native adapters reuse the same credential, scope,
permission, attribution and cleanup implementation as DTO endpoints.

Call `http.SignAuthenticatedRoute(secured, signer)` to combine native handlers with signed links.
`SignedAuthenticatedRouteURL(route, ctx, origin, path, expires)` uses the existing
signer. Native handlers retain their response writer capabilities, URL, RequestURI,
headers and body; signing query parameters remain visible in the native request.
Raw payloads do not acquire an inferred client schema. Model ownership and typed
path parameters remain compiler checked.

The Foundry HTTP server establishes request ID/IP/user-agent metadata before the
router; a standalone Router's host owns that outer request boundary. Regardless
of inherited identity metadata, an absent optional guard clears model/system/guard
attribution and preserves only request metadata. This never turns metadata into
authentication.

## Middleware after authentication

Middleware added with `Use` runs before authentication. Use
`ActorMiddleware[User](middleware...)` on `Authenticated`, `OptionallyAuthenticated` and
their native route forms (`RouteAuthenticated`, `RouteOptionallyAuthenticated`) for middleware that needs the actor. It runs after the
guard, access scopes and permissions, inside the request's auth scope, and reads
the concrete model with `guard.Require(r.Context())` (or `Optional`) from the
scope cache, without another provider lookup.

The application owns its tenant identifier and request metadata helper:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composition_recipes.go#tenant-request-metadata -->
```go
// TenantID identifies the tenant selected by application authorization.
type TenantID string

type tenantContextKey struct{}

// WithTenant attaches the selected tenant to this request.
func WithTenant(ctx context.Context, tenant TenantID) context.Context {
	return context.WithValue(ctx, tenantContextKey{}, tenant)
}
```

Inputs: `endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.NoContent]`, `binding foundryhttp.GuardBinding[models.User]`, `store *ratelimit.Store`, `tenantOf func(context.Context, models.User) (TenantID, error)`.

Declare the tenant middleware and install it with the rate limiter as actor middleware:

<!-- compiled-source: tests/fixtures/consumer/authenticating/composition_recipes.go#actor-middleware-order -->
```go
tenant := foundryhttp.DefineMiddleware("app.tenant", func(next stdhttp.Handler) (stdhttp.Handler, error) {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		user, err := binding.Guard().Require(r.Context())
		if err != nil {
			foundryhttp.WriteError(w, r, err)
			return
		}
		tenantID, err := tenantOf(r.Context(), user)
		if err != nil {
			foundryhttp.WriteError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithTenant(r.Context(), tenantID)))
	}), nil
})
limiter, err := ratelimit.Define("api.users", foundryhttp.ActorKeys(), ratelimit.PerMinute(120)).Bind(store)
if err != nil {
	return ProfileEndpoint{}, err
}
secured := foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Permissions(ViewAccount)),
	foundryhttp.ActorMiddleware[models.User](foundryhttp.RateLimitByActor(limiter, binding.Guard()), tenant))
```

`RateLimitByActor` keys a quota by a digest of the authenticated model identity,
so users behind one address do not share a budget. On optional routes, anonymous
requests fall back to the client IP (IPv4 per address, IPv6 per /64;
`RateLimitByActorWith` changes the grouping). Installed with `Use`,
before authentication, it fails the request instead of silently limiting by IP.
`WithTenant` above is application code, not a framework service.
The injected `tenantOf` callback resolves the tenant from the authenticated user.

## The current credential

Handlers read the verified credential through its store binding, without a second
lookup: `sessions.Current(ctx)` / `tokens.Current(ctx)` return its `Info` (ID,
expiry, device metadata and, for tokens, effective scopes). The same bindings
offer `RevokeCurrent` (API logout), `RevokeOthers` ("log out other devices") and
`CurrentProof`, which keeps the request's scope grants when minting a new token.
Credential adapters implement this with `auth.CredentialSlot`,
`auth.AttachCredential` and `auth.CurrentCredential`; attached metadata is never
a claim or authority. See [sessions](sessions.md#the-current-session) and
[tokens](tokens.md#the-current-token).

## Lifecycle events

`auth.Observer` receives an `auth.Event` after a transition finished (after
commit for persisted changes):

| Kind | Reported by |
| --- | --- |
| `EventLogin` | `sessions`/`tokens` `.WithObserver`: full issuance and MFA completion |
| `EventLogout` | `Logout`, `LogoutRefresh`, `RevokeCurrent` |
| `EventOtherDevicesLoggedOut` | `RevokeOthers` (`Event.Count` holds the revoked total) |
| `EventFailed` | `PasswordLogin.WithObserver`; `Subject` only when an account matched |
| `EventLockout` | `PasswordLogin.WithObserver` when a failure starts a lock |
| `EventPasswordReset` | `passwordreset.Reset.WithObserver` |
| `EventVerified` | `emailverification.Verification.WithObserver` |
| `EventImpersonationStarted`, `EventImpersonationStopped` | `session.Impersonation.WithObserver`; `Impersonator` holds the original actor |

Events carry the provider name; the guard name when a session binding, token
binding or impersonation reports them (`EventFailed`, `EventLockout`,
`EventPasswordReset` and `EventVerified` leave `Guard` empty); the affected
stored identity when known (for `Logout` it is the owner of the revoked
credential, who need not be the caller, and it and `Impersonator` are omitted
when the store does not read that credential as live, such as an expired one);
the original actor in `Impersonator` for impersonation events and for events a
session binding emits from an impersonation session (such as `EventLogout`); and
the trusted request metadata.
They never carry a password, secret, hash, submitted login key or model
snapshot. Observers run in process and cannot veto or undo the change; panics are
contained. Beside an error, `Logout`, `LogoutRefresh`, `RevokeCurrent` and
`RevokeOthers` return their removal report only when the error confirms the
commit, and report the event under the same conditions as without an error (when
an observer is configured; `RevokeOthers` beside an error also requires a count
above zero). `Reset.Complete` and `Verification.Complete` likewise report their
event, and return the model, beside an error that confirms the commit. Events
are not durable delivery: publish an application event through
the [transactional outbox](outbox.md) from the owning domain transaction when
processing must survive a crash.

## Social login

`auth/oauth` supports Google and GitHub sign-in through the authorization-code
flow with PKCE and state. Google uses an OpenID Connect ID token verified with a
nonce. GitHub loads the user profile with the provider access token. The
application maps the typed profile to its own user before issuing a session or token.
See [social login](social-login.md).

## Security events and operations

See [authentication operations](auth-operations.md) for typed MFA observations,
transactional outbox composition, bounded pruning and account retirement.

## Cookie response caching

Cookie-authenticated routes, including optional/anonymous responses and early
authentication or origin failures, default to `Cache-Control: no-store`. The
shared authentication adapter and browser-session middleware apply the same
policy before downstream handling. Raw and typed handlers receive this default.
Explicit downstream cache headers remain an application-owned override; never
make personalized cookie responses publicly cacheable. Bearer-only routes keep
their existing response policy.

## Ticket-authenticated routes

Use `http.TicketAuthenticated` for a guarded GET that a browser opens without an
Authorization header. Bind the same guard and `auth.TicketRedeemer` source.
`token.Tokens` implements the redeemer. The endpoint accepts exactly one nonempty
`ticket` query parameter, bounded by `auth.MaxCredentialBytes`. Its query DTO must
not declare `ticket`.

<!-- compiled-source: tests/fixtures/consumer/reporting/ticket_route.go#ticket-authentication -->
```go
func ticketAuthentication(endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.Download], binding foundryhttp.GuardBinding[Operator], tokens *token.Tokens[Operator, model.ID[Operator]]) foundryhttp.TicketEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, Operator, foundryhttp.Download] {
	return foundryhttp.TicketAuthenticated(endpoint, binding, tokens, binding.AnyActor())
}
```

`AnyActor()` is the rule here because the ticket redeems only what an already authorized
request issued; the policy of the data the route serves still runs on every download.

Issue a ticket inside an authenticated token scope, then deliver its URL through
a protected, no-store response. `TicketEndpoint.URL` is the explicit disclosure
boundary; ordinary formatting of `secret.String` never reveals the ticket.

<!-- compiled-source: tests/fixtures/consumer/reporting/ticket_route.go#authentication-example-3 -->
```go
func ticketURL(ctx context.Context, endpoint foundryhttp.TicketEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, Operator, foundryhttp.Download], ticket secret.String) (string, error) {
	return endpoint.URL(ctx, foundryhttp.NoPath{}, foundryhttp.NoQuery{}, ticket)
}
```

The route reads only its ticket. Authorization headers and cookies do not
participate, and browser-session and CSRF wrappers are not applied. Redemption
opens a fresh guard scope that rechecks the token family and subject eligibility.
Ordinary scope requirements, permissions, actor middleware, attribution and
request authorization still run. The scope stays open until the response,
including a streamed download, finishes. Typed decoding consumes the ticket
without giving the secret to the handler.

Missing, malformed, expired, unknown, replayed, revoked and wrong-guard tickets
return 401 without a `WWW-Authenticate` challenge. Scope and permission denials
return 403. An undecided redemption, including an error or panic, returns 503.
HEAD on a matched ticket route returns 405 with `Allow: GET` and leaves the ticket
unconsumed. Ticket-route responses enforce `Cache-Control: no-store` and
`Referrer-Policy: no-referrer`, including download writers and failures.
Routing responses receive this protection only when the request carries a `ticket`
query parameter and its path resolves to a registered ticket route when evaluated
as GET after the mux's canonicalization. Encoded parameter names count too. For
these requests, routing errors (including 405 and OPTIONS errors) enforce the
same headers. A path-cleaning or trailing-slash redirect becomes the router's
ordinary 404 without a `Location` header or an echoed query. These routing
failures leave the ticket unconsumed; use the canonical URL to redeem it.
Non-ticket routes and unknown paths keep their ordinary routing behavior and
headers, even when a domain query parameter is named `ticket`.

Use HTTPS. Redact `ticket` from proxy, ingress, analytics and access logs; the
framework cannot sanitize upstream logs or browser history. Do not place access
or refresh tokens in URLs. Tickets authenticate a token family; they do not bind
a route, tenant, resource, filter or format. Authorize current resource access on
every request and keep issuance protected and rate-limited. Do not cache or share
ticket URLs. A consumed ticket cannot resume a download with Range or If-Range;
issue a fresh ticket for each retry or range request, including after a failure.

The manifest describes these routes as guarded with credential kind `ticket`.
OpenAPI uses a query API key named `ticket`; generated domain query DTOs omit it.
For browser downloads, open the issued URL instead of rebuilding the query.
