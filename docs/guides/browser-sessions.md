# Browser sessions and CSRF

`http.BrowserSessions[M,K]` connects a [persistent model session](sessions.md) to
ordinary typed HTTP endpoints. It owns cookie parsing, CSRF policy, credential
changes and cookie publication. Handlers keep returning their declared DTOs.
[Password verification](password-hashing.md) and [MFA challenge flows](mfa.md) compose with these session credentials through their declared login and completion adapters.

## Assemble once

The application owns `models.User` and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `http` as `foundryhttp`, `model`, `auth/session`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_recipes.go#browser-session-type -->
```go
type UserBrowserSessions = foundryhttp.BrowserSessions[models.User, model.ID[models.User]]
```

Inputs: `sessions *session.Sessions[models.User, model.ID[models.User]]`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_recipes.go#browser-session-transport -->
```go
registry, err := auth.NewRegistry(auth.DefaultConfig(), sessions.Guard().Registration())
if err != nil {
	return nil, err
}
return foundryhttp.NewBrowserSessions(registry, sessions, foundryhttp.DefaultBrowserSessionConfig())
```

`sessions` is the existing `*session.Sessions[User, model.ID[User]]` (or the model's
natural-key type). The [compiling consumer](../../tests/fixtures/consumer/authenticating/browser.go)
shows login, profile, rotation and logout with public framework imports only.

Defaults use `__Host-foundry_session`, host-only scope at `/`, Secure, HttpOnly and
SameSite=Lax. Secure sessions reject insecure requests. Run `TrustedProxy` first
when a trusted edge supplies the public HTTPS scheme; arbitrary forwarding headers
never make a request secure. For explicit local HTTP development, use a cookie name
without a secure prefix and set `Options.Secure=false`. Cookie policy is immutable
after construction. Custom paths/domains must satisfy the chosen cookie prefix.

The HTTP clock must agree with the persistence adapter's clock. Both default to the
system clock; deterministic tests inject the same `testkit.Clock`. Server session
policy owns expiry. Browser configuration cannot override MaxAge or Expires.

## Typed handlers

The blocks in this section continue one scope: an `Inputs:` line names only what no earlier block in the section has introduced.

Public login/logout endpoints add `web.Middleware()` using ordinary
`http.ConfigureEndpoint(endpoint, http.Use(web.Middleware()))`. Guarded endpoints use
`http.Authenticated(endpoint, binding, rule)` with `binding` from
`http.BindGuard(web.Authentication(), web.Guard())`, where `rule` is `binding.AnyActor()` on every method (a session carries no scope grants,
so a scope rule can never admit it and `binding.AnyActorSigningOut()` is refused), or an
`http.AllOf` or `http.AnyOf` rule that names permissions only; that
transport automatically establishes browser-session policy before authentication.
A scope-level browser middleware and its matching authenticated routes safely reuse
one request binding. A different browser adapter cannot reuse that binding.

Inputs: `web *UserBrowserSessions`, `verify func(context.Context) (auth.Proof[models.User, model.ID[models.User]], error)`.

Inside a public typed login handler, after trusted credential verification, the verifier must authenticate the submitted credentials or consume an application-owned browser-bound handoff. Credential issuance happens in this typed POST handler:

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_recipes.go#typed-browser-login -->
```go
route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "browser.login", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/login"))
endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204))
registration := foundryhttp.ConfigureEndpoint(endpoint, foundryhttp.Use(web.Middleware())).Handle(func(ctx context.Context, _ foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.NoContent, error) {
	proof, err := verify(ctx)
	if err != nil {
		return foundryhttp.NoContent{}, err
	}
	_, err = web.Login(ctx, proof, session.IssueOptions{Remember: true})
	return foundryhttp.NoContent{}, err
})
```

Inputs: `ctx context.Context`, `verifiedProof auth.Proof[models.User, model.ID[models.User]]`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_recipes.go#remember-browser-login -->
```go
info, err := web.Login(ctx, verifiedProof, session.IssueOptions{Remember: true})
if err != nil {
	return session.Info[models.User, model.ID[models.User]]{}, err
}
// Build the response DTO from allowed presentation values.
```

`verifiedProof` must match the concrete model and stored key type. Calling
`auth.NewProof` on a submitted ID is not credential verification. The consumer's
verifier callback is an acceptance fixture, not a production password login flow.

Other handlers use:

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_recipes.go#rotate-and-logout-browser -->
```go
func rotateBrowser(ctx context.Context, web *UserBrowserSessions) (session.Info[models.User, model.ID[models.User]], error) {
	return web.Rotate(ctx)
}

func logoutBrowser(ctx context.Context, web *UserBrowserSessions) error {
	return web.Logout(ctx)
}
```

