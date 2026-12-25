# Redis connections and typed caching

Foundry owns a standalone Redis connection pool through `redis.Client`. Applications
keep using the [typed cache API](caching.md): model-specific keys, concrete values,
explicit TTLs and typed counters. The vendor client remains private; advanced
capabilities use the explicit [scoped command boundary](redis-commands.md).

<a id="agent-entry"></a>
## Agent entry

- [Declare stores and inspect their keys](#recipe-credential-stores)
- [Bind password lockout](login-lockout.md#recipe-password-lockout)

<a id="recipe-credential-stores"></a>
## Inspect configured Redis key permissions

`infrastructure.Plan.RedisKeys()` returns the resolved Redis address requirements
without opening pools, retrieving credentials, or connecting to services.
`application.Builder.RedisKeys()` provides the same inspection before `Build`.
Both return owned `[]infrastructure.RedisConnectionInventory` snapshots, sorted
by connection name and then by exact prefix, with duplicates removed.

Each connection has separate `Keys` and `Channels` slices. Each entry contains a
typed feature, the application/environment namespace, the physical format version
and the exact prefix. Connection hosts, URLs, usernames and passwords are absent.
Memory stores, other non-Redis stores and unused Redis connections add nothing.

The inventory covers configured jobs, coordination leases, named caches,
cache namespace-generation metadata, distributed fill leases, realtime state,
pub/sub channels, and the rate-limit and lockout stores that settings configure or
the application declares. Scheduler cursors share the coordination lease prefix.
Maintenance and other cache-backed features use their selected cache's prefixes.
Explicit namespace overrides retain their configured application and environment.

`Profile` is the application's cache snapshot DTO.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `cache`, `foundation`, the root package `github.com/weiloon1234/Foundry-Go` as `foundry`, `infrastructure`, `keyspace`, `auth/lockout`, `model`, `ratelimit`, `redis`, `secret`.

Declare application rate-limit and credential-protection stores alongside the
application settings so construction and inspection use the same declarations:

<!-- compiled-source: tests/fixtures/consumer/authenticating/credential_stores.go#credential-stores -->
```go
var CredentialLimitsKey = foundation.NewKey[*ratelimit.Store]("credentials.limits")
var CredentialProtectionKey = foundation.NewKey[*lockout.Store]("credentials.protection")

func CredentialStores(connection redis.ConnectionName) application.Option {
	return application.WithRedisStores(
		infrastructure.RedisRateLimitStore(CredentialLimitsKey, connection, ratelimit.DefaultConfig(keyspace.Namespace{})),
		infrastructure.RedisLockoutStore(CredentialProtectionKey, connection, lockout.DefaultConfig(keyspace.Namespace{})),
	)
}
```

`CredentialStoreInventory` returns the application's whole Redis inventory with
these stores declared, so their keys appear under the selected connection:

<!-- compiled-source: tests/fixtures/consumer/authenticating/credential_stores.go#credential-store-inventory -->
```go
func CredentialStoreInventory(settings application.Settings, connection redis.ConnectionName) ([]infrastructure.RedisConnectionInventory, error) {
	return application.New(settings, CredentialStores(connection)).RedisKeys()
}
```

Enable these declarations only with their consuming feature and configured Redis
connection. Reuse the typed keys across actors. Configured assembly owns store
construction and cleanup.

The store constructors accept concrete `foundation.Key[*ratelimit.Store]` and
`foundation.Key[*lockout.Store]` keys. Key names follow named-service syntax.
A zero namespace selects the application's base namespace; a nonzero namespace
is an explicit override. An empty Redis connection selects the configured default.
Unknown connections, invalid configurations and duplicate service keys fail
inspection and build before resources open. The stores borrow the selected pool.
During bootstrap, resolve these keys and bind the existing typed rate-limit or
lockout declarations. Direct plan users pass the same declarations through
`infrastructure.WithRedisStores` to `infrastructure.Configure`.

`application.RedisKeysCommand("redis.keys", builder)` returns a standard CLI
declaration with text output and `--json`. Register it in a service-free registry,
parse the invocation and run it before application build/start, as with
`application.AboutCommand`. The command captures its own inventory snapshot.
An application run through the `console` package has the built-in `redis:keys`
command, which prints the inventory as JSON.

For each connection, deployment tooling can turn each `Keys` prefix into
`~` + prefix + `*`. For example, `foundry:jobs:v1:shop.jobs.delivery:production:`
becomes `~foundry:jobs:v1:shop.jobs.delivery:production:*`. Every component before
the final colon is literal and validated to exclude glob metacharacters.
Do not replace feature, application, child namespace or environment with `*`:
Redis glob wildcards match colons too. Reset previous key permissions before
installing the exact grants. Command permissions remain a separate deployment
policy.

Channels are not Redis keys. Keep `resetchannels` when pub/sub is unused; only
applications that need pub/sub or distributed realtime should grant the separate
`Channels` prefixes with `&` + prefix + `*`. Redis database numbers do not isolate
channels.

The inventory describes configured declarations. It cannot inspect arbitrary
provider callbacks, manually constructed stores, or raw Redis commands. Migrate
manual rate-limit and lockout stores to these declarations before treating the
inventory as complete for an application. Explicit raw/data consumers still own
their separately declared deployment policy.

## Application ownership

The assembly owner keeps the returned application and cache handle alive for its callers, then calls `app.Shutdown(ctx)` after those callers stop.

`mutatorqueries.Member` is the application model keyed by `model.ID[mutatorqueries.Member]`; `Profile` is an explicitly selected cache snapshot with `Email mutatorqueries.DisplayEmail` and `Labels []string`, where `DisplayEmail` is string-backed. `Profiles` aliases `cache.Cache[model.ID[mutatorqueries.Member], Profile]`; `ProfileEntries` is a `cache.Declaration` made with `cache.Define`, `keyspace.TextKeys[model.ID[mutatorqueries.Member]]()`, and `cache.JSON[Profile]()`.

The application owns `mutatorqueries.Member` and any generated tables or identities used below.

Inputs: `ctx context.Context`, `password string`, `ProfileEntries cache.Declaration[model.ID[mutatorqueries.Member], Profile]`.

<!-- compiled-source: tests/fixtures/consumer/caching/guide_redis.go#redis-1 -->
```go
var RedisConnection = foundation.NewKey[*redis.Client]("app.redis")
config := redis.DefaultConfig()
config.Host = "redis.example.test"
config.User = "application"
config.Password = secret.New(password)

app, err := foundry.New().Register(
	redis.Module("app.redis", RedisConnection, config),
).Build(ctx)
if err != nil {
	return nil, Profiles{}, err
}
ready := false
defer func() {
	if !ready {
		app.Shutdown(context.Background())
	}
}()
// Start when the assembled application is ready; normal kernel execution shares
// the application's lifecycle. Module installs cleanup before its health probe.
if err := app.Start(ctx); err != nil {
	return nil, Profiles{}, err
}
client, err := foundation.Resolve(app.Services(), RedisConnection)
if err != nil {
	return nil, Profiles{}, err
}
store, err := cache.NewStore(client, cache.DefaultConfig(keyspace.Namespace{
	Application: "example", Environment: "production",
}))
if err != nil {
	return nil, Profiles{}, err
}
profiles, err := ProfileEntries.Bind(store)
if err != nil {
	return nil, Profiles{}, err
}
ready = true
```

The [independent consumer](../../tests/fixtures/consumer/caching/redis.go) uses the
same `Profiles` handle and getter-based snapshots as its memory configuration.
An application's domain services receive their bound handles through ordinary
constructors. They do not assemble Redis commands or physical cache keys.

`Build`, `redis.Prepare` and cache binding perform no network I/O. The module starts
a fresh client for each application. `Start` checks the connection, and waits up to
`StartupTimeout` for a server that is away; a failed start is terminal for that
instance. Concurrent callers can cancel their own wait.
`redis.Open` is the standalone convenience constructor and closes resources on
startup failure. Direct owners call `Close`; applications use `app.Shutdown`.

Shutdown rejects new operations, retains ownership of in-flight commands, then
closes connections. A canceled `Close` caller stops waiting while cleanup continues.
`Done` closes only after cleanup finishes. `Stats` exposes connection counts,
operation owners and readiness without exposing credentials or the vendor client.

## When Redis is away or restarts

`StartupTimeout` (default 15 seconds, `startup_timeout` of the configured
connection) lets a process start before Redis does. `Start` repeats its check while
Redis is not reachable, closes the connection or still loads its data. The delay
starts at 100 ms and doubles up to 2 s, each check is bounded by `ConnectTimeout`,
and the application logs `Redis startup retry` and `Redis startup ready`. Refused
credentials, a refused certificate and a missing permission fail at once. Zero makes
one attempt.

After a restart of Redis the client replaces each idle connection before it sends a
command on it. A command that was already sent when the connection broke fails, and is
never sent a second time.

The error and the log name the cause with a fixed text: Redis is not reachable, has no
free memory, cannot save to disk, still loads its data, is read-only, requires
credentials or refused them, refused a command or key for which the user lacks a
permission, has no database with the selected number, has no free client slot, closed
the connection, or has a certificate that was not accepted. The reply of the server is
never part of it.

## Explicit connection settings

`DefaultConfig` enables verified TLS with TLS 1.2 or newer. Set `Host` explicitly;
there is no environment, URL, credential-file or plaintext fallback. Local development
can explicitly use `config.TLS = redis.DisableTLS`. Credentials use `secret.String`.
Custom TLS configuration is snapshotted; certificate/key objects must remain immutable.
`Host` is a name or an address without a port or brackets, and a `User` other
than `default` requires a `Password`.

`MaxConnections` caps the pool (default 64, comparable to go-redis's 10 per CPU
on a typical host, but fixed so validation is deterministic). `MaxOperations`
(default 1024) also bounds commands waiting for a connection. A burst beyond it
queues in FIFO order for at most the operation timeout (capped at five seconds)
and the caller's deadline, then returns retryable `fault.Overloaded`, which HTTP
maps to 503 with `Retry-After`. `Close` stops queued callers with `fault.Closed`.
An admitted command that waits for a free pooled connection until `PoolTimeout`
ends returns `fault.Overloaded` and does not run. That wait also counts against
`OperationTimeout`: unless `PoolTimeout` is shorter (by default they are equal),
the operation deadline ends it first, with `context.DeadlineExceeded`.
The per-command admission path uses atomics and a semaphore rather than a shared
client mutex. The application-wide `Redis.MaxConnections` budget defaults to 1024.
Each configured Redis connection is charged its `MaxConnections` plus its
`MaxSubscriptions` against it.
A command whose reply arrived is a success even if its deadline expires
immediately afterwards. Connection, operation and pool wait timeouts must be positive. Context deadlines can shorten them. Cancellation
before acquisition is checked immediately. Cancellation during socket I/O can wait
until its existing socket deadline; the command keeps its owner until it exits.

The adapter targets standalone Redis using RESP2. Cluster/Sentinel routing,
client-side caching and automatic pipelining are not provided. Each cache namespace
must be unique to its application/environment. Redis persistence and eviction remain
server deployment decisions; this adapter does not change them or silently fall
back to local memory.

## Cache semantics and provider differences

`Get` distinguishes absence from present empty bytes. `Add` is atomic and preserves
an existing entry's TTL. `Put` replaces its TTL; `Forever` explicitly persists the
entry. Positive finite TTLs round up to milliseconds, so a nanosecond never becomes
an accidental persistent entry. These choices follow Redis's [SET expiry semantics](https://redis.io/docs/latest/commands/set/).

Counters use Redis signed integer arithmetic. Results return as decimal bytes,
which preserves values above 2^53. Existing counters retain their TTL; missing
counters start at zero and receive the caller's initial TTL. Overflow and corrupt
counter values fail without changing the stored value. An entry of another Redis
type counts as missing, and `Increment` replaces it.

Reads check the stored type and byte length on the server before returning the
payload. Set `redis.Config.MaxValueBytes` to cover the bound used by `cache.Config`.
The Redis bound also protects callers using the adapter boundary directly. An
entry of the wrong type or shape, or larger than the current bound (for example
written before the bound was lowered), is a miss. `Put` and `Add` replace it.
`Forget` removes it (reporting false), and batch removal deletes it without
counting it as live. An oversized or non-canonical counter string fails
`Increment` with `fault.Invalid` and remains unchanged. This
bounds ordinary stored-value replies; it does not bound allocations caused by a
malicious server sending invalid RESP frames.

A single bounded Lua operation combines validation and mutation. It is sent with
`EVALSHA`; only a `NOSCRIPT` reply (which proves the script did not run) uploads the
source, and there is no automatic command retry. A lost reply
means the mutation may already have happened; the returned error does not imply
rollback. Other clients cannot interleave commands inside the script, as described
in Redis's [Lua execution contract](https://redis.io/docs/latest/develop/programmability/eval-intro/).

## Entry inspection, expiry and atomic batches

The typed cache/Counter `Exists`, `Expire` and `ForgetMany` methods work through this
adapter without application Redis commands. The [cache entry guide](caching.md#existence-expiry-and-batch-removal)
owns the common result, cancellation, bounds and snapshot contracts.

Redis existence checks read the type/length/fingerprint without transferring the
payload. Expiry uses PEXPIRE or PERSIST with the same positive-millisecond rounding
as Put; it preserves bytes, following Redis's [expiry semantics](https://redis.io/docs/latest/commands/expire/).
Foundry reports true for any current entry accepting the TTL, including an already
persistent entry when Forever is requested.

Batch removal validates all selected envelopes and the shared snapshot before one
exact [DEL](https://redis.io/docs/latest/commands/del/). Invalid later keys cannot
partially remove earlier live entries. Counts exclude obsolete tagged payloads;
metadata is retained. The single bounded command is sent once, with no implicit
retry on an uncertain reply. These operations use cache EntryKey/TaggedKey and
private cache envelopes; they are not general-purpose hash/set accessors.

## Namespace invalidation

`store.Invalidate(ctx)` uses the same version/snapshot machinery as typed tags.
All native typed-store entries automatically include a reserved namespace stamp;
plain views, tagged views, counters and coordinated fills share its invalidation.
Only that metadata address is rotated. No key discovery, global flush or Redis
configuration change is performed. Existing application tags and other features
retain their own control metadata. See [cache namespace semantics](caching.md#invalidate-a-complete-cache-namespace)
for ownership, retention, memory costs and adapter compatibility.

Typed stores require Redis 7+ because even untagged cache operations use the shared
tag scripts and their permission preflight. The direct serialized adapter methods
remain separate lower-level contracts. A failed invalidation acknowledgement can
hide an applied rotation; the command is never retried automatically.

## Typed tags across Redis clients

`Profiles` is the application's alias for
`cache.Cache[model.ID[Member], Profile]`, as declared by its
[cache owner](../../tests/fixtures/consumer/caching/profiles.go). It retains a
concrete model key and snapshot type; the `profiles` parameter is that bound cache.

Inputs: `ctx context.Context`, `store *cache.Store`, `profiles Profiles`, `member mutatorqueries.Member`, `loadProfile func(context.Context) (Profile, error)`, `MemberChanges cache.TagDeclaration[model.ID[mutatorqueries.Member]]`.

Bind the same tag declarations used with memory to the Redis-backed Store:

<!-- compiled-source: tests/fixtures/consumer/caching/guide_redis.go#redis-2 -->
```go
tags, err := MemberChanges.Bind(store)
if err != nil {
	return err
}
view, err := profiles.WithTags(tags.For(member.ID))
if err != nil {
	return err
}
profile, err := view.Remember(ctx, member.ID, cache.For(5*time.Minute), loadProfile)
if err != nil {
	return err
}
// After the corresponding domain change has committed:
err = tags.Invalidate(ctx, member.ID)
if err != nil {
	return err
}
```

Use [the existing typed tag consumer](../../tests/fixtures/consumer/caching/tags.go)
with [RedisStore](../../tests/fixtures/consumer/caching/redis.go). It uses the same
model-owned key, getter-specific profile value and `WithTags` API. Each process
uses the same declarations and namespace; it owns its own connection pool.

Redis implements `TaggedBackend` and `TaggedCounterBackend`. Tag operations require
Redis 7 or newer for [script permission checks](https://redis.io/docs/latest/develop/interact/programmability/lua-api/#redisacl_check_cmdcommand-arg).
An unavailable script capability fails before creating metadata. Integration tests
cover only the local Redis service; Cluster/Sentinel routing
remains outside this adapter.

Missing metadata receives a fresh random version in a versioned wire envelope;
corrupt metadata fails with `fault.Invalid` and is never overwritten. Typed reads use one script (`SnapshotReadBackend`) that resolves or
creates the namespace/tag versions and reads the tagged hash in the same atomic
round trip; obsolete, over-bound or malformed payloads are misses. Reads reclaim
only obsolete (another snapshot) or malformed payloads; a current payload that
merely exceeds this process's bound is left in place, so processes configured with
different `MaxValueBytes` never delete each other's valid entries.
Direct typed writes (`Put`, `Add`, `Forget`, `Increment`, `Expire`) use the tagged
script's resolve mode (`SnapshotWriteBackend`): it resolves or creates the versions
and mutates the payload in the same script, so each costs one round trip.
Tagged payloads store the concatenated snapshot versions (16 bytes per tag plus the
namespace stamp) as their fingerprint so the script can compare them server-side.
All selected metadata is validated before a single atomic replacement publishes an
invalidation set. Corruption in a later tag cannot partially rotate earlier tags.
The backend checks every snapshot again in the same script as the data operation.
Missing or changed versions return `fault.Conflict`, preventing an older loader,
writer or cleanup operation from replacing/deleting a newer cached value.

Tagged payload addresses stay stable across invalidations. Their Redis hashes hold
one fingerprint and one value, without accumulating generation keys or fields.
An older fingerprint is a miss; cleanup occurs only under a current tag snapshot.
Obsolete payloads are not decoded, including when a new counter replaces an older
non-counter value. Current payload type/shape/byte limits are checked before reads.
Counters use `HINCRBY` and return exact decimal bytes, retaining existing expiry.

A tagged Put/Add preflights both the data write and expiry permissions before any
mutation. Get can initialize missing metadata and remove obsolete data, so tag
read access also needs the corresponding metadata/cleanup command permissions.
ACL denials, corruption and stale snapshots preserve live data. Transport and
unexpected server failures retain the ordinary uncertain-write contract; Lua does
not provide rollback after a runtime error.

Metadata gets a 30-day expiry. Reads and writes extend it when less than half
that period remains (batch removal and an `Add` that finds its entry do not
extend it), so it expires after 15 to 30 days without use, or later under a
longer entry TTL. A finite tagged write also extends it whenever the entry would
outlive it, so metadata never expires before a finite entry that depends on it. Metadata without a TTL receives one on first
use. Expired metadata is recreated with a fresh version, so an idle expiry turns
old entries into misses without resurrecting them. A `Forever` payload therefore
becomes a miss when one of its metadata keys (its tags and the store's namespace
stamp, which other entries can share) expires this way, and is reclaimed on its
next access or replacement. Namespace rotation rewrites one metadata key in place and never
accumulates keys; stale payloads are reclaimed on access, replacement or their
own expiry. Redis server memory/eviction policy governs
total retained keys and bytes; Foundry bounds each operation, tag set and value.
Restoring server state or losing accepted writes during failover remains a Redis
durability concern. Cache tags do not claim crash-durable domain events.

Ordinary stores coalesce Remember locally. [Coordinated stores](distributed-cache.md)
add distributed fill ownership and atomic publication. Typed leases, rate limiting,
pub/sub, namespace invalidation, [typed data](redis-data.md) and
[scoped commands](redis-commands.md) build on the same client.

## Verification

Run the Redis suite against an explicitly selected local service:

```sh
FOUNDRY_TEST_REDIS_ADDR=127.0.0.1:6379 make test-redis
```

Optional `FOUNDRY_TEST_REDIS_USER` and `FOUNDRY_TEST_REDIS_PASSWORD` configure the test
connection; each is read on its own, so a password alone authenticates the default
user, while a user other than `default` needs the password. Do not put
credentials in
tracked files. Without an address, ordinary test runs skip the external-service cases;
the required flag makes that an error. Tests use unique Foundry-Go namespaces and
delete only their exact owned keys. Application and consumer tests read the same
endpoint and credentials with
`testkit/redis.Config(t)`, a plaintext `redis.Config` that skips or fails under
the same variables; `infrastructure.RedisSettingsFromConfig` turns it into
connection settings.
They never flush a shared server or change its settings, and cleanup scans only
for the test's own key prefixes. The ACL tests create temporary users and remove
them. Owned protocol fixtures test
lost replies, safe error formatting, stalled responses and shutdown independently
of the real service.

## Typed lease adapter

The same client implements the focused lease backend. See the [lease guide](leases.md)
for typed declarations, guarded callbacks, provider ordering, validity and failure
semantics.

## Coordinated cache publication

`PutLeased` and `PutTaggedLeased` check exact fill ownership and publish atomically,
reusing the ordinary/tagged cache scripts and bounded lease metadata reader. The
[distributed cache guide](distributed-cache.md) describes the typed consumer API
and uncertain-write behavior.

## Typed rate-limit adapter

The same client implements atomic typed rate decisions using its server clock and
bounded versioned metadata. See [rate limiting](rate-limiting.md) for model-owned
keys, HTTP middleware, Redis 7 prerequisites and uncertain-consumption semantics.

## Typed pub/sub adapter

See [typed pub/sub](pubsub.md) for ephemeral typed fan-out, confirmed subscription
readiness, explicit overflow/disconnection, provider ownership and shutdown.
All subscriptions of one client share one dedicated connection; MaxSubscriptions
bounds the subscription streams on it, independently of the ordinary command pool.
Stats expose both resources. Channel names carry the application and environment
namespace, which is what isolates them: Redis database numbers do not isolate
pub/sub channels.

## Realtime channels with history

For a registry with no channel that enables history through `Channel.WithReplay`,
the realtime namespace has four metadata fields and no history keys.
The adapter loads its script with plain `EVAL`.

A registry with such a channel stores per-scope history in Redis (see the
[distributed WebSocket guide](websocket-distributed.md#restarts-and-script-cache)) and
needs this:

- **Redis 7 or newer.** The history script checks permissions with
  `redis.acl_check_cmd` before it writes. `Hub.Start` checks the Redis version,
  the `publish` permission on the fan-out topic and, when it creates the
  namespace's metadata, `del` on the epoch key; without any of them the hub fails
  at `Hub.Start`. The write commands (`zadd`, `zrem`, `hset`, `hdel`,
  `pexpire`, `del` on the scope, index, epoch, metadata and connections keys) are
  checked by a publication of a channel with history, so a missing write permission
  shows as every such publication refused as not published, with the hub marked
  degraded. `Hub.Start` also runs `zremrangebyscore` and refreshes the namespace
  metadata (`hset`, `pexpire`), so a missing grant for these can fail there first.
  A publisher-only process never calls `Start` and learns of any missing grant at
  its first publication.
- **Commands.** Everything the script uses, and the `multi`, `exec`, `discard`,
  `del`, `eval` and `evalsha` of the script load, is in the deployment tooling's
  command list, plus `publish` on the namespace's fan-out channel.
- **Keys of one pattern.** The script checks write permission on one key of each
  kind (scope, scope index, epoch, metadata, connections) and assumes the keys of
  the namespace are granted by one pattern, as the tooling renders; per-key grants
  are not supported.
- **`maxmemory-policy noeviction`**, which the tooling renders. A key evicted by
  another policy makes its scope read as absent and the resume answers `resync`; a
  write that Redis refuses for memory is an unknown outcome of that publication,
  never a success.
- **One standalone server.** A proxy that balances calls over two servers is not
  supported: each server has its own script cache and data.

Each script text the adapter loads occupies the server's script cache: the
websocket script is about 36 KB per text, one text per namespace and history gate
per framework release, next to the other scripts the framework shares by digest. Copies from other
releases stay until the server restarts or `SCRIPT FLUSH` runs. A restart,
a `SCRIPT FLUSH` and a release that changes the script each make every resume
answer `resync` once. Run `SCRIPT FLUSH` after replacing the data of a running
server (a role change on a server that keeps its script cache, a debug reload), which
the restart detection does not see.

Keys of a namespace with history: a channel stores at most four keys per scope
and one index key, and the namespace one `epoch` key, next to the metadata and
connection keys.

## Typed data structures

Use [typed Redis hashes, sets, sorted sets and lists](redis-data.md) for resource
field maps, membership, rankings and bounded sequences. `redis/data`
declarations preserve keys, fields and values while the existing client supplies
their focused adapter capabilities. Cache invalidation does not affect these
separate data addresses.

## Test-owned keys

Use a unique namespace for each integration test and register
`testkit/redis.Cleanup(t, inventory)` before application or client startup, with the
inventory from `application.Builder.RedisKeys()` or `infrastructure.Plan.RedisKeys()`.
All connections must use the testkit endpoint. Direct features use
`CleanupNamespace(t, namespace, features...)`. Passing tests remove only those
exact prefixes after shutdown; failed or panicking tests retain them, as does
`FOUNDRY_TEST_KEEP_REDIS_KEYS=1`. See [Redis test connections](isolated-http-tests.md#recipe-redis-test-config).
