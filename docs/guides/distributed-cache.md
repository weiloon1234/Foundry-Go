# Distributed cache Remember

<a id="agent-entry"></a>
## Agent entry

- [Configure shared fill ownership](#recipe-coordinate-cache)
- [Bind typed cache views](caching.md#recipe-typed-cache)
- [Invalidate cache namespaces](caching.md#recipe-invalidate-cache)

<a id="recipe-coordinate-cache"></a>
## Configure shared fill ownership

Framework imports from `github.com/weiloon1234/Foundry-Go`: `cache`, `lease`.

Configure coordination in application assembly; domain code keeps its typed
`Remember` call. `lease` and `cache` are the framework packages `github.com/weiloon1234/Foundry-Go/lease` and `.../cache`; the application's lease manager is borrowed:

<!-- compiled-source: tests/fixtures/consumer/caching/distributed.go#coordinated-cache -->
```go
// DistributedStore borrows the application's lease manager and its Redis authority.
// Cache declarations, model IDs, getter selection and tag declarations stay unchanged.
func DistributedStore(manager *lease.Manager) (*cache.Store, error) {
	return cache.NewCoordinatedStore(manager, cache.DefaultConfig(manager.Namespace()), cache.DefaultCoordinationConfig())
}
```

The manager's backend must implement `cache.CoordinatedBackend`, using the same
authority for leases and cached values. The existing Redis client supplies that
capability. Cache and manager namespaces must match. Construction performs no I/O;
unsupported adapters, invalid configuration and closed managers fail explicitly.
A tagged store additionally requires `CoordinatedTaggedBackend`.

With `application.New`, set `require.distributed_fills` on a Redis cache store
(`services.cache.stores`) instead of constructing this store. Assembly builds the
coordinated store from that store's `leases` and `coordination` settings.

Bind the same cache declarations to this store. Model-owned key types, concrete
payloads, getters, TTLs and tag views stay unchanged. Domain code that calls
`Remember` keeps loading a concrete model and choosing its getter.
Ordinary `cache.NewStore` retains local coalescing. There is no fallback from
failed distributed coordination to an uncoordinated loader or memory adapter.

## Miss ownership and publication

A miss first joins the existing bounded local fill registry. Its selected owner
acquires the fill lease, rechecks the cache, then loads only if it is still absent.
While another instance owns the lease, the fill re-reads the cache between lease
attempts. The delay varies between half the lease manager's `PollInterval` and
that interval, capped by the remaining wait. A re-read can find a value while
another loader still holds the lease.
Within one store, followers share the owner's encoded result and each decode an
independent snapshot. A hit does not acquire a lease.

`Remember` owns a renewable lease while its loader runs. The fill is detached from
the requesting caller's cancellation (see [Remember](caching.md#load-on-a-miss-with-remember));
renewal loss or manager shutdown cancels the loader context. The store waits for
the loader's actual exit, preserving capacity limits even when domain code ignores
cancellation. Failed loaders return errors to their local followers. A later caller
may acquire and load again; this is not exactly-once execution.

Publication checks lease identity and writes the cached value in one Redis Lua
operation. This closes the gap between a client-side ownership check and a later
write. A superseded owner cannot replace a newer fill. When publication is what
detects the loss, its callers still receive the value they loaded, and the rejected
publication is counted and logged. A loss that renewal detects while the loader
runs cancels the loader context, and the call returns an error.
Tagged publication checks the tag snapshot in that same command; invalidation
rejects old writers and gives new generations independent fill leases.

`Put` and `Forget` retain their ordinary cache semantics. They may race with a
loader; distributed Remember does not turn arbitrary cache/domain writes into a
transaction. Protected writes to other resources need their own transactions or
fencing. Redis failover/eviction/clock and process-pause limitations remain those
in the [lease guide](leases.md).

## Limits and errors

`CoordinationConfig` selects the lease duration and maximum contention wait;
defaults are 30 seconds and two seconds. The manager validates both against its
limits. `cache.Config.Timeout` bounds each backend step; `cache.Config.LoadTimeout`
(or `cache.WithLoadTimeout`) bounds the loader. Set these deliberately for
expensive loaders.

`MaxFills` and `MaxFillWaiters` retain the local registry bounds. The shared lease
manager also limits active acquisitions and owned callback scopes (a fill waiting
for another instance holds no manager slot between attempts); a full manager queues
briefly and then returns `fault.Overloaded`. Contention with
zero wait and a cache miss returns `fault.Conflict`. A waiter that acquires the
lease rechecks the cache. If the cache still misses, the loader starts only
within the contention wait and then uses its own load timeout. Expired contention
waits return `fault.Timeout` wrapping `context.DeadlineExceeded`.
Errors never cause implicit loader fallback.

A canceled local caller, owner or follower, releases only its wait; the detached
fill keeps its lease until the loader exits. Propagate the supplied context into
nested Remember calls: same-store and cross-store cycles on the same canonical
fill identity fail with `fault.Cycle`. Cycles using unrelated contexts cannot be
inferred. Namespaces must distinguish independent cache authorities whose same-key
operations should not be treated as the same logical fill.

Transport failures can hide an applied write or release. The caller still
receives its loaded value. A publication failure is counted
(`Stats().WriteFailures`) and logged; a release failure is logged. No mutation is
retried and no rollback is claimed. An unacknowledged write can be visible to
subsequent readers. A cleanup failure remains available from
`Manager.Close`, even if the value was published. Lease expiry bounds remote
ownership that could not be cleaned up.

## Adapter boundary and lifecycle

`lease.Leases.WithProof` supplies an opaque, live proof for feature integrations.
`cache.ValidateFillProof` checks local cancellation/validity and binds the proof to
the exact fill address. An adapter must ALSO compare ownership at the authority
atomically with publication. A local check alone is insufficient. Proofs expire
with their guard and are not durable credentials or monotonically increasing
fencing tokens. Applications ordinarily use typed cache calls without handling
proofs, owner tokens or physical keys.

The store borrows its manager and backend. Close the store first
(`store.Close(ctx)` drains its running fills, including their lease callbacks),
then the manager, then Redis; configured applications register exactly this
reverse shutdown order.
The explicit memory cache/lease adapters remain local capabilities and do not
implement combined distributed publication.

## Verification

Native two-client tests cover coalescing, post-election reads, stale publication,
tag invalidation during loading, timeout without fallback, callback failures,
shutdown, recursive contexts, proof binding and uncertain acknowledgements.

## Namespace rotation

`store.Invalidate(ctx)` rotates the reserved namespace stamp used automatically by
native cache stores. Publication checks it in the same atomic operation as the
lease proof and application tags. A new generation gets an independent fill lease;
a running old loader stays owned until it returns, then its stale publication
fails. Namespace rotation does not delete its lease or silently retry its work.
The [namespace guide](caching.md#invalidate-a-complete-cache-namespace) owns the shared
retention and adapter contract.
