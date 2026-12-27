# Distributed WebSocket runtime

<a id="agent-entry"></a>
## Agent entry

- [Assemble a distributed hub](#recipe-distributed-hub)
- [Publish from another process](#recipe-realtime-publisher)
- [Declare channels](websocket.md#recipe-declare-channel)

## Overview

The local [channel/protocol guide](websocket.md) owns declarations, payload DTOs,
room authorization and protocol version 2. This guide adds distributed behavior,
including where the history behind [resumable subscriptions](websocket.md#resumable-subscriptions)
lives and what happens when a frame or the stream is lost.

<a id="recipe-distributed-hub"></a>
## Assembly and ownership

`models.User`, `OrderService`, `Registry(service)`, `Inbox` and `OrderResponse` are the application's declarations from the [channel guide](websocket.md#recipe-declare-channel). Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `model`, `websocket`.

Build the distributed hub from the same registry as the local one, with a cluster backend borrowed from Redis:

<!-- compiled-source: tests/fixtures/consumer/realtime/orders.go#distributed-hub -->
```go
func NewDistributedHub(service OrderService, config websocket.Config, backend websocket.ClusterBackend, cluster websocket.ClusterConfig) (*websocket.Hub, error) {
	r, err := Registry(service)
	if err != nil {
		return nil, err
	}
	return websocket.NewDistributed(r, nil, config, backend, cluster)
}
```

A job or HTTP process publishes without a hub; the registry needs no handler service there:

<!-- compiled-source: tests/fixtures/consumer/realtime/orders.go#standalone-publisher -->
```go
func NewPublisher(config websocket.Config, backend websocket.ClusterBackend, cluster websocket.ClusterConfig) (*websocket.Publisher, error) {
	r, err := Registry(nil)
	if err != nil {
		return nil, err
	}
	return websocket.NewPublisher(r, config, backend, cluster)
}
```

Prepare the existing Redis client, then call `redis.NewWebSocketBackend(client)`.
`websocket.NewDistributed(registry, authentication, config, backend, cluster)`
constructs a socket hub. `Hub.Start(ctx)` confirms the live fan-out subscription
before upgrades are accepted. The WebSocket module starts this bridge before the
native HTTP listener and exposes readiness through `Hub.Ready(ctx)`.

Use `websocket.DefaultClusterConfig(namespace)` with the same application/environment
namespace, channel declarations, DTO metadata and authority limits in every process.
A namespace fingerprint rejects incompatible rolling configurations while a hub is
subscribed or leases or history remain live. Plan compatible deployments or use an
explicitly separate namespace; the framework never clears state that is in use to
accept a new policy. The
default cluster `MaxConnections` is 65,536 (bounded to 1,048,576); changing it
changes the fingerprint, so pin the previous value during a rolling upgrade or
deploy with a new namespace.

HTTP handlers and jobs use `websocket.NewPublisher(registry, config, backend, cluster)`.
The returned publisher is accepted by `Publish`, `Broadcast`, `DisconnectConnection`
and `DisconnectSubject`; it needs no socket listener or authentication scope. Reuse
one declaration/registry function across transports. A publisher does not subscribe
to fan-out. Close each publisher and stop each hub before closing the borrowed Redis
client. Construction starts no goroutines. `Stop` waits for actual owned work;
a canceled wait does not release a callback that continues to run.

<a id="recipe-realtime-publisher"></a>
## Configure a publishing process

Set the process to publish only, then publish through the application's services (`connection` names the Redis realtime connection):

<!-- compiled-source: tests/fixtures/consumer/realtime/configured.go#configured-realtime-publisher -->
```go
func PublisherSettings(settings application.Settings, connection websocket.ConnectionName) application.Settings {
	settings.HTTP.Enabled = false
	settings.Realtime.Enabled = false
	settings.Realtime.Shared = false
	settings.Realtime.Publisher = true
	settings.Realtime.Connection = connection
	return settings
}

type InboxPublisher struct {
	inbox     Inbox
	publisher websocket.PublisherSource
}

func NewInboxPublisher(services application.Services, inbox Inbox) (*InboxPublisher, error) {
	publisher, err := services.RealtimePublisher()
	if err != nil {
		return nil, err
	}
	return &InboxPublisher{inbox: inbox, publisher: publisher}, nil
}

func (p *InboxPublisher) Publish(ctx context.Context, user model.ID[models.User], reply OrderResponse) (websocket.MessageID, error) {
	return websocket.Publish(ctx, p.publisher, p.inbox.channel, user, p.inbox.updated, reply)
}
```

Register the same channel declarations with `Builder.Realtime` in both processes.
Select the same named Redis realtime connection and namespace. A `local` backend
cannot provide publisher mode. `Services.RealtimePublisher()` borrows the
application-owned publisher; the application drains it before closing Redis.
Channel construction and ticket registration remain in the
[channel guide](websocket.md#recipe-realtime-tickets).

## Limits, heartbeat and shutdown

`Config` owns local connection, IP, subject, subscription, frame, queue, queued-byte,
presence-scope, member DTO, deduplication, inbound rate and deadline bounds.
`ClusterConfig` separately owns cluster-wide `MaxConnections` and
`MaxConnectionsPerSubject`, lease TTL, operation timeout, pub/sub buffer limits
(default 4,096 messages / 32 MiB) and the gap policy. Private membership binds a subject slot;
one connection in several rooms for the same guard/provider identity counts once.
Pending admissions reserve capacity too. Anonymous connections consume global and
local/IP capacity but have no subject slot.

Every inbound frame, including malformed input, consumes the connection's configured
rate limit: a monotonic in-memory token bucket that dies with its connection. Pings
require timely pongs. Clients must continuously read their socket
so their transport can respond to control frames. Fresh private authorization runs
independently of incoming handlers. A missed refresh deadline disconnects transport;
an uncooperative callback remains owned until it exits.

Shutdown seals admission, cancels operation contexts, drains already queued writes
within `DrainTimeout`, sends Going Away, and releases membership and domain cleanup
once. The same drain deadline bounds a write already in progress. Full outbound or
pending-admission queues, or exhausted queued-byte budgets, disconnect the slow
connection; publishers do not wait for its reader. Bounds are validated together,
including history and deduplication budgets.

## Publication, replay and acknowledgements

`Channel.WithReplay(websocket.ReplayConfig{Messages: 8, Bytes: 32768, TTL: time.Minute})`
retains a bounded recent history **per scope**. Each room and the whole channel
have their own message, byte and TTL limits. The channel's scope cap can evict a
room's entire history. Zero configuration disables history. Subscribe's optional
`replay` integer asks for up to that many events, and a value above the configured
count is refused as `malformed`; zero requests none, and omission uses the channel
count. A reconnecting client can instead send
`resume` with the id of the last event it processed; the
[channel guide](websocket.md#resumable-subscriptions) owns the frames, the
`resumed` and `resync` answers and their reasons. After `subscribed`, retained
frames arrive oldest first with `replayed: true`. TTL/count/byte bounds all apply.

Both local and distributed delivery reuse stable `message_id` values. Each connection
has a bounded ID suppression ring. Live events arriving during admission/history
loading are buffered and merged after replay, avoiding duplicate overlap. A `resync`
answer delivers none of them; the client's reload covers them. A buffered event that
the replay leaves out is also dropped if, on a local hub, it is older than the newest
replayed event or, on a distributed hub, the history read already covers it, even
with `replay: 0`. Channel broadcast reaches every membership once per connection;
room publications reach only that exact room. Whole-channel membership does not grant
access to individual rooms.

`Incoming.AcknowledgeAccepted()` emits `accepted` after decoding and authorization,
before the handler runs. Handler success emits `ack`; failure emits a stable error.
`Incoming.Relay(outgoing)` reuses typed room/payload policy and ordinary publication.
Relay output must be registered on the exact channel declaration. A Redis publication
may reach clients before or after the handler's completion acknowledgement. Neither
acknowledgement proves recipient delivery, a transaction commit, or exactly-once work.

Only channels with history append history on publication. For such a channel the
publication is one authority step: `ClusterBackend.WebSocketPublish` stores the
event in its scope's history and publishes the live envelope in the same Redis
script call, so an event is in history exactly when it was published, until
retention trims it. A definite refusal decided before anything was written, such as a
frame over the channel's byte bound or a Redis user without a permission the script
needs, makes `websocket.NotPublished(err)` true: nothing was appended or published
and a retry is safe. Any other error is an unknown outcome (a timeout, a transport
error, or an error reply the adapter cannot classify, such as a memory refusal):
the call appended and published, or it did neither. The hub is marked degraded until
an operation succeeds, and nothing retries the call automatically. Redis pub/sub
can lose messages on a channel without history, and there, as for every
publication, there is no order across publishers beyond what
[live ordering](#live-ordering-and-loss) describes for one scope. Clients may
additionally deduplicate stable IDs. Use the [outbox](outbox.md#recipe-enqueue-event)
when losing a notification is unacceptable.

<a id="live-ordering-and-loss"></a>
## Live ordering and loss

Each envelope of a channel with history carries the incarnation of the stored
history, the scope's revision and the revision of the scope's previous event. None of
them reaches a client. Concurrent publishers to one scope are ordered by the
revision the script assigns, and one healthy stream gives a hub the envelopes of a
scope in that order, so a hub keeps no reorder buffer and makes no repair read.

A hub follows one chain per scope that an active subscription needs. It delivers a
frame only when the incarnation is unchanged and the frame continues the chain: its
revision is above the last one and its previous revision equals the last one, or is
0 for the scope's first event. Any other case pushes a `resync` frame to the
subscriptions the chain affects and then delivers the frame that revealed it. The
whole-channel chain affects every active subscription of the channel, rooms
included. A frame that the history read of a subscribe already covers is dropped
from the check without a `resync`. What a subscriber observes:

| What happened | A subscriber observes | Counted as |
| --- | --- | --- |
| A frame of one scope was lost, the stream is up | a `resync` frame, then the next event | `LiveGap` |
| The history incarnation changed (see [restarts](#restarts-and-script-cache)) | a `resync` frame at the next frame of the chain | `LiveGap` |
| A frame arrives with a revision not above the last one | one `resync` frame; the chain re-anchors at its next frame | `LiveGap` |
| An envelope of this release failed to decode or apply (a panic in an application callback and an envelope over the transport bound included) | a `resync` frame on every active history subscription of that hub; pending subscribes answer `resync` | `LiveGap` |
| The fan-out stream was lost (default) | the connection closes with 1013; the client reconnects and resumes from its position | none, a later resume answers from retained history |
| The fan-out stream was lost with `RetainConnectionsOnGap` | after the stream is restored, a `resync` frame on every active history subscription; pending subscribes answer `resync` | `StreamGap` |
| A subscribe to a channel with history while the stream is down | `unavailable` before any history read | none |

An envelope that names another cluster version or policy, or whose event frame has
another protocol version, is dropped and counted in `DroppedEnvelopes` without
touching a chain. A lost last frame of a scope cannot be detected until another
frame of that scope arrives. After a `resync` frame the subscription stays established and live, and the client
reloads its state.

A subscribe reads the scope's stored history once, even with `replay: 0`, and joins
it to the live frames that arrived since it reserved its place. A different
incarnation, a gap in the chain or a stream loss in between answers `resync` and
replays nothing.

<a id="restarts-and-script-cache"></a>
## Restarts and script cache

Redis history is valid only under the incarnation (epoch) of its namespace, stored
in an `epoch` key under the namespace's key prefix. A scope written under another epoch reads as
absent, so a resume there answers `resync`, and the next publication to the scope
replaces it. The adapter detects a restart of Redis without reading anything about
the server: Redis keeps no script cache across a start, the adapter runs the
websocket script with `EVALSHA`, and when Redis answers `NOSCRIPT` (nothing ran) a
namespace with history loads the script with one transaction on a single
connection: `MULTI`, `DEL` of the epoch key, `EVAL`, `EXEC`. The script is cached
only by such a transaction, so the epoch is always removed before any call can
read history that an older incarnation wrote. The Redis user needs `multi`,
`exec`, `discard`, `del`, `eval` and `evalsha`, all of which the deployment
tooling grants.

Operators can expect this:

- After a Redis restart (from empty data, from an older snapshot, after lost
  append-only writes), after a failover to a server that restarted or never ran the
  script, after `SCRIPT FLUSH`, and at the first use of a script text that a
  framework release changed, every resume answers `resync` once. Subscriptions that
  are established get one `resync` frame at the next event of their scope. The
  script text names the namespace and the history gate, so each namespace rotates on
  its own.
- A refused load (`MULTI` or a queued command refused, writes refused, `EXECABORT`)
  caches nothing and rotates nothing: a subscribe gets `unavailable`, a
  publication is refused with `NotPublished`, and the next call tries the load
  again.
- If the load succeeds and the operation is refused for an incompatible policy
  or missing permission, Redis has already cached the script and rotated the
  epoch. That call still costs one `resync`.
- When the reply to `EXEC` is lost the call fails as an unknown outcome; the block
  ran completely or not at all, and at most one extra rotation follows.
- Callers that make their first call together (several processes, or several
  connections or callers of one process) can each load the script and
  rotate the epoch. An event published between two rotations reaches the connected
  subscribers live and is not retained, so a resume across it answers `resync`. This
  happens once per script text per server start.
- A call that creates the namespace's metadata (it expired or was lost) also removes
  the epoch.
- A Redis role change on a server that keeps its script cache, a debug reload and a
  swapped data file replace data under a running server and are outside this rule:
  run `SCRIPT FLUSH` afterwards, which costs one rotation.
- A namespace of a registry without history loads its script with a plain `EVAL`
  that rotates nothing, and has no epoch.

## Rolling deploys and cutover

Hubs accept `foundry.v2` and reject an upgrade without it with 400. A fan-out
envelope that carries an event from another protocol version is dropped and
counted in `DroppedEnvelopes`. See the
[compatibility policy](../compatibility.md#resumable-realtime-subscriptions--protocol-2-manifest-14)
for protocol and layout upgrades.

Redis namespaces that store history use layout 2, with a layout field and an
epoch key. Namespaces without history have four metadata fields and no epoch key.
Adding the first channel with history changes the layout and the namespace policy
fingerprint. Check Redis 7, the `PUBLISH` grant and the
[history limits](websocket.md#history-limits) before deploying it.

When changing the layout, channel declarations or a channel's `ReplayConfig`,
deploy under a new realtime namespace and switch publishers together with hubs.
The declarations name the Go type of each payload, so a renamed Go module or a payload
type in another package changes them too, although the wire format stays the same.
To reuse the namespace, stop every hub and publisher using the stored policy
before starting the updated processes. Its metadata expires after the larger of
twice the connection TTL (60 seconds at the default) and the longest replay TTL.
Operations can refresh it while the old processes are running.

A starting hub that meets the metadata of another policy looks whether it is still in
use. Without history, it replaces the metadata when no connection holds a lease and the
fan-out topic has no subscriber, so a release that replaces the only server starts at
once after a clean stop. In every other case, and for another layout, it logs a warning
and checks again for up to twice its connection TTL. Without history, and when no
connection holds a lease, each check sends an envelope to the topic, which a hub that
still runs drops and counts in `DroppedEnvelopes`. During the wait a realtime server with
its own listener accepts no upgrades, while HTTP requests are served. With
`Realtime.Shared` the HTTP server starts after the wait, which then counts toward
`startup_timeout` and the 90 seconds in which a deploy waits for readiness. `Start`
fails with `websocket.PolicyConflict` when the metadata outlasts the wait: an old
process keeps refreshing it, a channel of the old release keeps history longer, or
the new release has a shorter connection TTL. A new namespace avoids the wait. An
empty `Cluster.Namespace` becomes `<application>.realtime.<connection>`, so a realtime
connection with a new name has one. A publisher does not wait: it checks the namespace
when it publishes to a channel with history. `DisconnectSubject` and
`DisconnectConnection` check it too, and replace unused metadata as a starting hub does.
Changing only `MaxHistoryScopes` or `MaxHistoryBytes` leaves the fingerprint intact.

## History settings and counters

A distributed hub and a publisher read the pair on `ClusterConfig`, which in a
configured application is `Cluster.MaxHistoryScopes` and `Cluster.MaxHistoryBytes` of
the Redis realtime connection (`cluster.max_history_scopes` and
`cluster.max_history_bytes`). They ignore the pair on `websocket.Config`
(`realtime.config.max_history_*`), which a local hub reads and which must still be in
range.

`ClusterConfig.MaxHistoryScopes` (default 1,024, 1 to 262,144) caps the scopes with
retained history per channel. It travels with each publication and is not part of
the namespace fingerprint, so changing it needs no cutover. Each history
publication prunes up to eight expired entries from the channel index. If it adds
a scope to the index and the count after pruning is at or above the publisher's
cap, it evicts one remaining scope with the earliest expiry. Lowering the cap
can leave the count above it indefinitely if publications keep refreshing the
already indexed scopes. A scope's history expires one replay TTL after its last
publication, and the channel index expires after one replay TTL with no publication.
`ClusterConfig.MaxHistoryBytes` (default 256 MiB, 1 MiB to 64 GiB) is the namespace
budget: construction refuses a registry whose worst case, the sum over channels with
history of `MaxHistoryScopes` times `Bytes + 512 x Messages + 1 KiB`, exceeds it. The
[channel guide](websocket.md#history-limits) has the message, the ways out and the
sizing table. The product is an estimate that startup validation uses (512 bytes
per message and 1 KiB per scope are allowances, measured once), not a bound Redis
enforces. What is enforced is `ReplayConfig` per scope (messages, frame bytes and
TTL) and `MaxHistoryScopes` per channel. Redis stores at most
four keys per scope, one index key per channel and one epoch key per namespace.

Only the two limits are free to change with a deploy. A channel's `ReplayConfig` is
part of the namespace policy fingerprint, so lowering it (the way out of the
construction error that changes the channel) is a policy change that needs the
cutover of [rolling deploys](#rolling-deploys-and-cutover) or an expired
namespace; a new hub that does not see it expire in time fails to start with
`PolicyConflict`.

`Hub.Snapshot()` and `ChannelSnapshot` report `Resumed`, `ResumeReplayed`, the
`Resyncs` counters by reason, `HistoryEvictions` and `ScopeRepairs`. The process that
publishes counts an eviction (a scope removed whole by the cap) and a repair (an
invalid scope deleted and recreated) from the publication's reply. A hub with a
logger (the modules set the application logger) logs the first of each kind as a
warning with the channel id and no room. A standalone `Publisher` has no snapshot
and logs only when built with `websocket.WithLogger`; a configured application
builds its publisher with the application logger. A burst of `NotRetained` and
`LiveGap` counts accompanies a rotation.

## Failure handling

A transient authority failure on open, join, members, or publish fails only that
operation. A valid upgrade receives a retryable HTTP 503, a subscribe or message
receives `unavailable`, and a trusted API returns the error. The hub keeps
serving and marks itself degraded until an operation succeeds.

If the authority cannot confirm a leave during unsubscribe or during cleanup of a
failed subscribe, the hub closes the connection through the retry drain, normally
with close code 1013. A hub already shutting down, for example after a policy
conflict, keeps its own close code. The operation reply and close frame are best
effort. The client reconnects and resumes its subscriptions either way.

When the authority confirms a presence leave, the client still receives
`unsubscribed` if publishing the notification fails or reaches the operation
deadline. The hub reports the failure through its cluster diagnostics. Other
hubs learn about the leave through periodic presence reconciliation.

A lease renewal, bounded by `min(ConnectionTTL/3,
OperationTimeout)`, that fails or times out is tolerated while another attempt can
still finish before the last renewed lease expires; a lost or reassigned
connection record closes that connection. A subscribe that finds a different
record of the same connection for the scope releases it and joins again
(`websocket.MembershipConflict` from the adapter). A
failed disconnect release is counted (`Diagnostics.CleanupFailures`), expires by
TTL and is reconciled by the presence refresh. The authority clock never moves
backwards: a Redis `TIME` stepped back by at most the namespace retention window
(twice the connection TTL, or the longest replay TTL) is clamped to the last
committed time, so leases stop aging until the clock catches up. A larger gap is
treated as corrupt state: each operation fails as above (its cause is a
`fault.Conflict`) and the stored time is never rewritten.

Loss of the fan-out stream (disconnect, adapter failure or a full buffer) is a
gap. The hub stops accepting upgrades, closes local sockets with status 1013 (Try
Again Later) so clients reconnect and resume or request replay, and resubscribes with
jittered exponential backoff (100 ms to 5 s). After resubscription it refreshes
every active presence scope from the authority and accepts upgrades again.
`ClusterConfig.RetainConnectionsOnGap` keeps local sockets open instead; events
published during the gap are then missed without notice on a channel without
history, while a channel with history pushes a `resync` frame once the stream is
restored (see [live ordering](#live-ordering-and-loss)). Adapter code that
panics or calls `runtime.Goexit` in `Stream.Next` is treated the same way: the
stream is recorded as lost and supervision continues on a new goroutine. `Snapshot` reports
`Streaming`, `Gaps` and `Resubscriptions`; `Hub.Probe` fails while the stream is
down.

A policy conflict (`websocket.PolicyConflict`) on a running hub, one that outlasts
the [wait of a starting hub](#rolling-deploys-and-cutover), or another failure
establishing the initial cluster subscription in `Start` stops the hub, and its
kernel reports the error. Stream cleanup can also report a terminal failure when the receive
loop exits. Invalid or foreign-policy envelopes, including envelopes with members this
release does not know, are dropped alone and counted (`DroppedEnvelopes`, the first
one logged) instead of stopping the hub.

`ExceptConnection` and `RelayToOthers` carry the excluded connection in the
fan-out envelope, so every instance skips live delivery to it, whichever
instance hosts it. Each envelope is decoded once in
the receive loop; presence changes only queue a debounced refresh that a separate
bounded worker performs, which also reconciles every active scope once per lease
renewal period. The hub logs degradation, stream loss/recovery and terminal faults
with redacted diagnostics through the application logger.

## Presence and revocation

Presence stores only the declared safe DTO and an opaque guard/provider/stored-model
identity digest. Per-connection leases count tabs under a single subject. Last-tab
leave removes that subject; missed process cleanup expires by TTL. Heartbeat renews
live leases; renewal touches only the connection's own entries and restores a
missing entry from the connection record. A failed leave closes the connection
and stops new renewals. If disconnect cleanup fails to release the memberships,
they expire when their lease, measured by the authority's clock, runs out after
the last renewal. That includes any renewal already in flight when the drain began.

During disconnect cleanup, the hub publishes best-effort presence invalidations,
including for the failed leave's scope. If a publish fails, periodic reconciliation
covers the remaining scopes. Revisions prevent an older response from overwriting
newer counts. DTOs refresh on new joins, not on every authorization refresh.
`Presence.Members` and `Presence.Count` query the authority and return errors during
failure instead of inventing local authoritative counts.

Trusted server code calls `DisconnectSubject(ctx, publisher, guard, user.FoundryReference())`
after committed credential revocation, or `DisconnectConnection(ctx, publisher, id)`
for one connection. The generated reference preserves model/key ownership; a raw ID
cannot cross the typed boundary. Live disconnect delivery can be lost; periodic fresh
authorization remains the revocation backstop. Pending private admissions are included.

## Protected diagnostics and acceptance

`Diagnose(ctx, hub, guard, authorize)` requires an authenticated typed guard and an
explicit management authorization callback. Supply the existing HTTP authentication
scope. No public diagnostics endpoint is installed. Reports contain runtime/queue
counts, heartbeat/rate/revocation/forced-disconnect counters and per-channel incoming,
accepted, completed, failed, published, delivered, replayed, resumed and resync counts; credentials,
raw model data and socket objects are excluded.

Acceptance sources cover two actual HTTP/WebSocket servers borrowing real Redis,
separate instance identities, fan-out and room isolation, duplicate delivery,
replay/live admission overlap, reconnects, safe multi-tab presence, global and subject
limits, typed revocation, TTL process loss, corruption/policy rejection, replay
count/byte/TTL bounds, transport gaps, idle revocation, heartbeat, rate limiting,
shutdown drain, slow queues and ownership under blocked callbacks. Compiler-negative
and real-gopls consumer cases cover the new typed public boundaries.
