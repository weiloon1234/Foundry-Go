# 09 — Redis, cache, and coordination

## Purpose and prerequisites

Prerequisite: [02](02-foundation-and-application-lifecycle.md). Supply shared cache and coordination capabilities for auth, jobs, scheduling and realtime.

Rust references: `src/redis`, `src/cache`, `src/support/lock.rs`; `tests/distributed_runtime_acceptance.rs`, `support_stores_acceptance.rs`; `docs/guides/caching-and-redis.md`.

## Contracts and boundaries

Use typed cache key/value codecs and separate interfaces for cache, lease/lock, rate-limit, and pub/sub capabilities. An adapter can implement multiple interfaces; do not force every consumer to depend on one giant Redis manager.

Typed cache usage:

```go
profile, found, err := profiles.Get(ctx, profileKey)
```

The [typed cache guide](../docs/guides/caching.md) and [consumer](../tests/fixtures/consumer/caching/profiles.go) describe the typed cache contract. The profile cache is bound to a declared value codec; a different payload type cannot be written through the same typed API. Dynamic serialized bytes stay inside adapter boundaries.

## Implementation slices

1. Memory and Redis adapters with context support, typed errors, namespaced keys and owned connection lifecycle.
2. Cache operations, explicit miss semantics, TTLs, atomic add/increment, memoization/stampede control and tagged invalidation.
3. Lease locks with unique owner tokens, atomic compare-and-renew/release and cancellation-aware heartbeat.
4. Atomic distributed rate limiting and pub/sub contracts reused by later kernels.

Namespace all keys by configured application/environment plus feature and semantic identity. Document Redis persistence/eviction expectations per feature; do not put durable queues in an evictable cache namespace by accident.

## Failure behavior

Memory behavior is a single-process test/development capability. It does not silently become a fallback for distributed locks, sessions or jobs when Redis fails. Consumers choose any safe cache-read fallback explicitly.

A lost lock lease means ownership is lost. Stale owners cannot release or renew another owner's lock. Use fencing where the protected downstream resource supports it; a lease alone cannot prevent an already-running stale process from writing elsewhere.

Authentication, jobs, scheduling and WebSocket domain integration live in their owning milestones. This milestone does not claim Redis durability or cluster/Sentinel support.

## Acceptance

