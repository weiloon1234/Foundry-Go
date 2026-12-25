# Typed rate limiting

Foundry owns atomic, fixed-window admission; applications declare the resource key
and quota. The same typed limiter works in HTTP, CLI and domain services. Redis is
the shared authority; `ratelimit/memory` is an explicit local authority for tests or
single-process use. Neither becomes a fallback for the other.

## Declare and bind

`Member` is the application's model, with an `ID` of type `model.ID[Member]`.

The application owns `Member` and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `http` as `foundryhttp`, `keyspace`, `model`, `ratelimit`. Standard-library aliases: `net/http` as `stdhttp`.

The [independent consumer](../../tests/fixtures/consumer/limiting/members.go)
contains compiling examples. A declaration retains its exact key type:

<!-- compiled-source: tests/fixtures/consumer/limiting/members.go#member-limit-declaration -->
```go
var MemberRequests = ratelimit.Define("member-requests", keyspace.TextKeys[model.ID[Member]](), ratelimit.PerMinute(60))
```

Inputs: `ctx context.Context`, `client ratelimit.Backend`, `namespace keyspace.Namespace`, `member Member`, `handleBusy func(time.Duration) error`.

<!-- compiled-source: tests/fixtures/consumer/limiting/guide_recipes.go#take-member-quota -->
```go
store, err := ratelimit.NewStore(client, ratelimit.DefaultConfig(namespace))
if err != nil {
	return err
}
limiter, err := MemberRequests.Bind(store)
if err != nil {
	return err
}
decision, err := limiter.Take(ctx, member.ID, 5)
if err != nil {
	return err
}
if !decision.Allowed {
	// RetryAfter is relative to the authority's decision time.
	return handleBusy(decision.RetryAfter)
}
```

Here `client` is the application's existing `*redis.Client`, `namespace` is a
`keyspace.Namespace`, and `Member`/`handleBusy` belong to the application. `Allow`
is the one-unit convenience operation. A different model's ID does not compile.
`TakeWith` resolves a concrete key inside the same bounded operation as its codec
and backend call; the HTTP adapter uses it to own key extraction safely.

Reuse one declaration value within a store. Rebinding a copy is valid; a different
declaration with the same name is rejected even when its Go key type matches.
`Limit()` returns a value copy, so changing it cannot modify a bound policy.

`Limit{Requests: ..., Window: ...}` permits positive uint32 capacities and windows
from 1 millisecond through 24 hours, in whole milliseconds. `PerSecond`, `PerMinute`
and `PerHour` construct ordinary limits. Cost must be positive and no greater than
capacity; an impossible cost is an input error rather than an endless denial.

## Admission and policy changes

Each key's fixed windows start at a deterministic per-key phase,
`key.WindowOffset(window)`, derived from its address hash: windows begin at
`offset + n*window` rather than at Unix-epoch multiples, so the buckets of many
keys do not all reset (and invite a synchronized burst) at the same instant. Every
authority sharing a key computes the same phase. A five-unit quota admits a cost
of three, rejects another three without consuming anything, then admits a cost of
two. Denials consume nothing; they change a bucket only by persisting a policy
conversion (below). Arithmetic is bounded and
checked before addition; maximum uint32 capacity cannot wrap into fresh quota.

`Decision` contains `Allowed`, `Limit`, `Remaining`, `ResetAfter`, and `RetryAfter`.
`RetryAfter` is zero for admitted work; for denied work it equals `ResetAfter`.
Durations describe the authority's decision time and are not computed from the
client clock. Network latency can make them conservatively stale. An admission or
inspection error returns a zero decision, including a response received after
cancellation.

Fixed windows can admit bursts around a boundary; this is not a sliding window or
a concurrency limit. Admission consumes capacity before the protected work runs.
There is no refund when that work later fails, and no automatic retry.

