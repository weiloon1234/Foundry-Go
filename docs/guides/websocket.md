# WebSocket channels and protocol

<a id="agent-entry"></a>
## Agent entry

- [Serve an application-owned wire protocol](websocket-plain.md#agent-entry)
- [Declare channels](#recipe-declare-channel)
- [Authorize owner rooms](#recipe-authorize-rooms)
- [Register ticket redeemers](#recipe-realtime-tickets)
- [Publish after commit](#recipe-publish-channel)
- [Publish from a worker](websocket-distributed.md#recipe-realtime-publisher)

## Overview

Typed declarations, a domain service and the WebSocket kernel make up a realtime
feature. Distributed
fan-out, TTL presence, revocation refresh and bounded history are described in the
[distributed runtime guide](websocket-distributed.md). A channel that declares
history also offers [resumable subscriptions](#resumable-subscriptions).

<a id="recipe-declare-channel"></a>
## Declare channels and events once

The application owns `models.Order` and `models.User` with their generated tables and identities, and `OrderResponse`, an order DTO (`//foundry:dto`) with its generated `OrderResponseJSON()` descriptor.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `auth`, `database`, `database/orm`, `http` as `foundryhttp`, `model`, `websocket`.

Declare an owner type per channel, the channel, and its outgoing and incoming events:

<!-- compiled-source: tests/fixtures/consumer/realtime/orders.go#channel-events -->
```go
type OrdersOwner struct{}

var Orders = websocket.Public[OrdersOwner]("orders", websocket.DefineRooms(foundryhttp.ModelIDPath[models.Order]())).WithReplay(websocket.ReplayConfig{Messages: 8, Bytes: 32 << 10, TTL: time.Minute})
var OrderUpdated = websocket.DefineOutgoing(Orders, "updated", OrderResponseJSON())
var Inspect = websocket.DefineIncoming(Orders, "inspect", OrderResponseJSON())
var Relay = websocket.DefineIncoming(Orders, "relay", OrderResponseJSON()).AcknowledgeAccepted()
```

Register the incoming handler and the outgoing events with a service the application supplies (`OrderService`, declared in the block). A policy callback runs after payload decoding on every message:

<!-- compiled-source: tests/fixtures/consumer/realtime/orders.go#register-channel -->
```go
type OrderService interface {
	Inspect(context.Context, model.ID[models.Order], OrderResponse) error
}

func Registry(service OrderService) (*websocket.Registry, error) {
	incoming := Inspect.Authorize(authorizeOrder).Handle(func(ctx context.Context, message websocket.MessageContext[model.ID[models.Order], websocket.Anonymous], input OrderResponse) error {
		room, present := message.Target.Room.Get()
		if !present {
			return auth.Forbidden
		}
		return service.Inspect(ctx, room, input)
	})
	return websocket.NewRegistry(websocket.Register(Orders, incoming, OrderUpdated.Registration(), Relay.Authorize(authorizeOrder).Relay(OrderUpdated)))
}

func authorizeOrder(_ context.Context, message websocket.MessageContext[model.ID[models.Order], websocket.Anonymous], input OrderResponse) error {
	room, present := message.Target.Room.Get()
	if !present || room != input.ID {
		return auth.Forbidden
	}
	return nil
}
```

`websocket.Channel[Owner, Room, Subject]` retains a nominal channel owner, room-key
type and authenticated model. Give each channel its own owner type. `Public`
uses `websocket.Anonymous`; `Private` requires a typed guard and an explicit
authorization callback. `DefineRooms` reuses HTTP text codecs and their existing
scalar metadata, including model-owned IDs, natural keys and enums. Room strings
must round-trip canonically, be nonempty, contain no controls and fit 512 bytes.

`DefineIncoming(channel, eventID, generatedDTOJSON)` declares a client event.
Optional `Authorize` evaluates a payload-aware policy; `Handle` accepts exactly
that channel's room, subject and payload types. `DefineOutgoing` declares server
events. Pass incoming handler bindings and outgoing `Registration()` values to
`Register(channel, events...)`, then `NewRegistry`. Construction starts no I/O.

The example uses the existing
generated `OrderResponseJSON()` for both transport directions. DTOs own
their wire contract; persistence models do not become implicit payload schemas.
Different directions use distinct event IDs. Registries reject duplicates,
invalid descriptors and events from another nominal declaration, including a
second declaration reusing the same Go owner and string name.

`RawIncoming` and `RawOutgoing` are explicit dynamic `json.RawMessage` escape
hatches. They retain channel ownership and bounded strict JSON parsing, but have
no typed payload schema. Contract metadata marks them dynamic.

<a id="recipe-publish-channel"></a>
## Publishing and routing

Publish an event to one room of a channel declared above (`hub` is any `websocket.PublisherSource`, such as a hub or a publisher):

<!-- compiled-source: tests/fixtures/consumer/realtime/orders.go#publish-room -->
```go
func PublishOrder(ctx context.Context, hub websocket.PublisherSource, room model.ID[models.Order], reply OrderResponse) (websocket.MessageID, error) {
	return websocket.Publish(ctx, hub, Orders, room, OrderUpdated, reply)
}
```

`Inbox` holds a channel and its outgoing `updated` event; it is declared under [Authentication and room ownership](#recipe-authorize-rooms). Publish only when a transaction commits:

<!-- compiled-source: tests/fixtures/consumer/realtime/configured.go#publish-after-commit -->
```go
func (inbox Inbox) AfterCommit(tx *database.Tx, publisher websocket.PublisherSource, user model.ID[models.User], reply OrderResponse) error {
	return tx.AfterCommit(func(ctx context.Context) error {
		_, err := websocket.Publish(ctx, publisher, inbox.channel, user, inbox.updated, reply)
		return err
	})
}
```

Construct the channel once, then share that value with registration and the
publisher. `AfterCommit` discards publication on rollback but is process-local.
Its error cannot undo a committed write. Use the [outbox](outbox.md#recipe-enqueue-event)
when losing a notification is unacceptable.

Use `websocket.Broadcast` for whole-channel publication.

Handle returned errors. Room publication reaches only that exact room's
subscriptions. Whole-channel subscribers do not implicitly receive every room.
Broadcast reaches all channel subscribers, including room subscriptions, once
per connection. `MessageID` identifies the event and is not an authentication or
idempotency token. Publication is a trusted server-side operation; expose it to
clients only through an authorized typed handler.

Success records local publication/queue admission attempts. It does not certify
that every peer received or processed a frame. `websocket.NotPublished(err)`
reports an error that happened before anything was published or retained
(validation, local admission, a closing hub, encoding) or that the cluster
adapter refused definitely, so a retry cannot duplicate the event. Any other error
is an unknown outcome. On a channel with history the publication appended its
history and published, or it did neither: one Redis call does both. On a channel
without history it may have reached some subscribers. Full output queues disconnect
slow connections. There is no order across scopes or publishers beyond the
[per-scope order](#resume-answers), and an event is not guaranteed to survive
downtime: history is bounded by its retention and HTTP stays the truth.
Routing visits only the subscribers indexed under the published room (or the
channel's rooms for a broadcast), not every connection.

`websocket.ExceptConnection(id)` skips live delivery to one connection, and
`Incoming.RelayToOthers(outgoing)` relays a client event to every subscriber except
its sender ("to others"); recent replay still includes the event, so the excluded
connection can receive it as `replayed: true` on a later resubscribe or resume that
starts before it. Trusted
publication, presence inspection and disconnect operations share
`Config.MaxOperations` (default 1024), separate from socket capacity: callers wait
briefly for a slot and then receive `fault.Overloaded` (HTTP 503) instead of an
immediate capacity error.

<a id="recipe-authorize-rooms"></a>
## Authentication and room ownership

A private channel of a token guard (`Private`, `OwnedRooms` or `notifications.DefineRealtime`) names the scope its tokens need with `.WithAccessScopes(...)`, because a token's scopes are its ceiling and an unscoped channel would admit a token of any scope; the application's handshake ticket route names the same scope. Registration refuses a token-guard private channel without `.WithAccessScopes(...)`, an empty scope set, or `.WithAccessScopes(...)` on a public channel or session guard; session-guard private channels carry no scopes and register without `.WithAccessScopes(...)`.

A channel for one user's own rooms needs an owner type of its own, the application's guard, and (for a token guard) its required scopes:

<!-- compiled-source: tests/fixtures/consumer/realtime/orders.go#owned-rooms -->
```go
type InboxOwner struct{}

func UserInbox(guard auth.Guard[models.User], scopes auth.AccessScopes[models.User]) websocket.Channel[InboxOwner, model.ID[models.User], models.User] {
	channel := websocket.OwnedRooms[InboxOwner]("users.inbox", websocket.DefineRooms(foundryhttp.ModelIDPath[models.User]()), guard, orm.IdentityOf(models.Users.Table, models.Users.Key()).ReferenceOf((models.User{})))
	return channel.WithAccessScopes(scopes)
}
```

Keep the channel and its event together so registration and publishing share them:

<!-- compiled-source: tests/fixtures/consumer/realtime/configured.go#owned-channel -->
```go
type Inbox struct {
	channel websocket.Channel[InboxOwner, model.ID[models.User], models.User]
	updated websocket.Outgoing[InboxOwner, OrderResponse]
}

func NewInbox(guard auth.Guard[models.User], scopes auth.AccessScopes[models.User]) Inbox {
	channel := UserInbox(guard, scopes)
	return Inbox{channel: channel, updated: websocket.DefineOutgoing(channel, "updated", OrderResponseJSON())}
}

func (inbox Inbox) Registration() websocket.Registration {
	return websocket.Register(inbox.channel, inbox.updated.Registration())
}
```

For resource rooms, inject a policy that checks the actor against current resource
state. A matching room ID alone does not authorize access:

<!-- compiled-source: tests/fixtures/consumer/realtime/configured.go#private-resource-channel -->
```go
type PrivateOrdersOwner struct{}

func PrivateOrders(guard auth.Guard[models.User], scopes auth.AccessScopes[models.User], authorize func(context.Context, models.User, model.ID[models.Order]) error) websocket.Channel[PrivateOrdersOwner, model.ID[models.Order], models.User] {
	return websocket.Private[PrivateOrdersOwner]("orders.private", websocket.DefineRooms(foundryhttp.ModelIDPath[models.Order]()), guard,
		func(ctx context.Context, actor models.User, target websocket.Target[model.ID[models.Order]]) error {
			room, present := target.Room.Get()
			if !present {
				return auth.Forbidden
			}
			return authorize(ctx, actor, room)
		}).WithAccessScopes(scopes)
}
```

`websocket.New(registry, authentication, config)` borrows the existing HTTP authentication
adapter. It captures declared bearer/cookie inputs at the handshake. Each subscribe
creates and closes a fresh auth scope: provider eligibility, credential validity
and channel authorization run again before admission. Incoming messages reuse the
connection's authorization freshness window instead: the connection's current auth
scope (with its cached guard resolution) and each subscription's last authorized
subject and target. The periodic refresh (`AuthRefreshInterval`, jittered by ±10%)
re-resolves credentials in a new scope and re-authorizes every private
subscription; success replaces the cached scope and results, failure disconnects,
and a refresh that misses its window closes the socket. The window is
`AuthRefreshInterval` × 1.1 + `OperationTimeout` + `PongTimeout`, plus
`ClusterConfig.ConnectionTTL`/3 for a distributed hub (a ping and a lease renewal
may run first on the same timer). A successful refresh extends the window before
it waits for in-flight messages to release the previous scope, so that wait never
revokes a fresh connection. A revoked credential can therefore still send messages until the next
refresh. The cached subject lives in memory only for that window; it is never
exported or persisted. Event policies run after payload decoding on every message.
Verified guard attribution reaches domain handlers. Only immutable request
metadata is copied from the handshake; request context values and inherited
model/system authority are discarded. Unsubscribe can always release an existing
subscription.

For user-scoped channels, use `OwnedRooms` with the guard and the typed reference from
`orm.IdentityOf(table.Table, table.Key()).ReferenceOf(Model{})`. It compares the room to the guard's verified stored
key and forbids whole-channel subscription. Matching IDs from another guard do
not establish authority. `UserInbox` above shows this composition.

Browser applications pass `BrowserSessions.Authentication()`. Capture reuses its
secure-cookie and credential validation. Session login/rotation remain ordinary
HTTPS endpoints; reconnect after changing credentials. No long-lived secret is
accepted in a URL, subprotocol or protocol payload. All upgrade query strings are
rejected.

<a id="recipe-realtime-tickets"></a>
### Handshake tickets for bearer-token browsers

Register the channels, the authentication adapter and the ticket redeemers (`authentication` is the application's `*foundryhttp.Authentication` and `tokens` its token guard's `auth.TicketRedeemer`):

<!-- compiled-source: tests/fixtures/consumer/realtime/configured.go#realtime-tickets -->
```go
func ConfigureInbox(builder *application.Builder, inbox Inbox, authentication *foundryhttp.Authentication, tokens auth.TicketRedeemer) *application.Builder {
	return builder.Realtime(func(application.Services) (application.RealtimeDeclarations, error) {
		return application.RealtimeDeclarations{
			Channels:       []websocket.Registration{inbox.Registration()},
			Authentication: authentication,
			Tickets:        []auth.TicketRedeemer{tokens},
		}, nil
	})
}
```

A browser that authenticates with bearer tokens cannot set `Authorization` on a
WebSocket. `websocket.WithTickets(tokens...)` (in a configured application,
`RealtimeDeclarations.Tickets`, typed as `[]auth.TicketRedeemer`) accepts a single-use ticket instead. A guarded
HTTPS endpoint returns one from `tokens.IssueTicket(ctx)` through
`http.TicketResponse` (see [tokens](tokens.md#websocket-handshake-tickets)); the
browser offers `foundry.ticket.<ticket>` (`websocket.TicketSubprotocolPrefix`)
beside `foundry.v2`. The generated `openRealtimeSocket(url, ticket, signal)` does this.

`MaxConnectionsPerSubject` limits the connections with private subscriptions of one
account (8 by default), `MaxConnectionsPerIP` all connections of one address. Both count
every tab, so a page opens one connection for its channels without history: the generated
[`shareRealtime`](client-contracts.md#recipe-realtime-share) owns it.

The hub checks the origin first, then redeems the ticket, trying each listed guard
in order until one knows it. An unknown, expired or replayed ticket gets 401; when
no guard knows it and a redeemer could not decide, it gets 503, so the client may
retry with a fresh ticket; more than one
ticket, or a ticket without `foundry.v2`, gets 400. A ticket combined with a header
or cookie credential for the same guard source is ambiguous and gets 401. Only
`foundry.v2` is negotiated and echoed.

A redeemed ticket becomes a bound credential of its own guard (see
[authentication](authentication.md)), so it authenticates only that guard's
channels. Every subscribe and authorization refresh re-checks the token family
(revocation, refresh-token replay, expiry), the subject's current eligibility and
the guard's scope ceiling. A ticket connection therefore survives ordinary
access-token refreshes and, while it holds a private subscription, closes at
the next refresh after its family is revoked, while a header-authenticated connection keeps re-verifying the access
token it captured. Fetch a fresh ticket for every connect and reconnect. One hub
serves several token guards by listing each binding; a connection carries one
ticket and therefore one ticket-authenticated guard. Both `BearerCredential`
sources stay declared on the hub's `Authentication` for native clients.
In addition to incoming operation checks, private subscriptions refresh
authorization independently of handlers. The distributed guide covers this
revocation backstop and typed cluster disconnect.

## Origins and HTTP integration

Clients must request the `foundry.v2` WebSocket subprotocol. A request that does
not offer it gets 400. Origin validation
accepts same-origin requests or exact configured HTTP(S) `AdditionalOrigins`.
Null/opaque origins, duplicate headers and wildcard trust are rejected. Native
clients without `Origin` require explicit `AllowOriginless`. The shared HTTP
origin parser checks scheme as well as authority. Configure trusted proxies and
public-host admission through existing HTTP middleware before the upgrade route.

`websocket.Module` registers a typed Hub service and `foundation.WebSocket`.
Its `ServerConfig` supplies the HTTP listener settings, exact path and standard
HTTP middleware. `Hub.Ready(ctx)` reports the module's actual bound address. The
existing HTTP server owns each upgrade handler until all connection work exits.

`SharedModule(name, key, serverKey, requires, construct)` instead serves the hub
from an existing HTTP kernel: mount `websocket.Route(hub, path, middleware...)` on
that router. Boot starts the hub, `Ready` reports that server's address, and the
hub drains its sockets when the application lifetime ends. `WithLogger(logger)`
(the modules default to the application logger) records cluster degradation,
stream loss/recovery and terminal faults with redacted diagnostics.

For manual hosting, mount `hub` as a native `http.Handler` at the intended path,
keep its borrowed dependencies alive, and call `hub.Stop(ctx)` during shutdown.
The connection has its own lifetime; an HTTP request timeout after hijacking does
not become the socket deadline. The transport library is
[coder/websocket](https://pkg.go.dev/github.com/coder/websocket); Foundry owns
channel authorization, protocol, queues and application lifecycle.

## Protocol frames (version 2)

The protocol version is 2 and the subprotocol is `foundry.v2`
(`websocket.ProtocolVersion`, `websocket.Subprotocol`). A frame with another `v`
gets `unsupported_version`. The
[recorded conversation](../../websocket/testdata/protocol-v2.json) is exercised
by a real-socket compatibility test. Frames are JSON text, with exact names:

```json
{"v":2,"action":"subscribe","id":"join-1","channel":"chat","room":"1"}
{"v":2,"action":"message","id":"send-1","channel":"chat","room":"1","event":"send","payload":{"text":"hello"}}
{"v":2,"action":"unsubscribe","id":"leave-1","channel":"chat","room":"1"}
{"v":2,"action":"subscribe","id":"join-2","channel":"orders","room":"1","resume":"0193fd8c-2075-7000-8000-000000000042"}
```

`room` is omitted for the whole channel; null and empty are invalid. IDs are
bounded semantic identifiers, up to 128 ASCII lowercase letters, digits, dots,
underscores and hyphens, starting with a letter or digit. Request IDs correlate
responses; reusing one does not prevent a second execution. A subscribe may carry
`replay` (a count) or `resume` (an event id, see
[resumable subscriptions](#resumable-subscriptions)), never both; `resume` is
valid only on subscribe. A `replay` above the channel's `ReplayConfig.Messages`
(0 without history) is refused as `malformed`, not clamped.

Server response types are `subscribed`, `unsubscribed`, `ack`, `accepted`, `error`, `event`,
`resync` and the three presence changes. Every response has `v: 2`. Replies carry the
request `id`, channel and optional room. Events carry the declared event and
`message_id`. `subscribed` always carries `status` (`fresh`, `resumed` or
`resync`) and, on a channel with history, `head` when its scope retains an event.
`ack` means the handler completed successfully; it does not mean
that subscribers received publications made by that handler. Failed input,
authorization and handler execution produce stable codes without underlying
error strings, credential values or panic data.

Duplicate keys, case-folded field names, unknown envelope properties, invalid
Unicode (including unpaired surrogate escapes), undeclared action fields and
unsupported versions are rejected in one strict decoding pass. Error replies carry
the request `id` whenever it was decoded, including `malformed` replies. The rate
limit is checked before a frame is decoded, so a `rate_limited` reply carries the
`id` only when it appears among the frame's first four scalar members, as
generated clients send it (`v`, `action`, `id`). Binary or oversized frames close the connection. Subscribing twice is an
error and does not run the join hook twice. Messages require the exact
subscription and cannot invoke a server-only event. The `unavailable` code marks
a retryable transient failure, such as a cluster authority timeout or exhausted
management capacity; retry the same operation later.

<a id="resumable-subscriptions"></a>
## Resumable subscriptions

A channel declared with `WithReplay` (`Orders` in the first example) keeps history,
and a client that reconnects can resume from the last event it processed instead of
reloading everything. Resuming is bounded by retention: it works while the history
still holds that event, and otherwise the server says so with `resync` and the
client reloads its state over HTTP. Events are hints and HTTP stays the truth.
A client never sees a cursor, counter or epoch; the position it sends is the
`message_id` of an event of the subscribed scope.

### What a channel with history keeps

History is kept per scope: one room, or the whole channel (events published with
`Broadcast`) as a scope of its own. `ReplayConfig` applies independently to
each scope. It sets `Messages` (1 to 1,024, and no more than `Config.DeduplicationEntries` and
`OutboundQueue - 1`, which is 255 at the defaults), `Bytes`
(1 to 4 MiB) and `TTL` (1 ms to 24 hours, whole milliseconds). A zero
configuration keeps nothing. Entries leave a scope oldest first by count, bytes
or TTL, or the whole scope leaves at once, so while an event is retained every
later event of its scope is too. A room's plain `replay` merges the whole-channel
scope with the room's own events in publication order, while `resume` replays
only the room's own scope (a broadcast after the resume id answers `resync`). The `replay` integer of a subscribe and
`resume` read the same history. An event whose encoded frame exceeds
`ReplayConfig.Bytes` is refused at publication.

### Subscribe answers

Every `subscribed` carries a `status`:

- `fresh`: the subscription starts live from now. Unless `replay` is 0, up to
  `replay` retained events (the channel's count when omitted) follow, oldest
  first, each with `replayed: true`.
- `resumed`: the `resume` id is retained, and every retained event of the scope
  after it follows once, oldest first, with `replayed: true`, then live events
  without a gap in between.
- `resync`: the server cannot prove the above. The subscription is established
  and live from now, nothing is replayed, and the client reloads its state.

`head` is the id of the most recent event the subscription's scope retains at the
read, and is absent when the scope retains none. On `resumed` it is the last
replayed event, or the resume id when nothing was missed. A room's `head` is
never a broadcast. It tells the client where the stream stood when it
subscribed; it is not a position to resume from until the client's state is known
to reflect it (see the [client contracts guide](client-contracts.md#recipe-realtime-lifecycle)).

```json
{"v":2,"type":"subscribed","id":"join-2","channel":"orders","room":"1","status":"resumed","head":"0193fd8c-2075-7000-8000-000000000045"}
{"v":2,"type":"resync","channel":"orders","room":"1"}
```

The second line is the `resync` frame: a distributed hub pushes it on an
established subscription when it can no longer prove it delivered every event
(see the [distributed guide](websocket-distributed.md#live-ordering-and-loss)).
After it the subscription stays live and the client reloads. A local hub never
pushes one.

### Resume answers

A resume answers `resumed` only when all of these hold at the read:

- the id is retained in the subscription's own scope;
- for a room, no broadcast of the channel was published after that id;
- the replay fits the connection's queue and byte budgets and the hub's queued-byte
  budget;
- on a distributed hub, the stored history joins the live stream without a gap
  or a change of incarnation.

Anything else answers `resync`, never both. Each answer counts one reason:

| Reason (`ResyncCounts` field) | When |
| --- | --- |
| `NotRetained` | The id is not retained in the scope: trimmed by count, bytes or TTL; its scope expired or was evicted; the id belongs to another room or channel or is unknown; the local hub restarted or the Redis history was lost or rotated. A scope that retains no event at all answers this too. |
| `NoHistory` | The channel keeps no history. |
| `Broadcast` | A broadcast was published after the room's position. A whole-channel resume is not affected by it. |
| `Budget` | The replay, with the live frames buffered meanwhile, does not fit the connection's outbound queue and byte budgets or the hub's queued bytes. The connection stays open. A plain `replay` that does not fit answers `resync` too. |
| `LiveGap` | Distributed: a live frame of the scope was lost or its history changed incarnation, seen at the handoff or on an established subscription. |
| `StreamGap` | Distributed: the fan-out stream broke while subscribing, or, with `RetainConnectionsOnGap`, while the connection stayed open. |

`ResyncCounts.Total()` sums them. `Snapshot` and `ChannelSnapshot` also count
`Resumed`, `ResumeReplayed`, `HistoryEvictions` and `ScopeRepairs`; read the
snapshot from `Hub.Snapshot()` and the per-channel one from `Diagnose`.

What a resume cannot do, stated plainly:

- A scope that retains no event cannot prove nothing was missed, so a resume
  there answers `resync`: the scope was never published to, sat idle past its TTL
  or was evicted. Resume helps on scopes with recent traffic; on a quiet scope the
  client reloads, as applications do on every reconnect without it.
- After a broadcast newer than a room's position, a room resume answers `resync`
  until the room has processed a newer event of its own.
- Recovery ends at the retention bounds, at a local hub restart, and after the
  Redis history is lost or replaced (see the
  [distributed guide](websocket-distributed.md#restarts-and-script-cache)).
- A `replayed` event may be one the client already received: after a resubscribe
  on one connection, or a broadcast first received through another room.
  Handlers must be idempotent.
- A distributed hub can also deliver, once and live, an event at or before the
  `head` that `subscribed` reported: the answer and the fan-out stream travel
  separately, so the stream may still carry an event the read already counted.
  The hub does not hold it back, because another subscription of the same scope
  that was read earlier may still need it. A client's `position` can then move back
  to that event, which only makes a later resume replay more events.
- Order is per scope: every subscriber sees the events of one scope in the order
  they were published, across replay, handoff and live delivery, or receives
  `resync`. No order is promised across scopes, so a room and the whole channel
  may interleave differently for different subscribers. Concurrent publishers to
  one scope are ordered by the hub (local) or by the Redis script (distributed).

Every subscribe, with or without `resume`, runs fresh authentication and
channel or room authorization before the position is looked at; an unauthorized
caller gets `unauthenticated` or `forbidden` and learns nothing about the id. A
`resume` that is not a UUID, is null or zero, accompanies `replay`, or appears on
`unsubscribe` or `message` is `malformed`; an unknown id that is well formed is
accepted and answers `resync`. On a channel without history a `resume` answers
`resync` with no `head`.

### History limits

Each scope is bounded by its `ReplayConfig`. Two more bounds apply to the
whole hub. A local hub reads them from `websocket.Config`; a distributed hub and a
publisher read them from `websocket.ClusterConfig` and ignore `Config`'s pair, which
must still be in range:

- `MaxHistoryScopes` (default 1,024, 1 to 262,144) caps the scopes with
  retained history per channel, the whole-channel scope included. A scope
  created beyond it evicts the scope whose most recent event expires first.
- `MaxHistoryBytes` (default 256 MiB, 1 MiB to 64 GiB) is the budget for the
  retained history of every channel.

In a configured application these are `Settings.Realtime.Config.MaxHistoryScopes`
and `MaxHistoryBytes` (`realtime.config.max_history_scopes` and
`realtime.config.max_history_bytes`) and, for the Redis realtime connection,
`Cluster.MaxHistoryScopes` and `Cluster.MaxHistoryBytes` of
`infrastructure.RealtimeConnectionSettings` (`cluster.max_history_scopes` and
`cluster.max_history_bytes`), which is the pair a distributed hub and a publisher
use. Set the pair that your hub reads: raising `realtime.config.max_history_bytes`
has no effect on a hub on the Redis connection.

Construction (`websocket.New`, `websocket.NewDistributed`,
`websocket.NewPublisher`) refuses a registry whose worst case exceeds
`MaxHistoryBytes`. The worst case is the sum over the channels with history of
`MaxHistoryScopes` times the scope estimate: `Bytes + 512 x Messages + 1 KiB` for
a distributed hub and a publisher, and `2 x Bytes + 512 x Messages + 1 KiB` for a
local hub, which also holds the decoded payload of each event. The error names
the channel with the largest worst case, never a room, and the ways out: lower
`ReplayConfig.Bytes` or `Messages` of that channel, lower `MaxHistoryScopes`, or
raise `MaxHistoryBytes`. `MaxHistoryScopes` and `MaxHistoryBytes` are not part of
the namespace policy and change with an ordinary deploy. A channel's `ReplayConfig`
is part of it, so on a deployed distributed namespace lowering it needs the cutover
of the [distributed guide](websocket-distributed.md#rolling-deploys-and-cutover).
At runtime, `ReplayConfig` bounds each scope and `MaxHistoryScopes` each
channel. A local hub also evicts whole scopes if its accounted history bytes
exceed `MaxHistoryBytes`. Redis uses the byte estimate only at construction. At the
defaults a distributed deployment fits when the estimates of all its channels with
history sum to at most 256 KiB. The table is the distributed estimate:

| `ReplayConfig` of one channel | Per scope | Worst case at 1,024 scopes | Largest `MaxHistoryScopes` for 256 MiB |
| --- | --- | --- | --- |
| 8 messages, 32 KiB | 37,888 B | 37.0 MiB | 7,084 |
| 100 messages, 256 KiB | 314,368 B | 307.0 MiB, refused | 853 |
| 1,024 messages, 4 MiB | 4,719,616 B | 4,609.0 MiB, refused | 56 |

A user who can relay into more than `MaxHistoryScopes` rooms of one channel
evicts other users' scopes on that channel, and their resumes answer `resync`.
`HistoryEvictions` counts those evictions.

## Presence and lifecycle hooks

`WithPresence(privateChannel, generatedSafeDTOJSON, mapper)` produces a typed
presence declaration. Register its `Channel()` and use its trusted server-side
`Members(ctx, hub, target)` helper for typed results. The mapper explicitly chooses
public fields; persistence models are rejected by the JSON contract. Stored state
contains only safe DTO bytes, opaque member IDs and immutable subject references.

Local member identity includes guard, provider and stored model identity. Tabs
share one member with a connection count within that exact channel/room. First
join emits `presence_joined`; count/data changes emit `presence_updated`; final
leave emits `presence_left`. The subscription reply contains the current bounded
member list. New subscriptions refresh the member DTO from their fresh subject.
Local counts describe one Hub. Distributed hubs use the shared authority described
in the [distributed presence guide](websocket-distributed.md#presence-and-revocation).

`WithHooks` supplies typed `Joined` and `Left` callbacks. Joined runs before
subscription admission. A successfully returned join gets exactly one leave,
including cancellation before admission commits. A failed join is responsible
for its own partial domain effects. Left receives room/connection/subject-reference
metadata, never a cached authentication model. Cleanup removes membership before
calling Left. An unsubscribe hook failure does not undo that removal: the client
is answered `unsubscribed` and, like a disconnect cleanup failure, the failure
increments operational failure counts.

## Bounds and ownership

Start with `DefaultConfig`. It bounds connections (10,000 per process, 64 per
client address, and 8 per verified subject holding private subscriptions),
subscriptions, inbound (64 frames) and outbound (256 frames) queues, frame/payload
parsing, callback/write timeouts, presence members and member DTO bytes. Queued
bytes are enforced when they are queued: `MaxQueuedBytes` (default 1 MiB) bounds
one connection's inbound, outbound and pending-admission frames and
`MaxTotalQueuedBytes` (default 256 MiB) bounds all connections. Exceeding a
connection's own budget disconnects that connection. Exhausting the hub budget
disconnects the connections actually holding it, largest queue first, releasing
their queued bytes at once, so a reading subscriber whose own queue is small is
not disconnected because others stopped reading; the connection being enqueued to
is disconnected only when it holds the most. Publishers never block. Presence limits
must fit a single subscription response. One reader, serialized writer, sequential
operation worker and one maintenance timer (pings, authorization refresh, cluster
lease renewal) own each connection. Frame overflow closes the socket even while
an application callback is still exiting.

A connection limit is easy to reach without noticing: each browser tab holds a
connection, everybody in an office shares one address, and IPv6 counts per /64
network. The answer is 503, but a browser reports only a failed connection; the limit
per subject answers `capacity_exceeded`. The hub logs `WebSocket connection limit reached` with the
setting (`max_connections`, `max_connections_per_ip`, `max_connections_per_subject` or
`cluster.max_connections`), its value and the number of refusals so far, for the first
refusal of each minute. `Snapshot` and the metric `foundry_realtime_refused_total`
count them; a refusal of the whole cluster counts as `max_connections`. Plain sockets count theirs in `foundry_plain_socket_refusals_total`.

`MessageRate` (default 128 frames per second) is a per-connection token bucket
with a burst of `Requests`, refilled continuously and measured on the monotonic
clock, so wall-clock steps never refill it or disconnect clients. Every frame,
including malformed input, consumes a token. `DescribeClient` exports
`inbound_queue` and `message_rate`; generated TypeScript clients keep at most
`min(subscriptions, inbound_queue)` operations in flight, reject locally with
`rate_limited` before exceeding the rate, and treat uncorrelated error replies as
non-fatal (only `unsupported_version` closes the client).

Callbacks, codecs and custom error inspection isolate panic and Goexit. Framework
error traversal is bounded to 256 nodes and 64 levels per inspection. Cyclic or
oversized handler errors return `operation_failed`; malformed room codec results
remain `malformed`. Transient cluster failures fail only their operation with
`unavailable` and mark the hub degraded until an operation succeeds; see the
[distributed guide](websocket-distributed.md). Custom error methods must still return.
Deadlines
cancel contexts, but cannot kill arbitrary Go code. A callback ignoring cancellation
retains connection/public-operation capacity and dependencies until actual exit.
`Stop` permanently seals admission, cancels operation contexts and drains queued
writes within `DrainTimeout`; `Done` waits for actual cleanup. Self-wait from an
active callback returns `fault.Cycle`. Ordinary connection failure can discard
pending output; shutdown drain does not promise delivery to a non-reading peer.

`Snapshot` reports local counts without credentials or model objects, including
queued bytes, operation overloads and (distributed) stream state. `Hub.Probe(ctx)`
is an I/O-free readiness check: it fails while stopping, after a terminal fault or
while a distributed hub's fan-out stream is not subscribed. Protect any
operational endpoint exposing channel/member inspection. `Registry.Channels()`
returns owned, deterministic metadata from the runtime's exact descriptors for
the shared client-contract exporter.

The [protocol test client](../../testkit/websocket/client.go) performs bounded real
HTTP/WebSocket I/O for independent fixtures. Verification covers typing, room
isolation, protocol failures, origin policy, auth freshness, safe presence,
cancellation/races, native kernel ownership and the common compiler/editor gate.

HTTP GET downloads can use the same token binding through
[ticket-authenticated routes](authentication.md#ticket-authenticated-routes).
WebSocket tickets remain in the offered subprotocol, never the WebSocket URL.
The shared redemption owner retains the same 401 and 503 classification.
