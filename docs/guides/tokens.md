# Typed personal and renewable tokens

In the examples, `models` is the application's model package. Its models and
stored references come from the application's declarations and `foundry generate`.

PostgreSQL-backed hashed personal and renewable tokens retain model-owned IDs, bounded lifetimes and immutable scope ceilings. Refresh rotation detects reuse and invalidates the family.

<a id="agent-entry"></a>
## Agent entry

- [Configure a token store](#recipe-token-store)
- [Issue from verified proof](#recipe-issue-token)
- [Deliver native tokens](#recipe-token-delivery)
- [Deliver browser refresh cookies](#recipe-browser-refresh)
- [Refresh and detect reuse](#recipe-refresh-token)
- [Set guard lifetimes](#recipe-token-lifetimes)
- [Issue WebSocket tickets](#recipe-token-tickets)
- [Bind an HTTP guard](authentication.md#recipe-bind-guard)

<a id="recipe-token-store"></a>
## Framework-owned persistence

`auth/token` binds one stored model/provider/guard and its declared scope ceiling.
`auth/token/postgres` borrows an existing database pool. Apply its `Migrations()`
explicitly in the same schema as its `Config.Schema`; construction does not connect
or migrate. Register the binding's `Guard()` once alongside other auth declarations.
The [consumer example](../../tests/fixtures/consumer/authenticating/tokens.go)
shows independent use.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `clock`, `database`, `datatable`, `http` as `foundryhttp`, `model`, `schedule`, `secret`, `auth/token`, `auth/token/postgres` as `tokenpg`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/tokens.go#user-token-types -->
```go
type UserTokens = token.Tokens[models.User, model.ID[models.User]]
type IssuedUserToken = token.Issued[models.User, model.ID[models.User]]
```

The application owns `models.User` and `Operator` and any generated tables or identities used below.

<!-- compiled-source: tests/fixtures/consumer/authenticating/tokens.go#token-store -->
```go
// APITokens borrows the consumer's existing pool and stored-model provider.
// Apply tokenpg.Migrations() explicitly before running token operations.
func APITokens(db *database.DB, provider auth.Provider[models.User, model.ID[models.User]], persistence tokenpg.Config, config token.Config, declared auth.AccessScopes[models.User]) (*UserTokens, error) {
	backend, err := tokenpg.New(db, persistence)
	if err != nil {
		return nil, err
	}
	store, err := token.NewStore(backend, config)
	if err != nil {
		return nil, err
	}
	return token.New(store, "users.tokens", provider, "users.bearer", declared)
}
```

ORM model declarations own subject locks, token families and retained token
generations. Request authentication, activity recording, listing, capacity
enforcement, revocation of many families, the consumed-refresh set, handshake
tickets and pruning use explicit schema-qualified SQL: bearer verification is one
joined read with no transaction or row lock, so parallel requests never serialize
on the subject. Subject rows, family and generation inserts, family updates and
single-family revocation use the typed ORM under the subject lock. Subject keys
use the same identity serialization as sessions. Sessions and tokens have distinct
tables and digest types. Migration `000002_token_device_refresh_history`
adds nullable device columns with `NOT VALID` checks (metadata-only, no scan under
an exclusive lock) and the consumed-refresh table; `000003_validate_token_state`
validates the checks in its own transaction without blocking reads or writes.

<a id="recipe-issue-token"></a>
## Issue only after trusted verification

`StartVerifiedToken` issues a token for a trusted `proof`; `name` labels the credential, `renewable` asks for a refresh token and `granted` lists the scopes it carries:

<!-- compiled-source: tests/fixtures/consumer/authenticating/tokens.go#issue-token -->
```go
func StartVerifiedToken(ctx context.Context, tokens *UserTokens, proof auth.Proof[models.User, model.ID[models.User]], name string, renewable bool, granted auth.AccessScopes[models.User]) (IssuedUserToken, error) {
	return tokens.Issue(ctx, proof, token.IssueOptions[models.User]{Name: name, Scopes: granted, Refresh: renewable})
}
```

Proofs retain both model and stored key types. `NewProof` is a trusted adapter
boundary, not password verification. A submitted ID must never become a proof.
Issued scopes must fit the binding's declaration and, for scoped input proofs, the
input grant. An undeclared or expanded scope fails before persistence. Current
model eligibility and policies remain authoritative at each new auth scope.

Without `Refresh`, issuance creates a fixed-expiry personal token. Fully
authenticated issuance with `Refresh` creates a renewable pair. Pending MFA can
only issue a short, fixed-expiry challenge with no scopes or refresh capability.
Ordinary authenticated handlers reject it.

`MaxPerSubject` (default 32) caps a subject's live personal/renewable families per
guard. `Limit` selects `auth.RejectNew` (the token default), which fails issuance
with `auth.CredentialLimit` (HTTP 409 `conflict`), or `auth.EvictOldest`, which
revokes the oldest families so the new one fits. Challenge tokens never count
toward that cap: they have their own `MaxPendingPerSubject` (default 8), and a new
challenge at that cap replaces the oldest one whatever `Limit` says. Expired
families never count.

Set `auth.EvictOldest` for a portal with password sign-in. With `RejectNew` an account
cannot sign in while 32 sign-ins are live, although the password is right.
`EvictOldest` ends the sign-in that was created first, also when it is still in use.
Keep `RejectNew` when the same guard issues personal tokens, because it would end
those too.

The shared credential gate reports confirmed database lock-timeout, deadlock and
serialization rollbacks as `fault.Conflict`. Pool admission exhaustion retains
`fault.Overloaded`; deadline failures retain `fault.Timeout`. Database codes,
SQLSTATE and transaction outcomes remain available through `errors.Is` and
`errors.As`. These classifications do not authorize automatic replay. Committed
or unknown outcomes take precedence and require reconciliation; issuance never
returns partial credentials on failure. The gate keeps private causes out of
formatted errors.

Issuance records display-only device metadata (`Info().Device()`): the trusted
client IP and the user agent, truncated to 512 bytes on a rune boundary, from the
request attribution. Refresh keeps the family's device. Device data never
authenticates or authorizes.

`Config.Prefix` (empty by default; lowercase letters, digits and underscores, at
most 16 bytes) is prepended to new access, refresh and ticket secrets, for example
`acme_pat_`, so secret scanners can recognize leaked tokens. Only the random part
is hashed: tokens issued before a prefix was configured keep working, and changing
the prefix never invalidates existing tokens.

`Issued.Info()` exposes immutable metadata. `AccessSecret()` and optional
`RefreshSecret()` are explicit sensitive transport boundaries. Routine formatting
and JSON never disclose either raw secret. Do not put credentials in URLs. HTTP
delivery uses the framework descriptor below; applications should not mass-serialize
stored models or credential records into response DTOs.

<a id="recipe-token-delivery"></a>
## Typed HTTP delivery

The refresh helper keeps the typed request boundary explicit:

<!-- compiled-source: tests/fixtures/consumer/authenticating/token_routes.go#refresh-from-body -->
```go
func RefreshFromBody(ctx context.Context, tokens *UserTokens, request foundryhttp.RefreshTokenRequest) (IssuedUserToken, error) {
	return tokens.Refresh(ctx, request.RefreshToken.Secret())
}
```

`TokenRoutes` serves login, refresh and a guarded profile route from one token guard. `verify` is the application's trusted credential verifier (a submitted identity is never proof), `scopes` are the access scopes the login issues and the profile route requires, and `clock` lets the token response report `expires_in`:

<!-- compiled-source: tests/fixtures/consumer/authenticating/token_routes.go#native-token-delivery -->
```go
func TokenRoutes(tokens *UserTokens, clock clock.Clock, verify func(context.Context) (auth.Proof[models.User, model.ID[models.User]], error), scopes auth.AccessScopes[models.User]) (*foundryhttp.Router, error) {
	guard := tokens.Guard()
	registry, err := auth.NewRegistry(auth.DefaultConfig(), guard.Registration())
	if err != nil {
		return nil, err
	}
	transport, err := foundryhttp.NewAuthentication(registry, foundryhttp.BearerCredential(guard.Source()))
	if err != nil {
		return nil, err
	}
	binding, err := foundryhttp.BindGuard(transport, guard)
	if err != nil {
		return nil, err
	}
	route := func(id foundryhttp.RouteID, method foundryhttp.Method, path string, access foundryhttp.Access) foundryhttp.Route[foundryhttp.NoPath] {
		return foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: id, Method: method, Access: access}, foundryhttp.StaticPath(path))
	}
	response := foundryhttp.TokenResponse[models.User, model.ID[models.User]](200, clock)

	loginRoute := route("api.login", foundryhttp.POST, "/login", foundryhttp.Public)

	login := foundryhttp.DefineEndpoint(loginRoute,
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), response).Handle(func(ctx context.Context, _ foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (IssuedUserToken, error) {
		proof, err := verify(ctx)
		if err != nil {
			return IssuedUserToken{}, err
		}
		return StartVerifiedToken(ctx, tokens, proof, "API client", true, scopes)
	})

	refreshRoute := route("api.refresh", foundryhttp.POST, "/refresh", foundryhttp.Public)

	refresh := foundryhttp.DefineEndpoint(refreshRoute,
		foundryhttp.EmptyQuery(), foundryhttp.RefreshTokenBody(), response).Handle(func(ctx context.Context, input foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.RefreshTokenRequest]) (IssuedUserToken, error) {
		return RefreshFromBody(ctx, tokens, input.Body)
	})
	profileEndpointRoute := route("api.profile", foundryhttp.GET, "/profile", foundryhttp.Guarded)
	profileEndpoint := foundryhttp.DefineEndpoint(
		profileEndpointRoute,
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204))

	guardProfile := foundryhttp.Authenticated(profileEndpoint, binding, foundryhttp.AllOf(foundryhttp.Scopes(scopes)))

	profile := guardProfile.Handle(func(ctx context.Context, user models.User, _ foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.NoContent, error) {
		// user is the concrete model; code that has only ctx gets it again from guard.Require(ctx).
		return foundryhttp.NoContent{}, nil
	})

	return foundryhttp.NewRouter(login, refresh, profile)
}
```

The [independent consumer](../../tests/fixtures/consumer/authenticating/token_routes.go)
shows login, refresh, scoped bearer authentication and concrete handler models.
Handlers return
`token.Issued[User, ID]`; a different model or key cannot satisfy the response type.
Foundry performs explicit JSON disclosure of an issuance only through
`TokenResponse` and the browser `TokenCookieResponse`, preserving ordinary redacted
serialization of both issuance and incoming refresh credentials.

The success shape is:

```json
{
  "tokens": {
    "access_token": "<opaque credential>",
    "refresh_token": "<opaque credential>",
    "expires_in": 900,
    "token_type": "Bearer"
  },
  "mfa_required": false
}
```

Personal and MFA-pending credentials omit `refresh_token`. Pending credentials set
`mfa_required: true` and still cannot satisfy ordinary authenticated handlers.
`expires_in` contains remaining whole seconds at preparation, rounded down; a
subsecond remainder yields zero. The backend expiry is authoritative. The injected
HTTP and backend clocks must agree. Future-issued, missing or expired values fail
before a success body is committed. Storage commit and HTTP delivery remain separate.

This descriptor requires POST and HTTPS. Behind TLS termination, configure the
existing `TrustedProxy` middleware with explicit peer networks and origin headers;
untrusted forwarding headers never satisfy HTTPS. Responses reaching this boundary,
including its failures, use `Cache-Control: no-store` and `Pragma: no-cache`.
The normal bounded JSON/handler/error pipeline owns parsing, cancellation and writes.
No alternative response writer or framework-managed public login route is introduced.

`RefreshTokenBody` accepts a JSON `refresh_token`, rejecting unknown, duplicate,
missing, null or malformed values. Its typed value redacts formatting and JSON;
`.Secret()` supplies `Tokens.Refresh` without application string conversion. Use
`EmptyQuery` so query-string credentials are rejected. Bearer authentication uses
`Authorization` only and never falls back to a URL token. This is native token
transport; browser sessions use their separate cookie/CSRF adapter.

<a id="recipe-browser-refresh"></a>
### Browser refresh cookies

A browser SPA keeps the access token in memory and must never let JavaScript read
the refresh token. The same guard serves it with a cookie transport:

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#refresh-cookie -->
```go
var UserRefreshCookie = foundryhttp.DefineRefreshCookie("__Host-refresh-user", foundryhttp.CSRFConfig{})
```

`browserTokenDelivery` serves the same token guard to a browser with a refresh cookie:

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_tokens.go#browser-token-delivery -->
```go
func browserTokenDelivery(tokens *UserTokens, clock clock.Clock, verify func(context.Context) (auth.Proof[models.User, model.ID[models.User]], error), cookie foundryhttp.RefreshCookie, name string, scopes auth.AccessScopes[models.User]) (foundryhttp.RouteRegistration, foundryhttp.RouteRegistration) {
	route := func(id string) foundryhttp.Route[foundryhttp.NoPath] {
		return foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: foundryhttp.RouteID(name + "." + id), Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/"+name+"/"+id))
	}
	response := foundryhttp.TokenCookieResponse[models.User, model.ID[models.User]](cookie, 200, clock)

	loginRoute := route("login")

	login := foundryhttp.DefineEndpoint(loginRoute, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), response).Handle(func(ctx context.Context, _ foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (IssuedUserToken, error) {
		proof, err := verify(ctx)
		if err != nil {
			return IssuedUserToken{}, err
		}
		return StartVerifiedToken(ctx, tokens, proof, "Browser", true, scopes)
	})
	// The handler is the same as for the JSON refresh body.
	refreshRoute := route("refresh")

	refresh := foundryhttp.DefineEndpoint(refreshRoute, foundryhttp.EmptyQuery(), foundryhttp.RefreshTokenCookie(cookie), response).Handle(func(ctx context.Context, input foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.RefreshTokenRequest]) (IssuedUserToken, error) {
		return RefreshFromBody(ctx, tokens, input.Body)
	})

	return login, refresh
}
```

`TokenCookieResponse` writes `{"tokens": {"access_token", "expires_in",
"token_type"}, "mfa_required"}` with no `refresh_token`, and sets a renewable
token's refresh secret in the cookie, again on every rotation. The cookie is
`__Host-` (host-only, `Path=/`), `Secure`, `HttpOnly` and `SameSite=Strict`; its
`Max-Age` is the family's refresh-idle deadline in whole seconds, never past the
absolute deadline. Personal and MFA-pending credentials set no cookie.
`RefreshTokenCookie` reads the refresh secret only from the cookie: a body is
rejected, `EmptyQuery` rejects query strings, and a missing or malformed cookie is
unauthenticated. Its response must set (`TokenCookieResponse`) or clear
(`ClearRefreshCookie`) the same cookie; validation rejects any other pairing, so
the rotated secret never reaches JSON and a consumed cookie is never left behind.

`RefreshTokenCookieLogout` is the browser logout. The refresh cookie itself
authenticates it, so the route needs no bearer guard and an expired access token
does not prevent it. A missing, repeated or malformed cookie arrives as an absent
`RefreshToken`, and the handler revokes only a present one:

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_tokens.go#browser-token-logout -->
```go
func browserTokenLogout(tokens *UserTokens, cookie foundryhttp.RefreshCookie, name string) foundryhttp.RouteRegistration {
	logoutRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: foundryhttp.RouteID(name + ".logout"), Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/"+name+"/logout"))

	logout := foundryhttp.DefineEndpoint(logoutRoute, foundryhttp.EmptyQuery(), foundryhttp.RefreshTokenCookieLogout(cookie),
		foundryhttp.ClearRefreshCookie(cookie, foundryhttp.EmptyResponse(204))).Handle(func(ctx context.Context, input foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.RefreshCookieLogoutRequest]) (foundryhttp.NoContent, error) {
		if refresh, ok := input.Body.RefreshToken.Get(); ok {
			if _, err := tokens.LogoutRefresh(ctx, refresh.Secret()); err != nil {
				return foundryhttp.NoContent{}, err
			}
		}
		return foundryhttp.NoContent{}, nil
	})

	return logout
}
```

`LogoutRefresh` revokes the family of a current, previous or consumed refresh
secret, including an expired family, under the subject lock, and reports
`auth.EventLogout`. An unknown secret revokes nothing, so logging out twice, or
after the family expired, still answers 204 and clears the cookie. Validation
requires `ClearRefreshCookie` as its response.

Every endpoint that sets, reads or clears the cookie requires POST, TLS (or
`TrustedProxy`) and `no-store`, and checks the cookie's `CSRFConfig` origin
protection (Origin or Fetch-Metadata, failing closed) before anything else,
which also prevents login CSRF. The cookie is cleared with its exact name and
attributes:

- by a refresh endpoint's 401: a missing, malformed, expired, revoked or replayed
  refresh credential;
- by a logout endpoint on success, including a cookie logout without a usable
  cookie, and on a 401 its handler returns, such as `LogoutRefresh` rejecting a
  malformed secret or `RevokeCurrent` finding no current family.

It is kept on a 403 (including a failed origin check), a body or query rejection,
and a transient failure, so the client can retry the logout. A bearer-guarded
logout (`ClearRefreshCookie` with `RevokeCurrent` behind authentication) whose
access token is rejected also keeps it: that 401 comes from the authentication
middleware, which runs before the endpoint's cookie handling, and nothing is
revoked. Browsers should use the cookie logout, which needs no live access token.
Application middleware such as rate limits still applies.

Both transports issue ordinary families of the same guard, so revocation,
`RevokeAll` and disabled subjects behave identically. Name one cookie per guard
when portals share an origin. There is no refresh-reuse window: concurrent
refreshes still revoke the family, so serialize refreshes across tabs. Contracts
export the cookie as the refresh operation's credential (no request body, an
OpenAPI cookie security scheme) and document `Set-Cookie` on success and on a
401. A cookie logout's `refresh_cookie` is `optional`, and its OpenAPI security
also accepts a request without the cookie; generated clients send it with their default `same-origin` credentials, or
`include` for a deliberately configured cross-origin deployment.

Generated internal DTO declarations are the runtime and manifest source of truth.
Response metadata describes the wire payload, not the private fields of Issued.
The request type aliases expose the same descriptor without a copied schema.

<a id="recipe-refresh-token"></a>
## Refresh and reuse

`RefreshVerifiedToken` exchanges the raw refresh secret `raw` for a new issued pair:

<!-- compiled-source: tests/fixtures/consumer/authenticating/tokens.go#refresh-token -->
```go
func RefreshVerifiedToken(ctx context.Context, tokens *UserTokens, raw secret.String) (IssuedUserToken, error) {
	return tokens.Refresh(ctx, raw)
}
```

Each successful refresh retains the family's ID, original absolute deadline and
grant. It consumes the old generation and creates both new hashes atomically.
The previous access token keeps authenticating until its own access expiry or
`AccessGrace` after the refresh, whichever comes first (default 30 seconds; zero
disables it; at most the renewable access lifetime), so requests already in flight
with it do not fail. With a positive grace, the optional
`token.GraceBackend` capability, which the PostgreSQL backend provides, makes
`LookupWithin` accept a live current access token and also its immediate
predecessor within the grace window and before its own expiry. The guard uses
ordinary `Lookup` when the backend lacks the capability or the grace is zero;
only a custom backend author needs to know the interface. Older access tokens
stop authenticating. Only the current and
previous generations are kept as rows; older refresh digests move to a compact
consumed set in the same transaction. Replaying any consumed refresh token revokes
the entire family, including its current successor. That revocation commits
before the public refresh call reports unauthenticated.

Refresh rotates credential storage; it does not itself hydrate the subject model.
Every ordinary guard authorization still resolves current provider eligibility, so
a disabled/deleted subject cannot use a refreshed credential to authenticate.

Clients must serialize refresh. Concurrent requests have at most one success, and
reuse detection then invalidates that successor. The access grace does not apply
to refresh tokens, and the framework retries nothing by itself. A failed or uncertain
commit never returns partial credentials. The client may present the same refresh token
again: an unused one refreshes, and a consumed one is refused, so the client must
authenticate again. The generated browser client asks again at the next call that needs
a token. A refresh whose commit completed is returned even when the operation deadline passes
immediately afterwards, because the old refresh token is already consumed.
Database commit and network delivery are separate, so a lost response can leave a
credential that was never delivered.

History is bounded by a persisted rotation limit (default/hard maximum 4,096). A
refresh at the limit removes the family, and the client must authenticate again.
Revocation, and pruning of an expired family, remove all retained generations and
consumed digests. The rotation/reuse behavior
follows the principle in [RFC 9700](https://www.rfc-editor.org/rfc/rfc9700.html#section-4.14.2);
these personal tokens are not a complete OAuth authorization server.

<a id="recipe-token-lifetimes"></a>
## Lifetimes and maintenance

Defaults: personal tokens 30 days; renewable access 15 minutes, refresh idle seven
days, absolute family lifetime 30 days; pending MFA five minutes. Configuration
requires bounded microsecond-precision durations. Existing families preserve their
issued policy when configuration changes. The binding's current scope ceiling
always applies: removing a scope from the declaration withdraws it from existing
tokens (verification, `List` and `Refresh` report the intersection) without
making them unusable. The stored grant is never widened.

The store's lifetimes are a ceiling shared by every guard bound to it. One guard
can shorten its own, for example admins on the same store as users:

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#token-lifetime -->
```go
func ShortLivedTokens(store *token.Store, provider auth.Provider[models.User, model.ID[models.User]], scopes auth.AccessScopes[models.User]) (*UserTokens, error) {
	return token.New(store, "users.short", provider, "users.short.bearer", scopes,
		token.WithLifetimes(token.Lifetimes{Renewable: token.Lifetime{
			Access: 5 * time.Minute, RefreshIdle: 12 * time.Hour, Absolute: 24 * time.Hour,
		}}))
}
```

`application.NewTokenGuard` accepts the same options for the configured store. A
zero `Lifetime` keeps the store's for that mode. Each duration must be at most the
store's and valid for its mode, and the renewable access lifetime must still
cover `AccessGrace`; construction fails otherwise. A family keeps the lifetime it
was issued with across refreshes, and a browser refresh cookie's `Max-Age`
follows it.

Guard lookup is read-only. `Touch(ctx, accessSecret)` explicitly records activity
without extending access, refresh-idle or absolute expiry. Only a successful
refresh renews idle expiry, always capped by the original absolute deadline.
Instances sharing persistence require synchronized clocks; tests inject one clock.

`List(ctx, orm.IdentityOf(models.Users.Table, models.Users.Key()).ReferenceOf(user))`
returns typed metadata for current live families,
including families whose access token expired while refresh remains live, in one
statement without taking the subject lock. Authorize inspection of another subject
with an ordinary model policy. `RevokeID` requires both its model-owned family ID
and the matching subject; `RevokeAll` serializes with issuance and deletes in one
statement. `Revoke` removes a family by the access secret of either retained
generation, including a previous generation outside `AccessGrace`.
`Logout` does the same and reports `auth.EventLogout`, naming the family's owner,
who need not be the caller, with no `Subject` when the presented access secret is
not live (expired, or a previous one outside `AccessGrace`). `LogoutRefresh`
revokes by a refresh secret instead, for the
[browser cookie logout](#browser-refresh-cookies). A completed revocation is
reported even when the operation deadline passes right afterwards. Beside an
error, a count or `true` is returned only when that error confirms the commit,
for example a failed after-commit step; check the error and the result.

## The current token

On an authenticated route, `api.Current(ctx)` returns the `Info` of the token that
authenticated the request, including its effective scopes, without a second
lookup. Compare `ID()` values to mark "this device" in `List` results.
`RevokeCurrent(ctx)` revokes it (API logout), and `RevokeOthers(ctx)` revokes every
other family of the subject in this guard under the subject lock ("log out other
devices"). `CurrentProof(ctx)` returns a proof that retains the request's scope
grants, so a token minted from it can only narrow them, unlike `auth.NewProof`.

`api.WithObserver(observer)` returns a binding sharing the same guard that reports
`auth.EventLogin` after full issuance or MFA completion, `auth.EventLogout` and
`auth.EventOtherDevicesLoggedOut` (with `auth.Event.Count`). Observers run after the backend
returned, in process, and cannot undo the change; see
[authentication events](authentication.md#lifecycle-events).

<a id="recipe-token-tickets"></a>
## WebSocket handshake tickets

A browser that holds a bearer token cannot send it on a WebSocket. On a request
already authenticated by this binding's guard, `api.IssueTicket(ctx)` mints a
single-use ticket for the token family that authenticated it:

<!-- compiled-source: tests/fixtures/consumer/authenticating/guide_routes.go#token-ticket -->
```go
func TicketRoute(tokens *UserTokens, binding foundryhttp.GuardBinding[models.User]) (foundryhttp.RouteRegistration, error) {
	scopes, err := auth.NewAccessScopes(auth.DefineAccessScope[models.User]("realtime.connect"))
	if err != nil {
		return foundryhttp.RouteRegistration{}, err
	}
	realtimeTicketRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "realtime.ticket", Method: foundryhttp.POST, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/realtime/ticket"))
	endpoint := foundryhttp.DefineEndpoint(
		realtimeTicketRoute,
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.TicketResponse[models.User, model.ID[models.User]](200, clock.System{}),
	)

	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Scopes(scopes))).Handle(func(ctx context.Context, _ models.User, _ foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (token.Ticket[models.User, model.ID[models.User]], error) {
		return tokens.IssueTicket(ctx)
	}), nil
}
```

A token guard names a scope on every state-changing route and ends the caller's own
session with `binding.AnyActorSigningOut()`. The application POST names the `realtime.connect` scope with `AllOf(Scopes(scopes))`,
so a token with an unrelated scope cannot issue a ticket. `TicketResponse` uses the same credential boundary as `TokenResponse` (POST, TLS
or `TrustedProxy`, `no-store`, not delivered when the request has ended by the time it is encoded) and writes
`{"ticket": "...", "expires_in": 29}`, where `expires_in` is the remaining whole
seconds, rounded down. Only the ticket's hash is stored, in
`foundry_token_tickets` (migration `000004_create_tickets`). A ticket expires
after `Config.TicketLifetime` (default 30 seconds, from one second to five
minutes; zero disables tickets), the first redemption consumes it, and deleting its family
(revocation, refresh-token replay, expiry pruning) deletes it. Each family keeps
at most `MaxTicketsPerFamily` (default 8) unexpired tickets; issuing past the cap
drops the oldest. While tickets are enabled, `Prune` also removes expired tickets.

The WebSocket hub and HTTP ticket routes share `auth.TicketRedeemer`, implemented
by `token.Tokens` through `RedeemTicket` and `TicketSource` (see
[handshake tickets](websocket.md#handshake-tickets-for-bearer-token-browsers)). A
redeemed ticket becomes a bound credential that every later auth scope re-checks
against the live family, so revocation still ends the connection while ordinary
refreshes do not. Rate-limit the issuance route like other credential endpoints.

`ValidateTickets()` checks that a token binding supports enabled tickets without
issuing one. `datatable.TokenTickets(tokens)` uses this check during registration.
For ordinary GET downloads, use [ticket-authenticated routes](authentication.md#ticket-authenticated-routes).
Deliver only the single-use ticket through `TicketEndpoint.URL`, never an access
or refresh token. The response must be no-store and the URL must stay out of logs.

<!-- compiled-source: tests/fixtures/consumer/reporting/table_routes.go#tokens-example-1 -->
```go
func OperatorTokenTickets(tokens *token.Tokens[Operator, model.ID[Operator]]) datatable.Tickets[Operator] {
	return datatable.TokenTickets(tokens)
}
```

## Pruning

`Prune` removes at most `limit` expired families per call (up to 1,024), with their
generations and consumed digests, in one set-based statement. Candidates come from
the family absolute-expiry and generation expiry indexes and consider only current
generations, so an expired historical refresh record cannot starve cleanup or
prune a live successor. The expiry predicate is rechecked on each locked family;
families locked by a concurrent refresh or revocation are skipped. Small subject
lock rows remain after family deletion to avoid races with new issuance.

Inputs: `calendar schedule.Calendar`, `api *UserTokens`.

`PruneExpired(ctx, batch, maxBatches)` prunes in batches until a short batch or
`maxBatches`, honoring cancellation, and reports the removed families. Call it
from a scheduler handler:

<!-- compiled-source: tests/fixtures/consumer/authenticating/pruning_recipes.go#prune-tokens-hourly -->
```go
return calendar.Hourly("auth.tokens.prune", func(ctx context.Context, _ schedule.Invocation) error {
	_, err := api.PruneExpired(ctx, token.MaxPruneFamilies, 16)
	return err
})
```

Configured applications can instead return `application.PruneTokens(guard)`, with
the `application.TokenGuard` from `NewTokenGuard`, in
`FeatureDeclarations.Pruning` to let the [housekeeping schedule](production-operations.md#housekeeping-schedule) prune each guard.

## Credential changes and checked issuance

The [credential-change integration](credential-changes.md) uses `Revocation()` to contribute this guard to a typed group; `RevokeAllIn`
joins a caller-owned model transaction without committing. Checked password proofs
lock and revalidate their current model before issuance in the same transaction.

## MFA completion

`CompleteMFA` takes a
model-bound verifier from `Factors.Verifier`; it consumes a live pending credential
and factor in the same transaction that creates the authenticated replacement.
The original guard/provider and current model eligibility remain authoritative.
See [MFA completion and HTTP delivery](mfa.md#complete-a-pending-login) for the
actual API, failure behavior and transport composition.