Test miss versus error, codec failures, expiry with a controlled clock, namespace isolation, concurrent atomic operations, stampede control, tagged invalidation, lease expiry/reacquisition, stale release/renewal, connection loss and shutdown. Run contract tests against memory and real Redis for their shared guarantees, and Redis-only tests for distributed behavior. Use the documented local Redis service; do not start replacement servers. Acceptance uses only dedicated owned namespaces and exact test resources, with no global flush, database wipe, shared-server scan or service reconfiguration. Permission failures use a script-local fixture without changing Redis users or shared server configuration. Apply the [common gate](README.md#common-completion-gate).

## Concrete Go boundary

The cache package owns Namespace, Name, EntryKey, TTL, key/value codecs, reusable
Declaration[K,V], the application Store and bound Cache[K,V]. The cache/memory
adapter implements the focused byte Backend, atomic Add and bounded LRU/expiry.
A store borrows its backend; the adapter owner controls closure.

Get returns (V, bool, error), preserving misses separately from zero/nil payloads
and failures. Put/Add require an explicit positive For duration or Forever. Cache
family declarations reject duplicate ownership before accessing stored values.
Key/value types remain ordinary Go generics visible to gopls. Consumers map getters
into cache snapshots explicitly; cache serialization does not export HTTP contracts.

Memory limits bound entry count and key/payload bytes. They do not certify total
process RSS or constrain arbitrary custom-codec allocation. Explicit failure,
owned buffers, exact injected-clock expiry and cancellation form the shared
acceptance contract the Redis adapter must also satisfy where applicable.

## Local Remember

The typed Remember API coalesces misses per Store with bounded active fills and
followers, independently decoded snapshots, owned callback lifetimes and context
cycle detection. Canceled followers release only their wait; failed owners publish
failure without retry and release their fill. Concurrent Put/Forget remain ordinary
cache operations and can race with a fill, as documented in the
[guide](../docs/guides/caching.md#load-on-a-miss-with-remember).

## Typed atomic counters

CounterDeclaration[K] binds exact signed int64 values to model-owned or other typed
keys. It reuses value-cache declaration ownership and operation boundaries; a
focused CounterBackend capability supplies atomic increments. The memory adapter
shares its existing storage mutex, expiry, byte limits and eviction implementation.
Missing values begin at zero with an explicit initial TTL; later increments retain
the existing expiry. Canonical integer serialization and overflow handling share
one private implementation. Corruption/overflow/capacity errors preserve live data.

The [consumer](../tests/fixtures/consumer/caching/counters.go) demonstrates activity
counts without application key formatting or read/write arithmetic.

## Typed tag invalidation

TagDeclaration[K] and bound Tags[K] retain key ownership through For/Invalidate.
Cache.WithTags returns the existing typed cache API with a canonical tag set;
Counter.WithTags requires the additional tagged counter capability. Declaration
ownership, key codecs, deadlines, callbacks, CRUD and Remember remain shared.

TaggedKey separates a stable data address from a version-specific fill identity.
The backend stores a fingerprint beside data and atomically checks snapshots for
reads/writes/cleanup. Missing metadata receives fresh random versions, preventing
resurrection after eviction. Stale writers return Conflict before replacing newer
data. Stable addresses preserve Forever without accumulating one key per version.
The memory adapter uses its existing lock, entry budget and eviction implementation;
selected metadata plus the payload must fit together before a write succeeds.

The [tag consumer](../tests/fixtures/consumer/caching/tags.go) refreshes a getter-based
snapshot after explicit domain invalidation.

## Redis connection and cache adapter

The public redis package owns explicit endpoint/TLS/credential configuration, pure
Prepare, one-attempt Start, bounded operations/connections and draining Close.
Module integrates that ownership with application lifecycle. Its Client implements
the existing cache.Backend and CounterBackend without exporting vendor APIs.
One bounded server script validates type/length, preserves atomic Add and exact
int64 increments, and applies explicit millisecond TTLs. Lost responses never cause
an implicit command retry. The [Redis guide](../docs/guides/redis.md) owns the concrete
consumer and provider semantics.

Memory and real Redis run shared byte ownership, miss, atomicity, counter precision,
corruption and cancellation contracts. Redis-only tests cover expiry, wrong
credentials, payload bounds and startup failure; owned protocol fixtures cover
capacity, lost replies, deadline handling and shutdown. The independent consumer
uses its existing typed profile/getter API with the Redis provider.

## Redis tag snapshots and conditional operations

The existing redis.Client implements TaggedBackend and TaggedCounterBackend,
reusing operation ownership, payload bounds, TTL conversion and reply handling.
Memory and Redis share canonical tag-key validation; integer wire checks/errors
are shared between plain Redis counters and tagged hash counters.

Missing metadata receives a fresh versioned envelope; one MSET publishes validated
metadata batches. Tagged payload hashes keep stable addresses and exactly two fields.
Conditional Lua operations reject changed snapshots before accessing/mutating data;
obsolete payloads are absent without decoding them. Hash counters preserve int64
precision and expiry. Redis 7+ permission checks guard data-plus-expiry writes before
mutation; transport/server uncertainty remains explicit.

## Typed lease ownership

The public lease package supplies reusable Declaration[K], bound Leases[K],
Manager, Guard and a focused Backend. The keyspace package owns shared namespace
syntax and typed key codecs; a private encoder preserves existing cache addresses
and separates lease addresses. Cache consumers use `keyspace.Namespace` and typed
`keyspace.Codec` constructors directly.

Acquisition distinguishes confirmed contention from failure. Finite validity
subtracts command elapsed time and an explicit drift margin; late renewal cannot
revive expired ownership. With owns heartbeat, lost-ownership cancellation,
callback exit and compare-release. Manual guards expose renewal and explicit
release. Bounded managers own waiting, scopes and cleanup, and provider dependencies
keep their borrowed adapters alive until draining completes. Memory never evicts
live owners; Redis uses bounded atomic owner checks with no mutation retries.

The [lease guide](../docs/guides/leases.md) owns public usage, failure behavior,
resource limits and the limits of Redis lease authority.

## Distributed Remember

NewCoordinatedStore configures coordination before binding declarations and borrows
both capabilities from the same lease-manager authority. Existing typed Remember
and tag APIs reuse the local fill registry, independent decoding, callback isolation,
bounds and post-election reads. Framework-owned WithProof supplies heartbeat and
cleanup; publication validates the exact fill binding and compares live ownership
atomically with cache writes. Tagged publication checks its snapshot in the same
command. Shared Lua payload/expiry checks and lease metadata parsing remain SSOT.

The [guide](../docs/guides/distributed-cache.md) owns usage, lifecycle, resource
bounds and failure guarantees.

## Typed rate limiting

The public ratelimit package supplies immutable Declaration[K], Limiter[K], Limit,
Decision and a focused Backend. Stores borrow adapters and bound entire key
resolver/codec/backend operations. Explicit memory and Redis authorities implement
fixed windows, admitted-cost accounting, live policy conflicts and no retry or
fallback. Redis owns its clock, bounded metadata and atomic absolute expiry.

HTTP RateLimit and RateLimitByIP reuse existing middleware, attribution and error
contracts. The [guide](../docs/guides/rate-limiting.md) owns public examples,
resource/failure semantics, Redis prerequisites and intentional Rust redesigns:
denials consume nothing, server time controls windows, errors return 503 and no
Actor is required. The [consumer](../tests/fixtures/consumer/limiting/members.go)
proves model-owned domain and HTTP quotas.

## Typed pub/sub

The public pubsub package supplies versioned Declaration[K,V], Topic[K,V], typed
Subscription[V], a borrowed-adapter Broker, and provider ownership. Payloads reuse
Foundry value.JSON validation. A shared bounded ring implements explicit terminal
loss instead of silent eviction. Exact adapter channel batches retain namespace
and schema identity. Memory is explicit; Redis owns dedicated connections,
acknowledged establishment, reader/heartbeat loops and draining cancellation.

The [guide](../docs/guides/pubsub.md) owns public examples and limitations; the
[consumer](../tests/fixtures/consumer/messaging/members.go) publishes getter-selected
DTO values under model-owned keys.

## Cache namespace invalidation

`Store.Invalidate(ctx)` rotates one reserved namespace tag through the shared
invalidation boundary instead of issuing a global Redis flush. Native stores apply
that snapshot automatically to ordinary values, explicit tag views, counters and
Remember fills. Stable data addresses, fresh versions after metadata loss and
existing atomic checks protect Forever data and reject obsolete writers. New
generations receive independent local/distributed fill ownership; rotation leaves
application tags and feature control metadata intact.

The public [guide](../docs/guides/caching.md#invalidate-a-complete-cache-namespace)
records callback ownership, read overlap, retention, adapter capabilities, memory
metadata costs and the Redis 7+ typed-store requirement. The reserved stamp does not
consume application tag/declaration capacity. Basic custom adapters retain their
ordinary cache API but cannot claim namespace invalidation. Typed counters and
coordinated stores validate the required corresponding tagged capabilities.

## Typed cache entry operations

Cache and Counter provide `Exists(ctx,key)`, `Expire(ctx,key,ttl)` and
`ForgetMany(ctx,keys...)`, with model-owned keys and ordinary typed results.
Entry operations never decode/copy payloads. Expiry preserves the current value;
batch input is bounded before deduplication and all keys encode before metadata I/O.
One snapshot protects the entire batch. Memory holds one lock. Redis checks the
snapshot and inspects all selected entries before one `DEL`. Unusable entries are
removed without counting as live hits. Errors preserve live entries unless an unknown
remote acknowledgement hides an applied batch; no mutation is retried.

Shared envelope/expiry helpers and the existing callback/context boundary are the
source of truth for ordinary and tagged behavior. The
[consumer](../tests/fixtures/consumer/caching/entries.go) and
[guide](../docs/guides/caching.md#existence-expiry-and-batch-removal) own the concrete
API examples.

## Typed Redis data structures

`redis/data` provides versioned hash/set declarations, model-owned resource
keys, typed hash fields/values and typed set members. The existing Redis client
implements focused entry, hash and set interfaces; the package graph stays acyclic.
[Consumer examples](../tests/fixtures/consumer/redisdata/members.go) and the
[guide](../docs/guides/redis-data.md) define the concrete APIs, bounds and failure
semantics. Foundry's existing canonical JSON and TTL primitives remain authoritative.

Native structures preserve existing expiry; new keys persist. Explicit expiry is
a separate operation. Type/cardinality checks precede one mutation. Deleting a
bounded batch validates every selected key before one DEL. Set enumeration returns
owned typed slices in canonical order, with explicit server-allocation limits for
externally corrupted data. Store callbacks retain their slots until actual exit.

## Scoped Redis command boundary

`redis/raw` supplies model-owned key declarations, immutable key-required commands,
context-aware typed decoders, trusted scripts and one-shot heterogeneous pipelines.
The [consumer](../tests/fixtures/consumer/rediscommands/commands.go) and
[guide](../docs/guides/redis-commands.md) own concrete APIs and failure semantics.
The existing client supplies focused adapter methods with no retry or vendor leakage.

Typed data handles expose an explicit AdapterKey method so advanced commands reuse
their declaration instead of duplicating codecs or namespace construction. Raw keys
also supply typed existence/expiry/deletion for general Redis types. Shared TTL
conversion and expiry commands remain authoritative.

The API intentionally uses opaque hashed addresses instead of retained logical
suffixes, immutable reusable commands, and one-shot pipelines. Pipeline Len/IsEmpty
describe the unclaimed queue and Mode records ordinary versus transactional execution.
Pipeline transaction semantics distinguish atomic server execution from rollback
guarantees; connection loss never replays a batch whose outcome is unknown.
Tag declarations and their original typed keys replace Rust's stored string tag
name lists; `TagDeclaration.Name` remains inspectable, while opaque references
resolve codecs only inside context-owned operations. Manual pooled-connection state
changes are rejected; dedicated lifecycle/subscription APIs or key-bound scripts
own those operations. Raw command/script behavior is an explicit adapter escape hatch:
arbitrary raw arguments and Lua remain trusted code, not a statically proved
namespace sandbox.
