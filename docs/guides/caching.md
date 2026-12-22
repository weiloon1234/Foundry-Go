# Typed caching

The cache package provides typed cache declarations, local coalescing through Remember,
exact atomic counters and typed tag views with a bounded memory adapter. The
[Redis adapter](redis.md) supplies connection ownership, ordinary caching and counters.
Redis also implements typed tags and [leases](leases.md).
See also [distributed Remember](distributed-cache.md), [rate limiting](rate-limiting.md) and
[pub/sub](pubsub.md). For general Redis values and commands, see the
[typed data](redis-data.md) and [raw command](redis-commands.md) guides.

<a id="agent-entry"></a>
## Agent entry

- [Bind typed snapshots](#recipe-typed-cache)
- [Invalidate after a domain change](#recipe-invalidate-tags)
- [Invalidate the application cache namespace](#recipe-invalidate-cache)
- [Coordinate cache fills](distributed-cache.md#recipe-coordinate-cache)

<a id="recipe-typed-cache"></a>
## Declare once, bind once

In these recipes, `models.Member` is your application model with a typed `ID` and an `AccessEmail() (models.DisplayEmail, error)` accessor; `models.DisplayEmail` is its string-backed presentation value.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `cache`, `clock`, `keyspace`, `cache/memory`, `model`.

A declaration owns its name, key codec and payload codec. Binding it to an application
store preserves both Go types through every operation. The [independent consumer](../../tests/fixtures/consumer/caching/profiles.go)
uses a model-owned ID and explicitly selects a getter when creating a cache snapshot:

<!-- compiled-source: tests/fixtures/consumer/caching/profiles.go#typed-cache -->
```go
// Profile is an internal cache snapshot, not an automatically exported HTTP DTO.
type Profile struct {
	Email  models.DisplayEmail
	Labels []string
}
type Profiles = cache.Cache[model.ID[models.Member], Profile]

// ProfileEntries is declared once; repeated bindings reuse its identity.
var ProfileEntries = cache.Define("member-profiles-v1", keyspace.TextKeys[model.ID[models.Member]](), cache.JSON[Profile]())

func Bind(store *cache.Store) (Profiles, error) { return ProfileEntries.Bind(store) }
```

`SaveProfile` caches a snapshot built from the member's read accessor for five minutes:

<!-- compiled-source: tests/fixtures/consumer/caching/profiles.go#cache-snapshot -->
```go
// SaveProfile explicitly selects the model's read accessor. The stored model and
// its ID remain untouched; consumers choose the representation to cache.
func SaveProfile(ctx context.Context, profiles Profiles, member models.Member) error {
	value, err := profileSnapshot(member)
	if err != nil {
		return err
	}
	return profiles.Put(ctx, member.ID, value, cache.For(5*time.Minute))
}
func profileSnapshot(member models.Member) (Profile, error) {
	email, err := member.AccessEmail()
	if err != nil {
		return Profile{}, err
	}
	return Profile{Email: email, Labels: []string{"active"}}, nil
}
```

`ReadProfile` returns the cached profile, whether it was found, and any error:

<!-- compiled-source: tests/fixtures/consumer/caching/profiles.go#read-cache -->
```go
func ReadProfile(ctx context.Context, profiles Profiles, id model.ID[models.Member]) (Profile, bool, error) {
	return profiles.Get(ctx, id)
}
```

`Put(ctx, key, value, ttl)` replaces an entry. `Add` returns `(bool, error)` and only
inserts if the entry is absent or expired. A rejected Add preserves the existing
value and its TTL. `Forget` returns whether an unexpired entry was removed. A miss
returns zero V, false, nil. A cached zero value or nil pointer still returns true;
a backend or codec failure returns an error and never publishes a partial value.

Use `cache.For(duration)` for positive expiry or `cache.Forever()` for explicit
persistence. A zero or negative duration and the zero TTL value are invalid.
TTL begins when the backend accepts a write. Expiry does not depend on the lifetime
of the request that wrote the entry.

Copies of one declaration can bind repeatedly. A separately created declaration
with the same name fails with `fault.Duplicate`, even when its Go types match.
Use a versioned family name when an incompatible cache representation changes.
Binding validates declarations without invoking codecs or performing I/O.

`caching` is the application package that declares the cache above.

Use a configured named store when selecting a separate cache authority. Resolve
it once during service construction and retain the typed view for requests:

<!-- compiled-source: tests/fixtures/consumer/developeroperations/cache.go#named-cache -->
```go
func NamedProfiles(services application.Services, name cache.StoreName) (caching.Profiles, error) {
	store, err := services.Caches.Store(name)
	if err != nil {
		return caching.Profiles{}, err
	}
	return caching.Bind(store)
}
```

[Named service configuration](named-services.md#recipe-named-services) owns default
aliases and explicit-name validation. Domain keys must come from trusted identity;
a cache hit does not replace current resource authorization. Cache explicit
snapshots rather than credentials or live persistence models.

<a id="recipe-invalidate-tags"></a>
## Typed tags and invalidation

A tag family has its own typed key. Bind it to the same store as the cache view:

<!-- compiled-source: tests/fixtures/consumer/caching/tags.go#invalidate-tag -->
```go
// MemberChanges links member-derived cache snapshots to a typed invalidation key.
var MemberChanges = cache.DefineTag("member-changes-v1", keyspace.TextKeys[model.ID[models.Member]]())

type MemberTags = cache.Tags[model.ID[models.Member]]

func BindMemberTags(store *cache.Store) (MemberTags, error) { return MemberChanges.Bind(store) }
func ForMember(profiles Profiles, tags MemberTags, id model.ID[models.Member]) (Profiles, error) {
	return profiles.WithTags(tags.For(id))
}
func InvalidateMember(ctx context.Context, tags MemberTags, id model.ID[models.Member]) error {
	return tags.Invalidate(ctx, id)
}
```

The [compiling consumer](../../tests/fixtures/consumer/caching/tags.go) and its test
show a refreshed snapshot using the model's getter while preserving stored fields.
Tags are explicit domain invalidation contracts; they do not automatically observe
SQL writes. Dispatch invalidation after a committed change when that is the intended
lifecycle. A cache failure does not roll back an already committed database write.

WithTags requires at least one bound Tag, replaces an earlier tag set, and validates
same-store ownership and adapter support without I/O. Tag ordering and duplicate
identities do not change the view's address. The configured MaxTags bounds the input
reference count before canonicalization (default 16, hard maximum 64). Key codecs
run inside each operation's context/error boundary; reference-backed keys must stay
immutable. Tags share the store's declaration-name ownership and registration limit.

`store.InvalidateTags(ctx, tagA, tagB)` invalidates all selected identities atomically.
Entries containing any selected tag become invalid. The untagged cache and different
tag sets remain separate. Counter.WithTags retains typed atomic counter operations
when the adapter implements TaggedCounterBackend.

Reads may initialize missing tag metadata with fresh random versions. Recreating
missing or evicted metadata never restores an earlier/default version.
Redis tag and namespace metadata gets a 30-day expiry that a read or write extends
only when less than 15 days, or less than the finite TTL being written, remain
(batch removal and an `Add` that finds its entry do not), so it expires no sooner
than 15 days after its last use. It never expires before a
finite tagged entry written under it. An idle expiry only turns old entries,
`Forever` entries included, into misses. Namespace rotation reuses one metadata
key, so it does not accumulate keys. Tagged data uses stable storage addresses plus
stored version fingerprints, so repeated invalidation does not create a new
persistent key per generation. Stale data is reclaimed lazily on read or replaced
at its existing key. Forever remains persistent; normal backend capacity eviction
still applies.

Writes and cleanup compare their captured tag snapshot atomically. A write crossing
invalidation or metadata eviction may return `fault.Conflict`; it does not silently
retry or overwrite/delete a newer result. Pure reads (`Get`, `GetMany`, `Exists` and
the lookups inside `Remember` and `Flexible`) never return `Conflict`: they try up to
three snapshots and otherwise report a miss. Adapters implementing
`cache.SnapshotReadBackend` (Redis) resolve metadata and read the entry in one
atomic round trip. Adapters implementing `cache.SnapshotWriteBackend` (Redis) also
resolve metadata inside each direct `Put`, `Add`, `Forget`, `Increment` and
`Expire`, so these cost one round trip and apply to the snapshot current at that
instant instead of returning `Conflict`; Remember publications keep the snapshot
they read. A Remember whose loader finished after an invalidation still returns
its loaded value to the callers that started before it, but its stale publication
is rejected and reported as a write failure, never stored. Remember coalescing
also includes the captured versions, so calls after invalidation do not join an
obsolete fill. Backend errors, corrupt tag metadata and callback failures remain
explicit errors.
Invalid TTLs and nil Remember loaders fail before tag metadata I/O.

The memory adapter charges metadata entries, physical keys, payload bytes and the
stored fingerprint to its shared entry/byte budget. A tagged write must fit its
selected metadata and payload together; it cannot evict its own tags to claim success.
Other cache pressure may evict metadata, which safely invalidates old snapshots.
These bounds cover retained storage; arbitrary allocations in codecs/loaders remain
outside the cache's control. Stable addresses avoid generation-key accumulation,
but cache eviction/retention policies still govern entries never read again.

TaggedBackend and TaggedCounterBackend are explicit adapter contracts. The memory,
null and [Redis](redis.md#typed-tags-across-redis-clients) adapters implement both;
the same typed view API works across them. Redis tag scripts require Redis 7 or newer.

<a id="recipe-invalidate-cache"></a>
## Invalidate a complete cache namespace

Call `store.Invalidate(ctx)` to invalidate every typed value, tagged view and counter
in that store's application/environment namespace, including other stores and
processes using the same authority. The [consumer example](../../tests/fixtures/consumer/caching/invalidate.go)
keeps existing handles and model/getter DTO types:

<!-- compiled-source: tests/fixtures/consumer/caching/invalidate.go#invalidate-namespace -->
```go
// InvalidateSnapshots clears this application's cache namespace across instances.
// Handles remain bound; later reads/loaders preserve their concrete model/DTO types.
func InvalidateSnapshots(ctx context.Context, store *cache.Store) error {
	return store.Invalidate(ctx)
}
```

Native memory and Redis stores automatically include one reserved namespace stamp
in every operation. No per-model registration or list of known keys is required.
This stamp is separate from application declarations and their maximum of 64 tags.
Construction remains pure; even a read may initialize missing metadata. A payload
codec failure can leave initialized metadata, but never a partially encoded payload.

Invalidation atomically replaces this one version. A write with an older snapshot
fails with `fault.Conflict` when it next accesses storage (a snapshot-write adapter
resolves the current version inside the write instead); reads re-resolve.
A loader that was already running remains owned until it exits; its stale
publication is rejected and reported (see Remember).
Calls resolving the new version use a separate local/distributed fill identity.
There is no automatic retry. Reads that completed before rotation may still return
the snapshot they already obtained; invalidation cannot recall caller-owned values.

On memory and Redis stores this performs logical invalidation, without scans or
global Redis flushes.
Application tag metadata, lease ownership, rate limits, pub/sub and other namespaces
remain intact. Payload addresses remain stable across rotations, including
`Forever` entries. Old payloads are reclaimed on access/replacement or normal
expiry/eviction; invalidation is not immediate physical erasure. Losing namespace
metadata creates a fresh version and cannot resurrect retained old payloads.

The reserved stamp and fingerprint count against memory storage limits. Even an
untagged entry must fit one metadata entry plus its payload (at least two entries).
Custom adapters implementing `TaggedBackend` receive the same automatic protection.
Adapters without tags that implement `cache.FlushBackend` (the file and PostgreSQL
stores) invalidate by physically removing the namespace's entries; a flush is not a
fence, so a fill that started earlier may still publish afterwards, and a `Remember`
called after the flush can join that fill. Other basic
`Backend` adapters support ordinary typed cache operations, but `Invalidate`
returns `fault.Invalid`; Foundry does not claim namespace invalidation for them. Counter and coordinated adapters must also implement their corresponding
tagged capability so they cannot bypass namespace protection.

The native typed-store storage layout includes the namespace stamp for both
ordinary and explicitly tagged entries. Participating framework versions must
share this layout, or they read each other's entries as misses. Direct adapter
writes bypass the typed-store invalidation contract. Redis typed stores require
Redis 7+ for the shared tag scripts and their metadata/read/cleanup permissions.

## Atomic counters

Declare a counter family when values are signed integer counts. Its key remains a
concrete Go type; amounts and results are exact `int64` values throughout the API.
The [activity-count consumer](../../tests/fixtures/consumer/caching/counters.go) uses
model-owned member IDs:

<!-- compiled-source: tests/fixtures/consumer/caching/counters.go#caching-1 -->
```go
var ProfileViews = cache.DefineCounter("profile-views-v1", keyspace.TextKeys[model.ID[models.Member]]())
```

Inputs: `ctx context.Context`, `store *cache.Store`, `memberID model.ID[models.Member]`.

<!-- compiled-source: tests/fixtures/consumer/caching/guide_operations.go#caching-1 -->
```go
counts, err := ProfileViews.Bind(store)
if err != nil {
	return 0, err
}
views, err := counts.Increment(ctx, memberID, 1, cache.For(24*time.Hour))
if err != nil {
	return 0, err
}
```

`Increment` accepts a signed delta; negative deltas subtract. `Decrement` takes a
nonnegative amount. Both return the resulting value. Missing or expired entries
start at zero and receive the supplied initial TTL. Existing counters keep their
expiry even if an increment supplies a different TTL or has a zero delta. Initial
TTL must always be valid. `Put` explicitly replaces both the value and TTL; `Add`
initializes only an absent/expired entry. `Get` returns `(int64, bool, error)` and
`Forget` removes the entry. A cached zero remains a hit.

The file backend returns a read failure when an operation needs the previous
payload and cannot read it. `Put` can explicitly replace an unreadable record.

Overflow returns an error without changing the existing value or expiry. Stored
integers use canonical decimal bytes; malformed data, fractional values and values
outside int64 fail rather than being rounded or treated as zero. A Redis key of
another type, a damaged file record and a file or PostgreSQL entry over
`MaxValueBytes` count as missing instead, and `Increment` replaces them. Counts
above 2^53 remain exact. This is cache storage, so eviction or expiry can discard
a count; use durable domain storage for accounting and
[typed rate limiting](rate-limiting.md) for atomic admission decisions.

Counters reuse cache declaration ownership, namespace encoding, cancellation,
codecs, error handling and the memory adapter's entry/LRU budget. The counter
facade exposes atomic arithmetic through the separate `CounterBackend` capability.
Binding rejects unsupported adapters; Foundry never substitutes a read/write pair
for an atomic increment. A Store must permit at least 20 value bytes to represent
the whole signed int64 range. Per-entry backend capacity can still reject writes.

The memory adapter implements this capability. Get/Put/Add/Forget and Increment
operate on the same storage under the same lock. Remote errors may hide a completed
mutation, so no automatic retry is permitted. The Redis, file, PostgreSQL and null
adapters implement the same counter capability.

## Existence, expiry and batch removal

Inputs: `ctx context.Context`, `profiles Profiles`, `memberID model.ID[models.Member]`, `memberA model.ID[models.Member]`, `memberB model.ID[models.Member]`.

The [compiling consumer](../../tests/fixtures/consumer/caching/entries.go) keeps its
model-owned keys through these operations:

<!-- compiled-source: tests/fixtures/consumer/caching/guide_operations.go#caching-2 -->
```go
exists, err := profiles.Exists(ctx, memberID)
if err != nil {
	return err
}
changed, err := profiles.Expire(ctx, memberID, cache.For(time.Hour))
if err != nil {
	return err
}
removed, err := profiles.ForgetMany(ctx, memberA, memberB, memberA)
if err != nil {
	return err
}
```

`Exists` returns `(bool, error)` without decoding or copying the value. A current
nil/zero/empty value is present. The adapter still validates its storage envelope
and size limit; application codec validation and `Config.MaxValueBytes` decode
limits belong to `Get`. Existence is an observation, not a reservation: a later
read can miss after expiry/invalidation or fail its own decoding checks.

`Expire` updates a live entry's expiry without replacing its bytes or running its
codec. The file backend returns a read failure if it cannot read that entry.
`cache.Forever()` removes expiry. True means a current entry accepted the
requested TTL, including when it was already persistent. Missing, expired or
invalidated entries return false. A zero/negative TTL fails before I/O; use Forget
for deletion. Later counter increments retain this updated expiry. Memory uses its
injected clock; Redis rounds positive durations up to milliseconds as for Put.

`ForgetMany` returns `(uint64, error)` and removes one complete batch atomically.
Keys retain the declared Go type. Input count is checked before key encoding or
deduplication: `Config.MaxBatchEntries` defaults to 64 and cannot exceed 256.
All keys must encode successfully before metadata I/O. Duplicate physical addresses
count once; missing/expired/invalidated entries count zero. An empty batch checks
the handle and context but does not call the backend.

One namespace/application-tag snapshot covers the whole batch. Native adapters
validate every snapshot and storage envelope before deleting any live entry.
A superseded snapshot fails the batch and preserves live entries. An unusable
entry is removed as a miss, and the batch succeeds. Redis validates and removes the
batch in one script with one exact DEL. A lost reply may hide an applied deletion.
Callers receive zero and an error when the deletion count is unknown.

Counter exposes the same three methods with its concrete key type. WithTags views
retain these APIs and their namespace protection. No payload codec or model getter
runs during entry inspection, expiry changes or removal; cached DTOs keep the
getter values selected when they were created.

These methods borrow focused `EntryBackend`/`BatchBackend` capabilities and their
snapshot-aware `TaggedEntryBackend`/`TaggedBatchBackend` counterparts. Unsupported
adapters return `fault.Invalid`; Foundry does not emulate them with a Get/Put loop.
The file and PostgreSQL stores support `Exists` and `Expire`, but not `ForgetMany`
or tags.
Batch adapters accept canonical, same-namespace keys and validate the shared hard
bound. Tagged batches require identical exact stamps for all selected entries.
A Store operation owns key/adapter callbacks until they actually return, including
cancellation and panic/Goexit handling. Keys backed by mutable references must stay
unchanged while the operation runs.

`GetMany(ctx, keys...)` returns `([]cache.Lookup[V], error)` in input order; a
repeated key repeats its result and each `Lookup` decodes its own copy. `Found`
distinguishes a miss from a stored zero value. The same `MaxBatchEntries` bound
applies and one namespace/tag snapshot covers the batch; a snapshot replaced by a
concurrent invalidation is re-resolved like `Get` and otherwise every key is a
miss. Adapters implementing `cache.BatchReadBackend`/`TaggedBatchReadBackend`
(memory, Redis and null) read the whole batch in one operation (one Redis script);
other adapters read each distinct key in turn. Missing, expired, over-bound and
unusable entries are misses. `Pull(ctx, key)` reads and then forgets one entry. It
is not atomic: a concurrent writer can replace the value between the read and the
removal, so use it for single-consumer values such as one-time notices.

`PutMany(ctx, ttl, entries...)` writes up to `MaxBatchEntries` typed
`cache.Entry[K, V]{Key, Value}` pairs with one TTL. Every key and value is encoded
before the first write, so a codec failure writes nothing. Entries are then written
in input order under one snapshot (Redis instead resolves the current snapshot
inside each write), and a repeated key keeps its last value. The batch
is not atomic, the first failure stops the remaining writes and earlier entries
stay stored. `Config.Timeout` bounds the whole batch and no write is retried.

As with Forget, an overlapping Remember may later repopulate removed entries.
Use tag or namespace invalidation when old fills must be rejected. Batch atomicity
does not make cache changes part of a database transaction or recall values that
callers have already read. General Redis hash/set/data-key operations use the separate
[typed data API](redis-data.md); these adapter methods target Foundry cache envelopes.

## Load on a miss with Remember

`Remember` returns `(V, error)`. A hit skips the loader. On a miss, the caller that
wins the store's fill registration supplies the loader, context and TTL. Concurrent
followers for that key wait for the same serialized result; each caller decodes
its own snapshot, including the owner. A loader returning zero or nil is cacheable.

Inputs: `ctx context.Context`, `profiles Profiles`, `memberID model.ID[models.Member]`, `loadMember func(context.Context, model.ID[models.Member]) (models.Member, error)`.

<!-- compiled-source: tests/fixtures/consumer/caching/guide_operations.go#caching-3 -->
```go
profile, err := profiles.Remember(ctx, memberID, cache.For(5*time.Minute),
	func(ctx context.Context) (Profile, error) {
		member, err := loadMember(ctx, memberID)
		if err != nil {
			return Profile{}, err
		}
		email, err := member.AccessEmail()
		if err != nil {
			return Profile{}, err
		}
		return Profile{Email: email}, nil
	})
if err != nil {
	return Profile{}, err
}
```

The [compiling consumer](../../tests/fixtures/consumer/caching/profiles.go) shows
this model-to-snapshot mapping with a typed loader. Foundry owns cache operations
and coalescing; the application supplies its domain lookup. The loader must be
non-nil and TTL valid even when the entry already exists.

A new fill rechecks storage before running the loader. Failed reads, loaders and
encoding remain errors. There is no implicit retry. Loader failure reaches existing
followers; a later call can attempt a fresh fill. Decoding failures never return
partial values. Each caller decodes separately, so a decoder failure is local to
that caller.

A failed publication of a successfully loaded value does **not** fail the call:
the owner and its followers receive the value, the write is not retried, and the
failure is counted (`Stats().WriteFailures`) and logged through `cache.WithLogger`
with the cache family and a redacted diagnostic (never keys, values or error text).
Application assembly passes its configured logger automatically. A failed remote
write might still have been applied.

The coalesced loader runs in a fill owned by the store, under a context that keeps the
caller's values but not its cancellation. Canceling any caller, owner or follower,
only ends that caller's wait; the fill finishes for everyone else and keeps its
`MaxFills` slot until the loader actually exits. If a loader fails only because it
ignored its supplied context and waited on the owner's own ended request context,
followers elect a new owner (up to three attempts) instead of inheriting the
owner's cancellation. `Config.LoadTimeout` (default 30 seconds) bounds each loader.
`cache.WithLoadTimeout(d)` replaces that timeout for one call and accepts any
positive duration up to `cache.MaxLoadTimeout` (24 hours).
`Config.Timeout` bounds each backend step (read, publish, metadata) and every
other operation, but never caps a loader.

`Config.MaxFills` bounds active coalesced fills across the store; `MaxFillWaiters`
bounds the followers for each fill. Defaults are 128 fills and 256 followers per
fill. When `MaxFills` is exhausted a new miss loads directly under the caller's
context without coalescing. A full `MaxFillWaiters` returns retryable `fault.Overloaded`
(HTTP 503 with `Retry-After`). Finished fills and canceled followers release their
slots. These limits bound active registry state, not arbitrary allocations in
loaders or values retained by callers after return.

Nested loads must propagate the provided callback context. Detected self or ancestor
fill cycles return `fault.Cycle`; dependency cycles across unrelated contexts are
not inferred. Do not wait recursively on your own key using a background context.

With an ordinary Store, coalescing is scoped to that Store. Distinct stores or processes can load the same
key concurrently. `Remember` is not transactional with `Put` or `Forget`: an
in-flight fill may overwrite a concurrent write or repopulate a forgotten entry.
Use it for cacheable snapshots whose concurrency semantics permit that behavior.
Use [NewCoordinatedStore](distributed-cache.md) to add distributed lease ownership
and atomic conditional publication.

### Stale-while-revalidate with Flexible

Inputs: `ctx context.Context`, `profiles Profiles`, `memberID model.ID[models.Member]`, `loadProfile func(context.Context) (Profile, error)`.

`Flexible(ctx, key, fresh, stale, loader, options...)` is `Remember` that keeps
serving an aging value while it is refreshed:

<!-- compiled-source: tests/fixtures/consumer/caching/guide_operations.go#caching-4 -->
```go
profile, err := profiles.Flexible(ctx, memberID, time.Minute, 10*time.Minute, loadProfile)
if err != nil {
	return Profile{}, err
}
```

The [consumer's `FlexibleProfile`](../../tests/fixtures/consumer/caching/profiles.go)
wraps this with its own model loader.

A value with a live freshness marker is returned as is. A value without the
marker is returned immediately. The store requests a background refresh unless
a fill for that key already owns it, a fill limit is reached, or a cycle is
detected. The refresh keeps the caller's context values but not its cancellation,
is bounded by `LoadTimeout`, and its failure is logged (`cache.WithLogger`).
On a coordinated store, a refresh that ends only because another instance holds
the fill lease is not a failure and is not logged. The next stale read can try
again. A missing or expired value is loaded like
`Remember` and stored for `fresh+stale`. Freshness is a reserved marker entry
written after the value with TTL `fresh`. Both entries use the same batch read
path, including its per-key fallback for adapters without batch reads.
Invalidation covers both. The marker is an ordinary
stored entry, so it counts toward adapter capacity (`max_entries`/`max_bytes` of
file and PostgreSQL stores, the memory budget and Redis memory). The value remains
an ordinary entry of the family (`Get`, `Forget` and invalidation apply). `Put`,
`PutMany`, `Add`, `Increment` and `Expire` leave the marker unchanged: a value
written while a marker lives counts as fresh until that marker expires, and one
written without a marker is served stale and refreshed by the next `Flexible`.

### Request memoization

`cache.WithMemo(ctx)` returns a context whose typed reads are memoized for its
lifetime, typically one request. The first `Get`, `GetMany`, `Exists` or
`Remember` of a key reads the store; later reads of that key through the same
context return the memoized result without I/O, even if another request or process
has changed the entry since. An `Exists` that finds the key records nothing; only
its misses are memoized. `Pull` always reads the store and drops the key's
memoized results. `Remember` still consults the store after a memoized miss
because a fill needs its snapshot. Writes through the context (`Put`,
`PutMany`, `Add`, `Forget`, `ForgetMany`, counter `Increment`, `Expire`) forget
the key's memoized results, and `Store.Invalidate`/`InvalidateTags` through it
forget the whole store's. An invalidation also prevents reads already in flight
from recording their results in the memo. A memo records at most
`cache.MaxMemoEntries` (256) results and `cache.MaxMemoBytes` (1 MiB) of payload.
Further reads are not memoized. Each result still decodes its own copy. `Flexible`
is not memoized.

## Store and memory adapter

Application assembly creates the backend and store. Domain services receive their
bound typed cache; they do not format storage keys or serialize payloads.

The application retains `store` and its `backend`; after all cache users stop, its shutdown closes `store` and then `backend` with `Close(ctx)`. Setup failure closes the backend immediately.

<!-- compiled-source: tests/fixtures/consumer/caching/guide_operations.go#caching-5 -->
```go
backend, err := memory.New(memory.DefaultConfig(), clock.System{})
if err != nil {
	return nil, nil, err
}
store, err := cache.NewStore(backend, cache.DefaultConfig(keyspace.Namespace{
	Application: "shop",
	Environment: "development",
}))
if err != nil {
	return nil, nil, errors.Join(err, backend.Close(context.Background()))
}
```

`store.Stats()` returns lock-free totals since construction: hits and misses of
`Get`, `GetMany`, `Remember` and `Flexible`; successful `Put`, `PutMany`, `Add` and
fill publications (`Increment` is not counted); failed fill and freshness-marker
publications; loader runs, coalesced followers, uncoalesced loads and snapshot
re-resolutions. Optional collaborators are passed at construction, for example
`cache.NewStore(backend, config, cache.WithLogger(logger))`.

`cache.WithObserver(func(ctx context.Context, event cache.Event))` receives every
completed typed call synchronously for metrics or tracing: the declaration name
(`Family`, empty for `Invalidate` and `InvalidateTags`), the `Operation` (its
`String` is a stable label such as `get_many`), key `Hits`/`Misses` of reads,
`Loaded` and `Unpublished` for Remember and Flexible misses, `Stale` for a
Flexible value served without a live freshness marker, the `Duration` and, on
failure, the framework fault `Code`. Keys, values and error text are never
exposed. The observer must be fast and must not use the cache; a panic is
contained and never changes the result. A call refused up front (invalid TTL,
loader, option, `Flexible` duration, negative `Decrement` or tag set, and
`Remember` or `Flexible` on a closed store) is not reported. One observer is
allowed per Store.

`cache/null` is a backend that retains nothing. Reads miss, valid writes store
nothing, and `Remember` loads on a miss. It supports tags, counters, entry
inspection and batches, so configured applications can select the `null` driver
without changing declarations.

The caller owns backend lifecycle and eventually calls `backend.Close(ctx)` after
its use. The store borrows the cache capability, so constructing or binding another
store does not close a shared adapter. `store.Close(ctx)` must run first: it
rejects new operations with `fault.Closed`, cancels the contexts of the store's
running fills (every Remember loader, uncoalesced loads included, and Flexible
background refreshes) and waits until they have exited, bounded by `ctx`;
`store.Done()` closes once they have. Cancellation reaches the backend through
the fill context. A write that reached the backend may still take effect.
When a configured application starts, its cache providers register shutdown
cleanup. Shutdown drains each registered store before its backend, lease manager,
or database closes. If you shut down an application before starting it, shutdown
can finish while a cache refresh begun after `Build` is still running.
Memory construction starts no goroutines.
Close serializes with backend operations, rejects future access and releases the
entry map. It does not manage application callbacks that already hold copied data.
[Redis provider registration](redis.md#application-ownership) integrates connection
ownership with application startup and shutdown.

Memory limits include entry count and the sum of physical-key/payload bytes.
Map/list overhead is bounded by entry count; Stats.Bytes is not process RSS.
Expired entries are reclaimed lazily, earliest deadline first from an expiry heap
(no whole-table sweep), before live entries are evicted for capacity. Reads
(`Get`, tagged reads, batch reads, `Exists` and tag resolution of existing
metadata) share a read lock and do not reorder storage: they mark the entry as
referenced, and capacity eviction gives a referenced entry a second chance
(recency order, approximately LRU) instead of removing it. An expired or obsolete
entry a read meets is a miss that the read then reclaims under the exclusive
lock. Hits copy their bytes after releasing the lock. Writes, expiry changes,
counters and tag creation or invalidation take the exclusive lock. An entry that
cannot fit the total byte budget is rejected before replacing existing data.
During a tagged write, eviction preserves the entry's tag metadata. If the
entry and its tag metadata exceed the entry or byte budget together, the backend
rejects the write before replacing the live value.
Successful capacity eviction is normal cache behavior.

Inject `testkit.NewClock` for deterministic expiry, including exact TTL boundaries.
Request deadlines remain real context deadlines. Supply a concurrent-safe clock
whose Now method returns promptly and does not reenter this backend.

## Namespaces, keys and codecs

The application, environment and family are part of every physical key. Each
namespace/family component is 1–128 ASCII letters, digits, dots, underscores or
hyphens. Logical key text is hashed after validation; storage addresses do not
contain raw logical keys such as email addresses. Hashing is an address format, not
encryption. A logical key must be non-empty UTF-8 without control characters.
Custom key codecs must be deterministic and distinguish different semantic keys.
The store applies its configured key bound before hashing.

Built-ins include StringKeys for named strings, SignedKeys and UnsignedKeys for
exact integer IDs, and TextKeys for types implementing encoding.TextMarshaler,
including Foundry's model.ID. keyspace.NewCodec is an explicit custom encoding boundary.
Applications use their key type; the exported EntryKey type and Backend interfaces
are for adapter authors and focused test transports.

JSON follows Go's encoding/json rules, preserves dynamic numbers as json.Number,
and rejects trailing documents. It creates internal cache snapshots without declaring
HTTP response schemas. Model getters remain explicit: caching a stored model does
not automatically run its presentation accessors. The consumer's Profile.Email uses
a getter-specific named type, so assigning the raw string field fails compilation.

NewCodec accepts typed encode/decode functions for other formats. Callbacks must be
concurrent-safe, leave input values unchanged and return owned results. Buffers are
copied at adapter boundaries. MaxValueBytes bounds serialized values before writes
and before decode; it does not bound arbitrary allocations performed inside a custom
codec or Go's JSON encoder. The configured operation timeout reaches backend I/O.
Cooperative callbacks must return; Foundry waits for their exit, including failure,
so a timeout never abandons an owned codec goroutine.

## Failure and verification boundaries

Errors preserve context and original cause identity for errors.Is/errors.As while
normal formatting hides codec/backend payloads. The safe cache wrapper keeps the
cause's framework classification: an `Overloaded`, `Invalid`, `Timeout`, `Closed`
or `Conflict` cause is reported with that code (not `Internal`), so HTTP maps
capacity exhaustion to 503. A stored value larger than the current `MaxValueBytes`
(written under an earlier, larger bound) or a Redis entry of the wrong type or
shape is a miss that a later write replaces and `Forget` removes. Panic and runtime.Goexit become
safe callback failures. A failed mutating remote operation may have reached its
backend; the cache facade performs no automatic retry and does not promise rollback.
Consumers decide explicitly whether a cache error permits a domain fallback.

Behavior tests cover missing/zero/nil values, copy ownership, integer precision,
codec errors/panic/Goexit, corruption, cancellation, duplicate declarations, namespace
separation, exact expiry, atomic Add, LRU/byte limits and close behavior. Remember
adds deterministic concurrent-fill, cancellation, capacity, recursion, snapshot
ownership and loader/backend/codec failure tests with Go's testing/synctest. Consumer
compiler tests reject wrong ID owners, payloads, TTLs, codecs, raw backend keys and
raw values assigned to getter-specific fields. Counter cases also reject unrelated
model IDs, floating-point deltas and string values. An arbitrary-precision fuzz
oracle checks exact arithmetic and overflow boundaries. Actual gopls probes check the bound
model/value signatures and definitions.

