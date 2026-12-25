# Typed credential access scopes

In the examples, `models` is the application's model package. Its models and
stored references come from the application's declarations and `foundry generate`.

Access scopes place a typed ceiling on a credential and compose with current-model policies. See [tokens](tokens.md) for persistence and refresh rotation.

<a id="agent-entry"></a>
## Agent entry

- [Declare typed scope sets](#recipe-access-scopes)
- [Require scopes on HTTP endpoints](#recipe-http-scopes)
- [Declare a permission and its scope once](#recipe-capabilities)
- [Classify scopes and test write routes](#recipe-scope-effects)
- [Bind an HTTP guard](authentication.md#recipe-bind-guard)

<a id="recipe-access-scopes"></a>
## Declare scopes and immutable sets

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `http` as `foundryhttp`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/access_scopes.go#declare-scopes -->
```go
var OrderReadScope = auth.DefineAccessScope[models.User]("orders.read")

func OrderReadScopes() (auth.AccessScopes[models.User], error) {
	return auth.NewAccessScopes(OrderReadScope)
}
```

Names start with a lowercase ASCII letter or digit. The remaining characters
may also include dots, underscores and hyphens. Names are at most 128 bytes.
Wildcards are rejected. A set contains at most `auth.MaxAccessScopes` (128)
unique declarations. Duplicate/invalid declarations return ordinary errors.
A scope name has one meaning: `auth.NewAccessScopes` refuses a repeated name,
and removing duplicates by name before calling it hides two declarations that
share one stored name.
Construction sorts and snapshots names. `Names()` returns a copy; `Contains` and
`ContainsAll` retain the model type. `AccessScopes[User]` cannot be substituted
for `AccessScopes[Admin]`. Its zero value grants nothing.

The [independent consumer](../../tests/fixtures/consumer/authenticating/access_scopes.go)
compiles these APIs against generated ORM declarations. A static semantic name is the
persistence/contract identifier; a scope does not register a permission or policy.

## Verify a credential, then enforce its grant

The application owns `models.User` and `models.Order` and any generated tables or identities used below.

Inputs: `user models.User`, `grants auth.AccessScopes[models.User]`.

An authoritative strategy constructs a scoped proof only after verifying its
credential and restoring the persisted grant:

<!-- compiled-source: tests/fixtures/consumer/authenticating/access_scopes.go#verified-scoped-user -->
```go
return auth.NewScopedProof(user.FoundryReference(), auth.Authenticated, grants)
```

This constructor does not verify a submitted model ID or scope list. Never turn
unverified request values into an authentication proof. `Proof.AccessScopes()`
returns the immutable grant and a boolean distinguishing a scoped proof from an
ordinary `NewProof`. An empty scoped proof still grants nothing. Neither an empty
scoped proof nor an ordinary unscoped proof satisfies a nonempty requirement.

Inputs: `ctx context.Context`, `api auth.Guard[models.User]`, `readOrder auth.Policy[models.User, models.Order]`, `required auth.AccessScopes[models.User]`, `order models.Order`.

In an existing authentication request scope:

<!-- compiled-source: tests/fixtures/consumer/authenticating/access_scopes.go#read-scoped-order -->
```go
user, err := api.RequireScopes(ctx, required)
if err != nil {
	return models.User{}, err
}
// Then authorize the concrete resource with its current model policy.
if err := readOrder.Authorize(ctx, api, order); err != nil {
	return models.User{}, err
}
```

`RequireScopes` returns the concrete model and checks every required scope. Empty
requirements are configuration errors; missing grants return `auth.Forbidden`.
Absent/invalid credentials remain unauthenticated, and pending MFA remains
restricted. The check shares `Require`, `Optional` and policies' request cache:
one strategy result and one model lookup per guard, including concurrent checks.
A fresh request resolves the current model again. A retained closed request context
cannot reuse the grant.

`Guard.AllowsScopes(ctx, required)` uses the same scope check, returning `(false,
nil)` only for missing or insufficient grants after successful authentication.
Empty requirements and authentication or authority failures return errors. This
structured result supports [alternative guards](authentication.md#recipe-any-of-guards)
without interpreting a callback's `Forbidden` error as a scope mismatch.

Scope names do not become model permissions. A credential with `orders.read` still
needs the policy to authorize the selected order and account's current state.
Ordinary `Guard.Require` authenticates only; use an explicit scope requirement on
operations intended to enforce token capabilities.

<a id="recipe-http-scopes"></a>
## Require scopes at the HTTP boundary

`ProfileEndpoint` names the authenticated profile endpoint type that the next block configures:

<!-- compiled-source: tests/fixtures/consumer/authenticating/accounts.go#profile-endpoint-type -->
```go
type ProfileEndpoint = foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.User, foundryhttp.NoContent]
```

`ScopedProfile` binds the profile declaration to its guard and requires the scopes in `required`:

<!-- compiled-source: tests/fixtures/consumer/authenticating/access_scopes.go#configure-scopes -->
```go
func ScopedProfile(endpoint ProfileDeclaration, binding foundryhttp.GuardBinding[models.User], required auth.AccessScopes[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Scopes(required)))
}
```

`securedProfile` requires scopes and a permission together; both must pass:

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#configure-bound-scopes -->
```go
func securedProfile(endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.NoContent], binding foundryhttp.GuardBinding[models.User], scopes auth.AccessScopes[models.User], viewAccount auth.Permission[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Scopes(scopes), foundryhttp.Permissions(viewAccount)))
}
```

The scope check runs before request decoding and supplies the same concrete model
to the ordinary authenticated handler. `Scopes` sits inside `AllOf`, takes a
nonempty immutable set and may appear once there; a repeated one returns a
validation error rather than replacing an earlier requirement. `http.Authenticated`
requires the rule, so a route that needs only scopes writes
`http.AllOf(http.Scopes(read))`; a POST, PUT, PATCH or DELETE route of a token guard names a scope even when it
also names a permission, because a token's scopes are its ceiling and a permission belongs to the actor;
[the authentication guide](authentication.md#recipe-access-rule)
shows the open case and what the compiler says when the rule is missing.
A private realtime channel (`websocket.Private`, `websocket.OwnedRooms` or `notifications.DefineRealtime`) of a token guard names its scope with `.WithAccessScopes(...)` for the same reason, and its handshake ticket route names the same scope ([WebSocket channels](websocket.md#recipe-authorize-rooms)).
The endpoint's inspection metadata
includes `Authentication.RequiredScopes`; returned metadata is a detached copy.
Client-contract export includes these requirements in the route metadata.

Optional anonymous endpoints do not accept `Scopes`. A session guard's credentials
carry no scopes, so registration refuses `http.Scopes(...)` on its routes: name
`http.Permissions(...)` or use `binding.AnyActor()`. Likewise, session issuance rejects a scoped
proof so it cannot discard credential restrictions while converting the proof to an unscoped browser session.
The trusted password/MFA login flow issues its own verified session proof.

<a id="recipe-capabilities"></a>
## Declare a permission and its scope once

`auth.NewCapability(permission, effect)` pairs a permission with the access scope
of the same name. `http.Holds` requires both:

<!-- compiled-source: tests/fixtures/consumer/authenticating/capabilities.go#capability -->
```go
var ManageAccount = auth.NewCapability(auth.DefinePermission("account.manage", func(_ context.Context, user models.User) (bool, error) {
	return user.Status == models.StatusActive, nil
}), auth.ScopeWrites)

// ManagedProfile requires the account.manage scope and permission.
func ManagedProfile(endpoint ProfileDeclaration, binding foundryhttp.GuardBinding[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Holds(ManageAccount)))
}
```

`Holds` expands to exactly `Scopes` of that scope and `Permissions` of that
permission: the same names, client metadata, check order and refusals. Name several
capabilities in one `Holds` when a route needs all of them. A datatable takes its
capabilities in [`datatable.Restrict`](datatable.md#recipe-restricted-table) instead,
which also asks for them again when the export file is generated. Register
`capability.Permission()` like any permission, and add `capability.Scope()` to the
scopes the guard issues. A capability of another model does not compile.

Use `Holds` when a rule needs permissions and the scopes of the same names; use
`Scopes` or `Permissions` when a rule needs only one of them. `Holds` uses the
`Scopes` and the `Permissions` slot of its `AllOf`, so a second `Holds`, or a mix
with either option in that `AllOf`, is a duplicate declaration error. Like
`Scopes`, it is refused on a session guard.

<a id="recipe-scope-effects"></a>
## Classify scopes and test write routes

A scope's effect says what a route naming it may do: `auth.ScopeReads`,
`auth.ScopeExports` or `auth.ScopeWrites`. Declare it with
`scope.WithEffect(auth.ScopeReads)`, or through `NewCapability`. It is metadata
for tests and review: nothing on the wire, in stored grants or in authorization
changes. Sets identify a scope by name, and `NewAccessScopes` refuses one name
declared with two different effects.

One application test then keeps a read-only token from changing state.
`testkit/application` (imported here as `appstest`) reads the routes of the built
application:

<!-- compiled-source: tests/fixtures/consumer/authenticating/write_scope_recipes.go#assert-write-scopes -->
```go
func AssertAccountWriteScopes(t testing.TB, app *application.App, guard auth.GuardName, scopes auth.AccessScopes[models.User]) {
	t.Helper()
	appstest.AssertWriteScopes(t, app,
		[]appstest.ScopeSet{appstest.GuardScopes(guard, scopes)},
		appstest.SigningOut("accounts.logout", "ends only the caller's session"),
		appstest.ReadOverPost("accounts.realtime-ticket", "mints a short-lived ticket and changes no data"),
	)
}
```

Every guarded route whose method is not GET or HEAD, and every `AnyOf`
alternative of it, must name a write scope. A table query or export names a scope
and no write scope. Every scope those routes name and every scope of the supplied sets
must have an effect. The exceptions are typed and each needs a reason:

| Exception | For |
| --- | --- |
| `ReadOverPost(route, reason)` | a method that changes no application data; names only read scopes |
| `SigningOut(route, reason)` | a logout, with no scope or permission |
| `TableWithoutCapability(table, reason)` | a table whose routes name no scope |
| `SessionGuard(guard, reason)` | a guard whose sessions carry no scopes |

An exception that matches nothing fails the test. Routes with optional
authentication are not checked. Disabled features register no routes, so build
the application with its guarded routes enabled.

## Delivery boundary

The [token runtime and PostgreSQL adapter](tokens.md) retain refresh digests
to detect reuse and commit family revocation. Current policies cannot
expand a credential's immutable scope ceiling.

A token binding applies its current declared ceiling to stored grants with
`AccessScopes.Intersect`: removing a scope from the declaration withdraws it from
existing tokens at verification, listing and refresh, without making them unusable.
To mint a token from an authenticated request, use `tokens.CurrentProof(ctx)`: it
retains the presented credential's grants, so the new token can only narrow them.
`auth.NewProof` remains an unrestricted trusted-adapter boundary.
