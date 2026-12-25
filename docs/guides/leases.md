# Typed leases

<a id="agent-entry"></a>
## Agent entry

- [Run work under a typed lease](#recipe-lease-work)

<a id="recipe-lease-work"></a>
## Run work under a typed lease

`models.Member` is your application model with a typed `ID`. Framework imports from `github.com/weiloon1234/Foundry-Go`: `keyspace`, `lease`, `model`.

Declare a resource family once, then bind it to the application's lease manager.
The [independent consumer](../../tests/fixtures/consumer/coordination/members.go)
uses model-owned IDs and supplies only domain work:

<!-- compiled-source: tests/fixtures/consumer/coordination/members.go#lease-work -->
```go
// MemberRefresh is one reusable declaration; distinct model IDs cannot be mixed.
var MemberRefresh = lease.Define("member-refresh", keyspace.TextKeys[model.ID[models.Member]]())

type MemberLeases = lease.Leases[model.ID[models.Member]]

func Bind(manager *lease.Manager) (MemberLeases, error) { return MemberRefresh.Bind(manager) }

// RefreshMember supplies domain work. Foundry owns waiting, heartbeat and cleanup.
func RefreshMember(ctx context.Context, locks MemberLeases, id model.ID[models.Member], refresh func(context.Context, model.ID[models.Member]) error) (bool, error) {
	return locks.With(ctx, id, 30*time.Second, 2*time.Second, func(ctx context.Context) error { return refresh(ctx, id) })
}
```

`With` waits only on confirmed contention, renews while the callback runs, and
releases its opaque owner afterwards. The callback receives a context canceled on
caller cancellation, manager shutdown and loss of the lease. A renewal that fails is
not yet a loss: `With` tries it again until the last confirmed TTL ends. `ran` reports
whether the callback started; errors preserve callback, ownership and cleanup
failures through `errors.Is`. A zero wait tries once: contention is `false, nil`.
A positive wait that expires returns `context.DeadlineExceeded`. Network/server
errors stop acquisition immediately; they are never converted into contention.

`WithLifetime(ctx, lifetime, key, ttl, wait, fn)` uses `ctx` for acquisition and
`lifetime` for ownership after handoff. It waits for `fn` to exit and for the
owner-conditional cleanup attempt, and reports cleanup errors. A nil `lifetime`
returns `fault.Invalid`.

## Explicit scopes

`TryAcquire(ctx, id, ttl)` returns `(*lease.Guard, bool, error)`. `Acquire` adds a
bounded wait duration. These guards do **not** renew automatically: use
`guard.Renew(ctx)` before expiry or use `With` for framework-owned heartbeats.
Perform protected work using `guard.Context()`, check `guard.Err()` at meaningful
boundaries, and call `guard.Release(ctx)` when finished. Inspect release errors;
a deferred call alone can discard cleanup failure. Expiry or parent cancellation
also starts owned cleanup. No finalizer or detached drop handler is involved.

`lease.ErrLost` identifies a failed ownership check or local expiry. Explicit
release sets the work context's cause to `lease.ErrReleased`. `Release` reports
cleanup transport failures separately; a missing owner during conditional cleanup
is harmless. Repeated/concurrent releases share one attempt. A canceled release
caller stops waiting; `guard.Done()` still waits for cleanup completion.

## Validity and failure

Durations are finite, from 10ms through 24h. A `wait` is from zero through
`Config.MaxWait` (5 minutes by default); a value outside these bounds returns
`fault.Invalid`. The client measures elapsed time with Go's monotonic clock,
starts its validity window before the command, and subtracts one percent plus 2ms
for drift/expiry margin. Commands are additionally bounded by `OperationTimeout`.
Heartbeats run at one third of the requested TTL, and none waits longer than that for
an answer. After one that fails, the next follows a twentieth of the TTL later, until
one succeeds or the confirmed window ends. With a 30 second TTL, work survives an
authority that refuses commands for 18 seconds. A renewal must return before
both the previous and proposed validity deadlines; a late success cannot revive
lost ownership. This is deliberately independent of the application's injected
business clock.

An uncertain acquisition gets one owner-conditional cleanup attempt. An uncertain
explicit `Renew` cancels the work context and starts cleanup; an uncertain heartbeat
is repeated within the confirmed window, which no failed attempt extends. The answer
that another owner holds the key ends the work at once in both cases. There is no
automatic retry of an acquisition or release. An unacknowledged cleanup can leave a
key until its TTL expires; cleanup does not promise that an unknown remote mutation
was rolled back. A cleanup failure returns to the immediate caller, and `Close`
reports it too while that key can still exist.

Cancellation is cooperative: Go cannot stop arbitrary domain code. `With` waits
for the callback's actual exit even after its lease has been released, and keeps
its capacity slot until then. Downstream operations must honor cancellation and
use fencing or transactions where they require stale-process exclusion.

## Backend and application ownership

With `application.New`, `services.coordination.enabled = true` builds one manager
(driver `memory` by default, or `redis`); read it with `services.Leases()`. It is
off by default, and then `Leases()` returns `fault.Missing`.

`lease.NewManager(backend, lease.DefaultConfig(namespace))` borrows a focused
`lease.Backend`. Config bounds active acquisitions, waiters, guards and callback
scopes together, plus declarations, key bytes, command timeouts and waiting.
When `MaxActive` is exhausted a new operation queues in FIFO order for at most the
operation timeout (capped at five seconds) and its own deadline, then returns
retryable `fault.Overloaded` (HTTP 503); `Close` ends queued waits with
`fault.Closed`, including semaphore contenders waiting between probes. An
acquisition that it cuts off during a backend command, or between the polls of a
single-lease wait, returns `fault.Closed` too, and that error still matches
`context.Canceled`. A call whose own context `Close` cancels, such as the context
of another guard from the same manager, can report `context.Canceled` alone.
Backend failures keep their framework classification through the lease wrapper
(for example `Overloaded` or `Timeout` rather than `Internal`). Contention polling
uses bounded jitter; `Manager.PollInterval` exposes the configured interval to
integrations. Each live guard has at most one renewal in flight; concurrent manual
renewal fails instead of accumulating a queue.

`lease.Module` resolves a backend and installs shutdown ownership. List the backend
provider in its dependencies. The [consumer assembly](../../tests/fixtures/consumer/coordination/redis.go)
reuses its Redis connection and drains leases before that connection closes.
`Manager.Close(ctx)` rejects new work, cancels scopes and waits for all owned work
and cleanup. A canceled caller only stops waiting. `Done` signals actual draining;
calling Close synchronously from its own callback would wait on that callback.

The explicit `lease/memory` adapter uses a bounded map and never evicts a live
owner to admit another. Operations check only their own key; a new key that finds
the table full first reclaims expired owners from an expiry heap in deadline
order, so no operation scans the whole table. A table full of live owners returns
`fault.Conflict`. It provides single-process behavior, with no
background server or automatic fallback from Redis. Close managers before their
adapter.

The existing `redis.Client` implements atomic acquire, compare-renew and
compare-release with one bounded Lua command. It validates stored type, owner size
and finite expiry before changing an existing key. Namespaced addresses use the
`lease` feature prefix, distinct from cache. Cache and leases share `keyspace`
namespace/codecs and a private address encoder; existing cache addresses and APIs
remain compatible.

Redis is a single authority here. Eviction, administrative key removal, server
clock changes, process suspension, restart or asynchronous failover can invalidate
coordination assumptions before a heartbeat detects loss. Use an appropriately
configured authority and enforce exclusion at the protected resource when that
is required. This API does not implement a quorum lock or a durable fencing token.
The [official Redis locking reference](https://redis.io/docs/latest/develop/clients/patterns/distributed-locks/)
describes owner-checked release and the limits of asynchronous failover.

## Verification

Memory and local Redis run shared ownership, contention, expiry, stale-owner and
invalid-input contracts. Additional tests cover bounded capacity, wait cancellation,
late/uncertain responses, heartbeat loss, callback panic/Goexit, reverse shutdown,
corrupt Redis metadata and lost replies. Consumer tests, compiler rejections
and actual gopls completion/hover/definition scenarios exercise typed usage.

[Rate limiting](rate-limiting.md) and [pub/sub](pubsub.md) reuse the same named Redis connections and `keyspace` namespaces.

## Administration, hand-off and concurrency limits

`locks.ForceRelease(ctx, id)` removes a lease whatever its owner and reports
whether one existed. Use it to repair metadata that ordinary operations reject as
corrupt (for example a Redis lease key without expiry, left by manual intervention)
or to break ownership after confirming the owning process is gone. It removes
ownership immediately. The holder learns of the loss when a renewal or
authority-checked write fails.
Backends opt in through `lease.ForceBackend`; without it `ForceRelease` returns
`fault.Invalid`. Memory and Redis implement it.

`locks.Export(guard)` hands a live explicit guard to another process as a typed
`lease.Token[K]`. The guard stops renewing and ends with `lease.ErrExported`
**without** releasing the authority key. Only one of `Export` and `Release` takes
effect, also when they run concurrently: an export after the release of a live
guard returns `lease.ErrReleased` and the guard removes its key, and a release
after an export returns nil and leaves the key to the token. `MarshalText`/`UnmarshalText` transfer the
token; it contains the owner secret, so formatting redacts it and it must be
treated as a credential. Tokens are **single-use**: `locks.Restore(ctx, token)`
atomically replaces the token's owner secret with a fresh one at the authority and
renews the lease, then returns an explicit guard for the new owner. Restoring the
same token again (an at-least-once job retry or a redelivered message) returns
`lease.ErrLost` instead of creating a second holder, as does an expired, released
or replaced lease. If the restore's reply is lost, Foundry makes one conditional
cleanup attempt for the fresh owner. If the transfer applied, the token is spent.
A token cannot be restored into another family. Backends opt in through
`lease.TransferBackend`; without it `Export` and `Restore` return `fault.Invalid`,
and a refused export leaves the guard holding its lease. Memory and Redis
implement it.

`lease.DefineSemaphore(name, codec, slots)` bounds concurrent holders of each typed
resource key across every process sharing the authority; `slots` is from 1 through
`lease.MaxSemaphoreSlots` (1024). Each holder owns one ordinary lease in family
`name`, addressed by the encoded key plus a slot number, so expiry, renewal, loss
and cleanup follow the lease contract. An empty encoded key returns
`fault.Invalid`. `Acquire` and `With` start with a pass in random slot order. A
zero wait allows one full pass and contention returns `false`.
A waiting call then polls with jitter, trying at most eight random slots per poll
(so a busy semaphore costs a few authority commands per interval), until the wait
expires (`context.DeadlineExceeded`). Between polls a waiting call holds no
`MaxActive` slot. The wait deadline bounds calls to the authority. Key encoding runs
until the codec returns, and the semaphore returns any codec error as it is. An
acquired slot follows the original caller context and its lease lifetime. For a
blocking acquisition of a single lease, use `Acquire(ctx, id, ttl, wait)`.

## Conditional feature writes

`WithProof` and `Guard.Proof` expose a live adapter capability when a backend can
check ownership atomically with a protected mutation. The [distributed cache](distributed-cache.md)
uses this for Remember publication. `Proof.Validate` is a local check; it must
never replace the authority-side comparison. `BorrowedBackend` lets feature
construction use the same authority without transferring adapter ownership.