All clients using the same application/environment, declaration name and encoded
resource share one bucket. A request whose capacity or window differs from a live
bucket converts that bucket to the requested policy immediately: usage already
admitted in the current window still counts (capped at the new capacity) and a new
window starts on the new policy's phase. A denied request persists the
conversion when the new window ends later than the live bucket, so carried usage
is never released early: tightening 10 per minute to 10 per hour after ten
requests keeps the key limited for the rest of the hour instead of reopening when
the old minute ends. A denial that would end sooner leaves the live bucket (and
its full usage) in place. That denial still reports the requested policy's window,
so its `ResetAfter` and `RetryAfter` can end before the live bucket does, and a
retry at that time is denied again. An admitted request always persists its policy,
so when it shortens the window, the carried usage ends with that shorter window.
Instances alternating between two policies during a rolling change do not fail, but
a shorter window can reopen quota before the longer one would.
Use an explicit new declaration name when intentionally granting fresh quota.
Renaming, clearing, losing or resetting authority state resets its quota; it is
not an idempotency guarantee.

<a id="recipe-configured-stores"></a>
## Configured application store

`application.New` and `infrastructure.Configure` build one rate-limit store and
one [login-lockout](login-lockout.md) store from settings. Both are off by default.

| Key under `services` | Meaning |
| --- | --- |
| `rate_limits.driver`, `lockouts.driver` | `none` (default), `memory` or `redis` |
| `rate_limits.connection`, `lockouts.connection` | `redis` only: a named Redis connection; empty selects the default |
| `rate_limits.capacity`, `lockouts.capacity` | Required by `memory`: the most live entries. Other drivers ignore it |

```toml
[services.rate_limits]
driver = "redis"

[services.lockouts]
driver = "redis"
```

There is no fallback between drivers. An unknown driver or connection and a
connection with `memory` fail assembly and name the key. An
accessor for a disabled block returns `fault.Missing` naming its `driver` key.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `auth/lockout`, `infrastructure`, `keyspace`, `model`, `ratelimit`.

<!-- compiled-source: tests/fixtures/consumer/limiting/configured_stores.go#configured-protection-settings -->
```go
func SharedProtection(settings application.Settings) application.Settings {
	// The settings also need a Redis connection under Services.Redis.
	shared := infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection}
	settings.Services.RateLimits, settings.Services.Lockouts = shared, shared
	return settings
}

func LocalProtection(settings application.Settings) application.Settings {
	local := infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection, Capacity: 10000}
	settings.Services.RateLimits, settings.Services.Lockouts = local, local
	return settings
}
```

Resolve the store in a constructor and bind the ordinary declarations:

<!-- compiled-source: tests/fixtures/consumer/limiting/configured_stores.go#configured-member-quota -->
```go
func ConfiguredMemberQuota(services application.Services) (ratelimit.Limiter[model.ID[Member]], error) {
	store, err := services.RateLimits()
	if err != nil {
		return ratelimit.Limiter[model.ID[Member]]{}, err
	}
	return MemberRequests.Bind(store)
}
```

The application owns each memory authority and closes it after the providers
that use the infrastructure services have shut down. It borrows the Redis client.
Memory authorities follow the application clock. A backward clock step is
clamped by the rate limiter; a live lockout window reports a conflict and grants
nothing.

A memory store counts in one process only: every replica grants its own quota and
a restart forgets all of it. As with the memory cache and memory coordination,
assembly does not refuse it in production. Use `redis` when more than one process
serves the same users; an application that must require it checks its own settings.