These are alternative operations, not a sequence in one handler. Only one
credential-changing attempt is allowed per request. Use an unsafe method such as
POST. GET/HEAD/OPTIONS cannot log in, rotate or log out. Operations require an
ordinary typed JSON or empty response; raw/download/stream handlers cannot publish
a login through these helpers. Configure normal transport middleware to preserve
the typed endpoint's ownership of its response.

`Login` issues a fresh credential and then revokes the supplied previous cookie
before staging its replacement. Issuance counts against the active-session limit:
with the default `auth.EvictOldest` policy the subject's oldest session is revoked
when the cap is reached, and with `auth.RejectNew` the login fails with
`auth.CredentialLimit` (HTTP 409). Pending-MFA sessions have their own cap. `Rotate` invalidates the old
secret while preserving the session identity and absolute deadline. `Logout`
revokes the credential before staging an exact-scope cookie removal. When the
adapter uses a binding from `WithObserver`, a `Logout` that removes a session
reports `auth.EventLogout`, also on a public route, naming the session's owner,
with no `Subject` when the session does not read as live, such as an expired one.
Missing credentials may still be logged out; malformed cookie input is rejected
earlier.

Inputs: `endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, foundryhttp.NoContent]`, `browser *UserBrowserSessions`.

Sensitive routes can require a recent password confirmation on the current
session. A confirmation route re-verifies the password with
`login.Confirm(ctx, user, password)` and then calls `sessions.ConfirmCurrent(ctx)`.
The confirmation route must be throttled, or a stolen session cookie can
brute-force the password there: configure the login with
`login.WithConfirmationLockout(throttle)`, a per-subject declaration such as
`lockout.Define("accounts.confirm", auth.ConfirmationKeys(), lockout.DefaultPolicy())`
(a locked subject gets 429 before any hashing), and add an HTTP rate limit.
Protected routes add the actor-stage middleware:

<!-- compiled-source: tests/fixtures/consumer/authenticating/browser_recipes.go#confirm-password-route -->
```go
binding, err := foundryhttp.BindGuard(browser.Authentication(), browser.Guard())
if err != nil {
	return foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, models.User, foundryhttp.NoContent]{}, err
}
route := foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Permissions(ViewAccount)),
	foundryhttp.ActorMiddleware[models.User](browser.RequirePasswordConfirmation(15*time.Minute)))
```

