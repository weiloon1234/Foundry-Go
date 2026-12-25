# Typed login lockout

Typed failed-attempt policies use atomic Redis or an explicit local authority. Password and MFA throttles remain separate from HTTP request-rate limits.

<a id="agent-entry"></a>
## Agent entry

- [Use the configured lockout store](#recipe-configured-lockout)
- [Bind a password login policy](#recipe-password-lockout)
- [Declare shared Redis stores](redis.md#recipe-credential-stores)

<a id="recipe-configured-lockout"></a>
## Use the configured lockout store

Set `services.lockouts.driver` to `redis` or `memory`
([keys, drivers and ownership](rate-limiting.md#recipe-configured-stores)).
`services.Lockouts()` then returns the store to bind, in place of an
application-declared store key and module.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `auth/lockout`, `keyspace`, `model`.

<!-- compiled-source: tests/fixtures/consumer/limiting/configured_stores.go#configured-member-lockout -->
```go
var MemberFactors = lockout.Define("member-factors", keyspace.TextKeys[model.ID[Member]](), lockout.DefaultPolicy())

func ConfiguredMemberLockout(services application.Services) (lockout.Throttle[model.ID[Member]], error) {
	store, err := services.Lockouts()
	if err != nil {
		return lockout.Throttle[model.ID[Member]]{}, err
	}
	return MemberFactors.Bind(store)
}
```

The memory driver protects one process only, so each replica allows its own
failures. Keep `RedisLockoutStore` for an extra store with its own namespace,
bounds or connection.

<a id="recipe-password-lockout"></a>
## Configure the account's login policy

The application owns `PasswordAccount`, the model a password login authenticates, and `Account`, the model an MFA stage verifies (they may be one model), plus any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `foundation`, `keyspace`, `auth/lockout`, `auth/mfa`, `model`, `redis`.

<!-- compiled-source: tests/fixtures/consumer/authenticating/credential_stores.go#password-lockout -->
```go
var PasswordAttempts = lockout.DefineLogin("password.accounts", keyspace.StringKeys[string](), lockout.DefaultLimits())

func ProtectPasswordLogin(resolver foundation.Resolver, protectionKey foundation.Key[*lockout.Store], login *auth.PasswordLogin[PasswordAccount, model.ID[PasswordAccount], string]) (*auth.PasswordLogin[PasswordAccount, model.ID[PasswordAccount], string], error) {
	store, err := foundation.Resolve(resolver, protectionKey)
	if err != nil {
		return nil, err
	}
	throttle, err := PasswordAttempts.Bind(store)
	if err != nil {
		return nil, err
	}
	return login.WithLockout(throttle)
}
```

`WithLockout` counts sign-ins only. An application that asks for the current password,
for example before a password change, also adds
[`WithConfirmationLockout`](password-hashing.md): otherwise an access token that is
open for a few minutes is enough to guess the password.

Resolve the store key from [configured Redis declarations](redis.md#recipe-credential-stores)
during composition. Request quotas use their separate rate-limit key.

The throttle key must match the login's concrete input key type. Use one canonical
key for lockout and model lookup, including tenant/provider identity where needed.
For case-insensitive email lookup, normalize through the same domain constructor
before both operations; do not normalize only inside a database lookup callback.
A family name scopes one provider and credential stage. Reusing a declaration
shares its state; a distinct declaration with an already-bound name is rejected.
Missing and existing accounts use the same key construction and policy.

## Client-aware limits

`PasswordLogin.WithLockout` requires a `lockout.DefineLogin` declaration and
rejects a single-key `lockout.Define` throttle with `fault.Invalid`. Keyed on the
account alone, anyone who knows an email address could keep that account locked
out forever. `lockout.Limits` therefore counts these windows per attempt:

| Window | Key | Default |
| --- | --- | --- |
| `PerClient` | account and trusted client IP | 5 failures / 15 min, lock 15 min |
| `Account` | account, any client | 50 failures / 15 min, lock 15 min |
| `Address` | client IP, any account | off; opt in with `value.Set(lockout.DefaultAddressPolicy())` (100 failures / 15 min, lock 15 min) |

An attempt is denied when any window is locked at admission or completion, with
the longest retry delay. The verifier runs once after admission. A failed
verification completes the admitted windows individually. For a successful
verification with an address ceiling, the backend checks the current address
lock and completes the pair and account windows in one operation. A locked
address leaves all three windows unchanged on that path. With an open address
ceiling, a successful verifier can clear the pair and account windows subject to
their revision checks. The address
counter and expiry remain in place.
Each enabled ceiling must be at least the per-client threshold. IPv6 clients
are grouped per /64 network, like `http.RateLimitByIP`.

The account ceiling bounds distributed guessing. Its tradeoff: an attacker who
spreads failures across many addresses can still lock one targeted account for
`LockFor`. Lower the risk with request rate limits and by keeping the ceiling well
above what one user produces.

The address ceiling is off by default because every user behind one shared
address (carrier-grade NAT, a corporate proxy or VPN) shares it: once it locks,
all of them are refused, including correct passwords. With misconfigured trusted
proxies every request appears to come from the proxy, and one ceiling would lock
out the whole site. Enable it only when client addresses are trusted and rarely
shared, and prefer `http.RateLimitByIP` for credential spraying.

The client IP is the trusted request address that the Foundry HTTP server records
in request attribution, after its [trusted proxy](http-trusted-proxy.md) rules.
Behind a proxy, configure those rules, or every attempt appears to come from the
proxy, which merges every user's pair window for an account. Attempts without
request attribution (CLI, workers) share one `unknown` client per account and skip
the address ceiling. Logical keys use distinct
prefixes and fixed-size digests under the family name, so they cannot collide.

The [consumer binding](../../tests/fixtures/consumer/passwords/lockout.go) uses the
existing password provider/query and one `WithLockout` call. Applications do not
coordinate counters, expiry, clearing or late-result checks themselves. Plain
`PasswordLogin` remains available for explicitly controlled integration paths;
consume the protected return value when enabling this feature.

## Admission and completion

Defaults permit five completed failures in a 15-minute window, then lock for 15
minutes. The window begins at its first admitted attempt. Durations are whole
milliseconds between 1 ms and 24 hours; thresholds are bounded at 10,000 failures.
Denials do not extend a lock. When a window or lock expires, the next admitted
attempt starts a fresh generation.

The backend checks both admission and completion. A callback that verified the
right password still cannot publish an authenticated result if another attempt
locked an applicable window while it was running. Completing after expiry or
reset of an admitted pair, account or single-key window returns `lockout.Expired`.
Retry the attempt after expiry. An expired address window imposes no lock, but
a failed verification that completes after that window expired also returns
`lockout.Expired`.
A success clears a window only when no other attempt completed in it after that
success was admitted. Otherwise it clears nothing, so a failure that races a
correct password remains, and so do the earlier ones.

Lockout counts completed credential failures. Operational callback errors,
cancellation, panic and Goexit grant no authority and do not count as bad
credentials. Already-admitted attempts can run concurrently. Lockout is therefore
not a hard cap on in-flight hashing: combine the existing `http.RateLimitByIP`
(or another typed request limiter) before decoding/verification, plus the shared
hasher's capacity bound. Password successes and account resets never clear those
request quotas. The consumer test covers this composition.

Inputs: `ctx context.Context`, `throttle lockout.Throttle[model.ID[Account]]`, `key model.ID[Account]`, `submittedCode mfa.TOTPCode`, `verifyFactor func(context.Context, mfa.TOTPCode) (bool, error)`.

For another credential stage, such as MFA, the public typed operation is:

<!-- compiled-source: tests/fixtures/consumer/multifactor/lockout_recipes.go#throttle-factor-check -->
```go
// Only a true result with no error may grant authority or issue credentials.
return throttle.Run(ctx, key, func(op context.Context) (bool, error) {
	return verifyFactor(op, submittedCode)
})
```

Do not issue credentials inside that callback: a final lock/expiry check remains.
A successful password producing a pending-MFA proof verifies only the password
stage. Use separate password and MFA declarations so it cannot clear MFA failures.
[MFA enrollment and factor persistence](mfa.md) and [pending-session completion](browser-sessions.md) use their own typed declarations and challenge boundaries.

## Authority, failures and resource ownership

The Redis adapter uses the existing Foundry client and one bounded metadata value
per key. Each operation validates metadata and live policy before its final atomic
write. Failure count and lock expiry change together. Redis server time owns the
window; returned retry delays are relative to the decision time. A recorded clock
moving backward, corrupt metadata or a conflicting live policy fails closed.
Deploy consistent policy across instances; allow old windows to expire before
changing their policy, or perform an authorized explicit reset under the old one.

Network failures can leave a mutation's outcome unknown. Foundry never retries
that mutation, returns an authenticated result, or switches to local state.
`lockout.Unavailable` classifies backend errors. The HTTP adapter uses its shared
503 response for these errors, 429 plus a rounded-up `Retry-After` for a confirmed
`lockout.Locked` rejection, and 401 for an expired attempt. Ordinary context
cancellation/deadlines use the shared 503 `unavailable` response. Internal details and
submitted keys do not appear in those response bodies.

`lockout/memory` is an explicitly chosen single-process adapter with a bounded
entry count and injected clock. It never evicts a live window to admit another
account. The borrowing store owns bounded callback admission: a burst queues for
at most min(`Timeout`, 5s) and then fails with `fault.Overloaded` (HTTP 503). It
waits for actual callback exit, including after cancellation. Backend lifecycle remains with the
application; construction does no I/O and starts no background work.

Redis lockout state has Redis's persistence and eviction behavior. An eviction,
flush or nonpersistent restart can lose windows; this feature is not a durable
account suspension record. Configure the authority accordingly. Window generations
prevent an in-flight result from mistaking replacement state for its original
window, but cannot recreate deleted security history. The framework never flushes
Redis as part of lockout or testing.

## Recovery and observation

`throttle.Reset(ctx, key)` is an explicit administrative or account-recovery
operation. Authorize its caller. It clears that factor's current window and
invalidates outstanding attempts, without changing other provider/stage/request
quotas. For a `DefineLogin` throttle it clears the account ceiling and the pair
window of the current request's client; other clients' pair windows expire on
their own. Ordinary successful login uses the revision check instead of blind
clearing. `passwordreset.WithLockout(reset, throttle, key)` performs this reset
after each password reset whose commit is confirmed, also one that returns an
error (see [account recovery](account-recovery.md)).

`WithLockedObserver(func(context.Context, lockout.Notice[Key]) error)` attaches a
typed domain-event or notification callback to the confirmed transition that starts
a lock. `Notice.Key()` exposes the concrete key deliberately; routine formatting
and JSON omit it. Repeated denials do not emit repeated notices; a client-aware
attempt emits at most one notice even when several windows lock together. Observer failures
cannot undo committed lockout and remain causes of its rejection. Delivery is
in-process: a lost Redis response or process crash can lose the observation. It
does not claim outbox durability or exactly-once external notifications.