The configured stores use `ratelimit.DefaultConfig` and `lockout.DefaultConfig`
in the application namespace. Declare an extra store with
`infrastructure.RedisRateLimitStore` or `RedisLockoutStore`
([credential stores](redis.md#recipe-credential-stores)) only when it needs its
own namespace, bounds, or a second connection.

### Move from declared stores

| From | To |
| --- | --- |
| `WithRedisStores(RedisRateLimitStore(key, name, ratelimit.DefaultConfig(keyspace.Namespace{})))` | `rate_limits.driver = "redis"`, `rate_limits.connection = name` |
| `WithRedisStores(RedisLockoutStore(key, name, lockout.DefaultConfig(keyspace.Namespace{})))` | `lockouts.driver = "redis"`, `lockouts.connection = name` |
| `memory.New(capacity, clock)`, `NewStore`, and a module that closes them | `driver = "memory"`, `capacity` |
| `application.Resolve(services, key)` | `services.RateLimits()`, `services.Lockouts()` |

With the default config and unchanged declaration names, the Redis keys are the
same, so live counters and lockouts survive the change. `RedisKeys()` lists the
configured stores like declared ones.

## Inspect, clear and attempt

Inputs: `ctx context.Context`, `limiter ratelimit.Limiter[model.ID[Member]]`, `member Member`, `sendVerification func(context.Context, Member) error`.

<!-- compiled-source: tests/fixtures/consumer/limiting/guide_recipes.go#inspect-member-quota -->
```go
decision, err := limiter.Peek(ctx, member.ID, 5) // non-consuming Decision
if err != nil {
	return err
}
remaining, err := limiter.Remaining(ctx, member.ID) // uint32
if err != nil {
	return err
}
wait, err := limiter.AvailableIn(ctx, member.ID, 5) // time.Duration, 0 if it fits now
if err != nil {
	return err
}
cleared, err := limiter.Clear(ctx, member.ID) // bool
if err != nil {
	return err
}
decision, err = limiter.Attempt(ctx, member.ID, 1, func(ctx context.Context) error {
	return sendVerification(ctx, member)
})
if err != nil {
	return err
}
```

`Peek` reports the decision a cost would receive now without consuming capacity
or changing expiry: `Remaining` is the capacity left now, `Allowed` reports whether
the cost fits, and `RetryAfter` equals `ResetAfter` when it does not. It applies the
same policy conversion and clock rules as `Take` but writes nothing. A peek is an
observation, not a reservation; a later `Take` can still be denied. A missing or
expired bucket reports full capacity and the reset of the window that would open.

`Clear` removes the key's bucket, including unreadable state at its address, so
the next request starts a fresh window. It grants new quota: use it deliberately
(for example after a successful verification), never as error recovery. `Attempt`
takes the cost and runs the callback only when admitted, returning the admitted
decision and the callback's error. A denial returns `Allowed == false` with a nil
error, and neither a denial nor an admission error runs the callback. The callback
runs in the caller's goroutine after the bounded admission operation has finished,
and consumed capacity is not refunded when it fails.

Inspection is the optional `ratelimit.InspectBackend` capability. Memory and Redis
implement it; a custom `Backend` without it keeps working for `Take`/`Allow`, and
`Peek`/`Remaining`/`AvailableIn`/`Clear` return `fault.Invalid`. Adapters validate
inspection output with `Decision.ValidatePeek`.

## HTTP middleware

Inputs: `limiter ratelimit.Limiter[model.ID[Member]]`, `currentMemberID func(context.Context) (model.ID[Member], error)`.

<!-- compiled-source: tests/fixtures/consumer/limiting/guide_recipes.go#member-rate-middleware -->
```go
middleware := foundryhttp.RateLimit(limiter,
	func(r *stdhttp.Request) (model.ID[Member], error) {
		return currentMemberID(r.Context())
	},
)
```

The resolver is a typed domain boundary. Outside strict scopes, resolvers that need
the authenticated model run in
[middleware after authentication](authentication.md#middleware-after-authentication)
through `http.ActorMiddleware[M]`, where `guard.Require(r.Context())` reads the
request's concrete actor. `RateLimitByActor` provides the existing authenticated-model
quota with an anonymous IP fallback: bind a declaration that uses `http.ActorKeys()`
and install it through `http.ActorMiddleware`. Other resolvers can use route
`http.Use` / scope `WithMiddleware` or global `ApplyMiddleware`. Route middleware can
inspect `MatchedRoute` and native path values. The handler receives its original
request and response writer after admission; resolver deadlines do not cancel the
downstream handler context.

For IP limits, declare `keyspace.TextKeys[netip.Addr]()` and use
`foundryhttp.RateLimitByIP(limiter)`. Foundry first uses existing `ClientIP`
attribution, then the direct `PeerIP`. IPv4-mapped addresses are unmapped and zones
removed. IPv4 is keyed per address and IPv6 per /64 network; configure other
prefixes with `foundryhttp.RateLimitByIPWith` (see [HTTP middleware](http-middleware.md)).
An invalid peer with no attribution returns 400. Install `TrustedProxy`
before the IP limiter when forwarded attribution is needed; assembly rejects the
reverse order, and the limiter never reinterprets untrusted forwarded headers itself.
Handlers that call a limiter directly return `foundryhttp.RateLimitExceeded(decision)`
to send the same 429 headers.

Everyone in an office can have one address, so an address limit is a shared quota. Put
[`http.CSRF`](http-middleware.md) before it on browser routes: otherwise any web page
that one of them opens uses the quota up with requests that are refused anyway. Limit
signed-in routes per actor with `RateLimitByActor`.

Every admitted or denied response gets `X-RateLimit-Limit`,
`X-RateLimit-Remaining`, and `X-RateLimit-Reset`. Reset is seconds until the window
ends, rounded up. These X headers are
Foundry compatibility metadata, not a claim of standardized rate-limit headers.
With the shared presentation, confirmed denial returns the JSON `rate_limited` error (429) plus
`Retry-After` in rounded-up whole seconds, as defined by
[RFC 9110](https://www.rfc-editor.org/rfc/rfc9110.html#section-10.2.3).

Backend failure, local operation saturation, canceled admission and callback
panic/Goexit select the `unavailable` source (503). Explicit
key-resolver errors use Foundry's normal error mapping, so an authentication error
can remain 401. Errors never execute the downstream handler or imply quota denial.

A strict scope maps the `rate_limited` source to its public wire code. Confirmed
denial keeps the 429 status, quota headers and retry delay. A backend failure
keeps its own 503 status. The code in the single-field JSON body may be the
same for both outcomes. Use the operator or limiter's `Retry-After` when present.

The sample admits at most eight outstanding reservations per purpose in one
process. The mutex covers the count and insertion. The operation declares its
own direct `temporarily_unavailable` 429. A configured IP limiter can produce
the same status and body before reaching the reservation. Its rate headers
describe the IP quota.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/work_requests.go#work-request-quota -->
```go
type workReservations struct {
	mu sync.Mutex

	// A reservation is either awaiting approval (false) or approved (true).
	byPurpose map[string]map[string]bool
}

func (r *workReservations) reserve(_ context.Context, in workInput) (QueueStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	open, ok := r.byPurpose[in.Query.Purpose]
	if !ok {
		return QueueStatus{}, notAuthorized
	}
	if _, exists := open[in.Body]; exists {
		return QueueStatus{}, reservationConflict
	}
	for purpose, reservations := range r.byPurpose {
		if purpose != in.Query.Purpose {
			if _, exists := reservations[in.Body]; exists {
				return QueueStatus{}, purposeMismatch
			}
		}
	}
	if len(open) >= 8 {
		return QueueStatus{}, temporarilyUnavailable
	}
	open[in.Body] = false
	return QueueStatus{Ready: true}, nil
}
```

A strict rate-key callback receives a metadata-only request view. Read the
attributed IP or copied headers within the callback. Its context carries no
other request values, so `guard.Require`, `MatchedRoute` and native path values
do not work there; use `RateLimitByActor` for an authenticated-model quota. Move
keys derived from a decoded payload into the endpoint's own bounded processing.
[Strict middleware](http-middleware.md#migrate-global-middleware-to-strict-scopes)

Reusing a declaration across routes intentionally shares quota. Use distinct names
for independent route quotas. Middleware IDs are bounded deterministic hashes of
exact declaration names, so all valid family names fit the HTTP identity grammar;
installing the same declaration twice in one chain is detected as a duplicate.

## Redis authority

Use the existing [Redis lifecycle](redis.md) and approved go-redis adapter. This
capability requires **Redis 7 or newer** on the supported standalone connection.
One Lua script uses [Redis TIME](https://redis.io/docs/latest/commands/time/) for the
authority clock, reads bounded metadata and atomically returns admission. Redis 7
uses [script effects replication](https://redis.io/docs/latest/develop/programmability/eval-intro/#script-replication),
so server time can drive writes without relying on synchronized application clocks.

One stable address stores a bounded, versioned string containing policy, window
phase, window end and admitted usage. Type, canonical integers, range, phase
alignment and absolute expiry are checked before mutation. `SET ... PXAT` writes
usage and expiry together; there is no separate increment/expiry step that can
leave persistent unbounded counters. `PEXPIRETIME` verifies the stored expiry
matches metadata. Wrong types, oversized values and malformed state fail without
replacement; `Clear` is the explicit repair path for such an address. Only
the current shape defined in [`redis/rate_limit.lua`](../../redis/rate_limit.lua)
is accepted. Valid current buckets retain the documented policy-conversion semantics.
A backward server clock step inside a live bucket is clamped to that
bucket's start: it neither fails nor reopens earlier quota. Peek runs the same
script without writing.

The client's existing operation/connection limits, cancellation and draining
shutdown apply. If a write succeeds but its acknowledgement is lost, the caller
gets an error and consumption remains unknown. Foundry does not replay the command
or compensate with a second mutation. Infrastructure eviction, restart without
preserved state, or failover can lose buckets; use an appropriate non-evicting
Redis authority and persistence policy for security-sensitive quotas. This adapter
does not promise durable exactly-once admission or cluster/failover consensus.

## Resource ownership and local tests

A Store borrows its backend, performs no startup I/O and needs no background
manager. Stop callers before closing the adapter. Defaults bound 256 declarations,
1,024 logical key bytes, 128 active operations, and a five-second operation deadline.
A burst beyond the active-operation bound waits in FIFO order for a slot, within
the operation deadline (at most five seconds), then fails with retryable
`fault.Overloaded`, which HTTP maps to 503 with `Retry-After`.
Namespaces and keys reuse `keyspace`; rate addresses are distinct from cache and
lease addresses. Encoded keys are hashed only after byte/UTF-8/control checks.

The active slot includes resolver, codec and backend execution. Panic and Goexit
are caught without exposing panic payloads. A callback that ignores cancellation
retains its slot until it actually exits: the timeout is cooperative and does not
guarantee forced return from arbitrary Go code. Saturation that outlasts the
admission wait returns an error; capacity is never reclaimed while its callback is
still running.

For deterministic tests, use `memory.New(maxEntries, clock)` and the same Store
and declarations. The injected clock must return promptly. Deadlines still use
real context time. The memory authority clamps a backward clock reading to the
latest reading it has observed (so it can neither reopen quota nor fail), performs
constant-time hot-bucket checks, and keeps buckets in an expiry-ordered heap: when
a new key needs capacity it reclaims expired buckets in end order in amortized
logarithmic time instead of scanning the table. It never evicts a live bucket to
admit another key; a table full of live buckets returns `fault.Conflict`. Closing
releases its state.

Shared memory/real-Redis tests cover weighted decisions, exact maximum counts,
concurrency, policy changes, cancellation and independent resources. Additional
tests cover window boundaries, namespaces, corrupt state, callback ownership,
uncertain acknowledgements, HTTP behavior, wrong Go types and real gopls discovery.
[Job rate limits](jobs.md) and [authenticated actor quotas](authentication.md#middleware-after-authentication) use the same limiter.