Without a confirmation within the window, checked against the session store's
clock, the request fails with `auth.ConfirmationRequired` (HTTP 403 `forbidden`)
before decoding. See [sessions](sessions.md#the-current-session).

Impersonation within one browser guard uses the session binding's
[impersonation](sessions.md#impersonation) and swaps the cookie:
`browser.Impersonate(ctx, support, target, duration)` stages the impersonation
session cookie without revoking the actor's session, and
`browser.StopImpersonating(ctx, support)` ends it and stages the actor's own
session again under a fresh secret, with its original expiry. When the actor's
session has ended it stages the cookie's removal instead, returns
`auth.Unauthenticated`, and the removal is sent with the handler's response,
whether the handler returns a result or an error. Only the request that consumes the live
impersonation credential can resume the actor. The actor must sign in again if
the original credential rotated, expired or was revoked. Add
`http.ActorMiddleware[User](browser.RefuseImpersonation())` to routes that change
credentials, email, MFA factors or the account, or that mint tokens; they then
reject impersonation sessions with 403 before decoding (minting through
`CurrentProof` is refused regardless). Impersonation cookies are never persistent.

A regular session uses a nonpersistent browser cookie. Remembered cookies expire
at the session's absolute server deadline. Sliding idle expiry remains enforced
on the server and never extends the browser cookie beyond that absolute deadline.
Pending-MFA sessions cannot be remembered or become fully authenticated by rotation.

## Cookie publication and failure

Only a successful handler and successfully prepared response can publish the staged
cookie. Handler errors, invalid DTO encoding, panic, Goexit, cancellation and expiry
before publication withhold it. The one exception is the cookie removal that
`StopImpersonating` stages for an ended actor session, which also accompanies a
returned handler error. Only a credential-bearing publication (a staged
login, rotation or logout cookie) is withheld once the request context ended; an
ordinary response completed after its deadline is still delivered. Session work
ends on client disconnect or forced shutdown, while the handler's own context
carries its route's deadline, so a route with `http.Timeout` can log in after the
kernel `RequestTimeout`. The native writer is preserved; no response body is
buffered by this integration. Public handlers returning auth errors use the same
HTTP 401/403/MFA contracts as guarded handlers. Explicit domain HTTP errors retain
their declared status and message even when they wrap an auth error.

A request owns all admitted credential operations until they actually return.
Retained contexts cannot mutate a completed response, including through
`context.WithoutCancel`. A response racing an unfinished credential change fails;
late results cannot publish a cookie. Browser routes default to `Cache-Control:
no-store`, and credential material does not become a DTO or route URL.

Database persistence and HTTP delivery are separate. A failed response, lost network
acknowledgement, or failed revocation after new issuance can leave a session that
was never delivered. The framework does not retry these mutations or claim atomic
cookie delivery. Such sessions remain bounded by server policy and can be expired,
pruned or explicitly revoked. A failure after old-session revocation can require
the browser to authenticate again.

## CSRF policy

Browser routes protect pre-authentication login as well as authenticated mutations.
The default uses Go's maintained
[CrossOriginProtection](https://pkg.go.dev/net/http#CrossOriginProtection), with
bounded, nonduplicate headers and a scheme-aware Origin fallback. Unsafe requests
with neither Fetch Metadata nor Origin evidence are rejected. This chooses explicit
rejection for clients that cannot provide origin evidence, rather than a cookie/header token protocol. Go's built-in protection is also discussed in
[OWASP's CSRF guidance](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html).

Same-origin browser requests work without manually handling a CSRF token. A
cross-origin or sibling-site mutation is rejected unless its exact origin appears
in `BrowserSessionConfig.CSRF.TrustedOrigins`. Null/wildcard origins do not grant
trust. When falling back to Origin, scheme, host and port must match the validated
public request origin or an explicit trusted origin. Repeated, malformed or
contradictory evidence fails before the handler. GET/HEAD/OPTIONS remain available
for safe navigation and preflight; application code must keep them free of domain
state changes.

CORS controls response sharing and does not imply CSRF trust. Configure it separately
for deliberate cross-origin clients. Native/bearer API routes should use their own
authentication transport, rather than weakening browser-session checks. Standalone
`http.CSRF(http.CSRFConfig{...})` supplies the same origin policy for other browser
routes and preserves the native writer. Responses to unsafe methods vary on
`Sec-Fetch-Site` and `Origin`; cacheable safe-method responses do not, because
their decision never depends on those fields. The check reads only those two
fields, without copying other request headers.

## Complete a pending MFA cookie

`BrowserSessions.CompleteMFA` completes a pending MFA cookie. On a public typed
challenge endpoint protected by `browser.Middleware()`, pass the model-bound
second-factor verifier and server-selected session options. It consumes the bound
pending cookie and stages a fresh authenticated cookie using the same CSRF,
request ownership and publication checks as login/rotation. See the
[MFA guide](mfa.md#http-delivery) and its consumer routes. A response failure after
database commit may leave the challenge consumed; restart login rather than
replaying completion.

## Generated portal renewal waits

The generated TypeScript [portal session](client-contracts.md#recipe-session-coordination)
serializes refresh-cookie rotation with login/logout across tabs (without Web
Locks, only within the current tab). Its `refreshTimeoutMs` (default 30 seconds)
includes time queued for the Web Lock.
Timeout or disposal cancels a queued renewal before it acquires the lock: no
refresh is sent and no uncertain transition is written. After a time-out the call that
waited rejects with a `TimeoutError`, and the next `accessToken()` starts a new
renewal. After disposal every call resolves to `null`. The in-tab fallback also removes aborted waiters.
Custom `TabLock.run(name, work, signal?)` implementations must honor cancellation
before acquisition and never run canceled work later.

Once the lock is granted and refresh starts, an abort leaves open whether the
server used the cookie. The session records an `uncertain` transition with
`renewal: true` before it sends the refresh, and keeps it when no answer arrives.
Without Web Locks it adds the mark only after the renewal ended without an answer.
The next `accessToken()`, also one of a tab that opens later, asks the server
again: an unused cookie renews, and a used one is answered with 401, which ends
the session in every tab. An `uncertain` transition without `renewal` comes from a
sign-in, a sign-out or a renewal of a client generated by v1.6.0 or earlier, and is
final until the next sign-in. Tabs that were open before a deployment keep the old client
until they are reloaded: a renewal of theirs without an answer still signs out every
tab. A custom
`SessionCoordination` must return the transition as it was written; without the
`renewal` field a renewal that got no answer signs out.

Granted work retains the lock until it exits, even when the caller's wait has
ended. `runCredentials` has no cancellation signal and keeps serializing cookie
writes until their work exits. Server refresh-family reuse protection is unchanged.
