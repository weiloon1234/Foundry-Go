# 15 — WebSocket distributed behavior

## Purpose and prerequisites

Prerequisites: [09](09-redis-cache-and-coordination.md), [12](12-jobs-and-worker-kernel.md), [14](14-websocket-channels-and-protocol.md). Reach current Rust realtime feature parity with clear limits on delivery and replay.

Rust references: `src/websocket/mod.rs`, `src/kernel/websocket.rs`, `src/redis`, `src/logging/diagnostics.rs`; `tests/distributed_runtime_acceptance.rs`, `websocket_observability_acceptance.rs`; `blueprints/14-websocket-system.md`.

## Public capability additions

Add validated heartbeat/rate/queue/connection limits, distributed publication, typed client-event relay, acknowledgements, bounded replay options, connection/subject disconnect commands and diagnostics. Presence helpers return typed member records and counts.

Implemented management usage:

```go
err := websocket.DisconnectSubject(ctx, publisher, guard, user.FoundryReference())
```

Subject identity includes the guard/provider namespace and model-specific key. A raw ID cannot accidentally disconnect a different class of authenticated user.

## Implementation slices

1. Heartbeat/pong deadlines, per-connection rate limits, maximum subscriptions, bounded outbound queues and slow-consumer disconnect.
2. Redis fan-out, instance identity and dispatch from HTTP/jobs without direct socket ownership.
3. Presence membership per connection with TTL/heartbeat, safe member metadata and last-connection leave semantics.
4. Distributed subject connection limits and forced disconnect/revocation commands.
5. Client acknowledgements and bounded channel/room replay, with documented ordering and retention.
6. Per-channel/runtime metrics, protected diagnostics and operational failure tests.

## Delivery and recovery semantics

Redis pub/sub is live fan-out and can lose messages during interruption. A channel that declares history keeps bounded history per scope (a room, or the whole channel), and a client may resume from the last event it processed. Resuming is bounded by retention: it is proven only while the history still holds that event, and every other case answers `resync` so the client reloads over HTTP. It is not an event log and gives no recovery after arbitrary downtime. The PostgreSQL/outbox event log, with publication atomic with the business write, is deferred in [25](25-deferred-extensions.md).

Acknowledgements distinguish protocol acceptance from handler completion. A completed client-message acknowledgement means the handler returned successfully; it does not certify that every subscriber received a broadcast. Stable message IDs allow clients to deduplicate replay/live overlap. Do not claim global ordering across publishers or exactly-once delivery.

Presence counts authenticated subjects correctly across tabs/connections. Abrupt process loss expires stale memberships. During Redis failure, do not publish misleading authoritative cluster counts; surface degraded capability. Local and cluster-wide connection limits must be separately named/documented.

Disconnect pub/sub may also be interrupted, so authorization refresh remains a backstop for credential revocation. Shutdown stops upgrades/subscriptions, drains bounded writes and runs cleanup exactly once per connection.

### Resumable subscriptions

The [distributed guide](../docs/guides/websocket-distributed.md) and the [channel guide](../docs/guides/websocket.md#resumable-subscriptions) own the behaviour; this records the design decisions.

- History is per scope with `ReplayConfig` bounds, a per-channel `MaxHistoryScopes` and a namespace `MaxHistoryBytes` that construction checks against the worst case. Entries leave a scope oldest first or the whole scope leaves at once, so a retained event implies every later event of its scope is retained.
- Resume answers `resumed` only when the id is retained in the scope, no broadcast followed it for a room, the replay fits the queue budgets and the handoff to live frames verifies; every other case answers `resync` with one counted reason. A scope that retains nothing cannot prove continuity and answers `resync`.
- For a channel with history, appending to history and publishing the live envelope is one Redis script call, so history and publication agree and an unknown outcome did both or neither. The envelope carries an internal epoch, revision and previous revision that never reach a client; a hub checks the chain per scope and pushes `resync` on a lost frame, an epoch change or an anomaly. No reorder buffer or repair read exists.
- Incarnation is detected without reading anything about the Redis process: the adapter loads the script only through one `MULTI`, `DEL epoch`, `EVAL`, `EXEC` transaction on one connection after `NOSCRIPT`, so a Redis start (empty script cache) always rotates the epoch before any call reads older state. Data replaced under a running server is outside the rule and an operator runs `SCRIPT FLUSH`.
- An application without a channel with history keeps its previous Redis state and commands; layout 2 metadata and layout 1 refuse each other without writing, so an application that gains its first channel with history cuts over like any registry change.
- The typed TypeScript handle owns the safe resume position: unsynced after `fresh`, `resync`, a live `resync`, a handler failure or an inbox overflow; the application loads under a sync token and `followRealtime` owns the reconnect loop. Two assumptions stay with the application: the load reflects at least the `head`, and a handler's promise covers its work.

## Acceptance

Run two server instances with real Redis. Test cross-instance room isolation, live fan-out, replay bounds, duplicate handling, overlapping subscriptions, acknowledgements after success/failure, stale heartbeat, slow consumers, reconnects, process loss, TTL cleanup, multi-tab presence, distributed limits and revocation. Use race tests and frame fuzzing; measure goroutine/queue/memory bounds under churn. Apply the [common gate](README.md#common-completion-gate).

## Implementation and parity review

Milestone 15 passed native verification and consumer review.
The [distributed guide](../docs/guides/websocket-distributed.md) owns concrete APIs,
defaults and failure semantics. No compilation or tests ran between implementation
slices; the complete code, test sources and docs entered the milestone verification/fix cycle.

Rust channel publication, heartbeat, presence TTL, subject limits, forced disconnect,
replay and observability were reviewed against `src/websocket/mod.rs` and
`src/kernel/websocket.rs`. Go reuses the accepted auth, typed room/DTO, Redis pub/sub,
rate limiter, native HTTP, lifecycle and callback-ownership components. Redis authority
operations live in one bounded script; no namespace reset or automatic mutation retry
is exposed. Deliberate recovery policy: only a policy conflict or a failed initial
subscription terminates the hub; a later loss of the fan-out stream marks it
degraded and resubscribes, and the hub never claims continuous fan-out across the
gap (it closes local connections with 1013, or with `RetainConnectionsOnGap` keeps
them and pushes `resync` on channels with history). This text predates the
resumable-subscriptions change and was corrected to what the code does. Safe presence
DTOs refresh on joins, with authorization refreshed independently. Resumable
subscriptions bounded by retention were added after this milestone; the event log
across arbitrary downtime remains deferred to milestone 25.

The [master evidence](00-master-architecture-and-parity.md#milestone-15-verification-and-consumer-review) records the completed gate, review corrections and deliberate delivery limits.
