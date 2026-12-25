# Transactional outbox

<a id="agent-entry"></a>
## Agent entry

- [Enqueue an event](#recipe-enqueue-event)
- [Reload a typed message](#recipe-reload-event)
- [Configure an event destination](events.md#recipe-durable-events)
- [Enqueue a typed job](jobs.md#recipe-enqueue-job)

## Overview

An outbox stores a message in the same transaction as its business write. A
successful enqueue returns a typed message ID; the outer transaction still owns
commit or rollback. Enqueue does not invoke listeners or establish delivery.
The [shared publisher and typed job/event delivery](jobs.md#transactional-publication) relay committed rows to the durable queue.

<a id="recipe-enqueue-event"></a>
## Register once, publish a concrete DTO

`models.Plain` is your application model with a typed `ID`; `RecordCreated` and `PublicationService` are the payload DTO and service declared in [typed events](events.md#recipe-declare-event) and [durable event assembly](events.md#recipe-durable-events); `Durable` is the producer's typed `foundation.Key` and `Bus` the key of the `events.Bus`. Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `database`, `events`, `foundation`, `model`, `outbox`, `value`.

`consumer.domain` in the block below is the example application's own destination name; use your own application-owned destination.

Configured applications declare the destination in
[durable event assembly](events.md#recipe-durable-events). Advanced foundation
providers register the same typed producer through `events.RegisterOutbox`:

<!-- compiled-source: tests/fixtures/consumer/eventqueries/durable.go#register-event-outbox -->
```go
func RegisterEventOutbox(r *foundation.Registrar) error {
	return events.RegisterOutbox(r, Durable, Bus, "consumer.domain")
}
```

`Bus` is the service key registered through `events.Module`. Its topic/listener
declarations remain the schema registry. `RegisterTopic` declares a schema when
the producer has no in-process listeners. Provider construction performs no I/O
and rejects repeated durable destinations, even across different buses or public
service keys. Independent applications have independent constructed producers.
Direct owners can use `PrepareOutbox(destination, bus)` and are responsible for
their own destination configuration.

The service constructed in [durable event assembly](events.md#recipe-durable-events)
enqueues using the business transaction. A model observer can use the same call
with its `orm.Changes[models.Plain]` stored snapshot:

<!-- compiled-source: tests/fixtures/consumer/eventqueries/guide.go#enqueue-event -->
```go
func (s *PublicationService) Enqueue(ctx context.Context, tx *database.Tx, id model.ID[models.Plain]) (outbox.ID[RecordCreated], error) {
	return Created.Enqueue(ctx, tx, s.producer, RecordCreated{ID: id})
}
```

The ID is `outbox.ID[RecordCreated]`. An unrelated payload ID or model ID cannot
be passed to its typed reload. Passing a pool instead of `*database.Tx` to enqueue
fails compilation. The framework's internal ORM declaration and shared query core own
the INSERT, codecs and hydration; application code does not build SQL or envelopes.

## Commit, rollback and cancellation

Payload and immutable attribution are captured during enqueue. Later changes to
the caller's maps, slices or context do not replace that stored snapshot. Payloads
use the same strict typed JSON facility as ordinary events. Custom JSON methods
must be pure, concurrency-safe and return owned values.

The model write and outbox row commit together. Outer rollback removes both;
savepoint rollback removes its own records. Failure after enqueue, including a
later model observer failure, still rolls back the row. A storage error fails the
write transaction. Ordinary `AfterCommit` remains a separate process-local option
and does not provide crash durability.

An ID returned before outer commit is not a commit receipt. Retain the database's
explicit committed/unknown outcome semantics after a commit error; do not blindly
repeat business work. Delivery will be at least once, so receiving work must be
idempotent. Origin records attribution, never reusable authorization credentials.

<a id="recipe-reload-event"></a>
## Typed reload and model fields

`Payload` reloads a stored event by its outbox ID:

<!-- compiled-source: tests/fixtures/consumer/eventqueries/guide.go#reload-event -->
```go
func (s *PublicationService) Payload(ctx context.Context, db database.Executor, id outbox.ID[RecordCreated]) (value.Optional[RecordCreated], error) {
	result, err := Created.Find(ctx, db, s.producer, id)
	if err != nil {
		return value.Optional[RecordCreated]{}, err
	}
	stored, present := result.Get()
	if !present {
		return value.Optional[RecordCreated]{}, nil
	}
	payload, err := stored.Payload()
	if err != nil {
		return value.Optional[RecordCreated]{}, err
	}
	return value.Set(payload), nil
}
```

Reload selects the expected destination, topic and schema version along with the
ID. A foreign address does not match. The concrete schema is checked again on
persisted data; malformed payloads or provenance fail without listener dispatch.
`Payload` returns a fresh decoded value. `Origin`, `CreatedAt` and `ID` expose the
captured metadata without exposing the heterogeneous storage envelope.

A handwritten model may store an `outbox.ID[RecordCreated]` field. The
[consumer model](../../tests/fixtures/consumer/eventqueries/event_link.go) verifies
typed assignments, predicates and hydration retain that payload owner. UUID
behavior comes from the existing model ID implementation. `outbox.Message[E]`
is its exported type marker so codecs can name the complete Go type;
it does not contain a payload or represent a delivered message.

## Explicit framework migrations

Add `outbox.Migrations()` once to the definitions passed to `migrate.New`, together
with application and plugin definitions. Execute them through the ordinary
migration command. Creating an outbox producer never runs migrations or synchronizes
schema. Keep applied definitions unchanged; outbox schema changes arrive as new migration IDs.
A configured application with `features.outbox.enabled` registers these
definitions itself; run its migration command.

The table follows the connection's selected database schema, like ordinary model
tables. Migration execution and producers must target the same intended schema.
The fixture tests apply these unchanged definitions in unique isolated schemas
with [passing-test cleanup](contributing.md#postgresql-acceptance);
the separate migration-runner tests cover locking and history behavior.

Publication state is added by additive migrations; earlier migrations stay unchanged. Polling, queue acceptance and event delivery are covered in the
[jobs guide](jobs.md); publication success and handler success are distinct.

Migration `000003_add_claim_indexes` adds two partial indexes: one on
`(created_at, id)` for pending rows, serving the publisher's multi-route claim,
and one on `(published_at, id)` for published rows, serving retention pruning.
It uses `CREATE INDEX IF NOT EXISTS`, so operators of a very large existing table
can build both indexes with `CREATE INDEX CONCURRENTLY` beforehand instead of
holding a write lock while the migration runs.

Migration `000004_index_failed_messages` adds a partial index on `(created_at, id)`
for failed rows, serving `outbox failed` and `outbox requeue`. It also drops
`foundry_outbox_order`, the index of the first migration on
`(kind, destination, created_at, id)`. Only the list and the requeue of failed
messages of one kind could use it, and the new index serves them now. An SQL
statement of your own on `foundry_outbox` that filters by `kind` needs its own index.
Producers and the publisher wait while the table is read once, 0.1 seconds with 300,000
rows. On a very large table, build the index beforehand. The migration then keeps it, and
builds it again when your build failed and left it invalid:

```sql
CREATE INDEX CONCURRENTLY foundry_outbox_failed ON foundry_outbox (created_at, id) WHERE publish_state = 'failed';
```

The migration also waits for each open transaction that has used the table, and producers
and the publisher wait with it. After the runner's `StatementLockTimeout` (10 seconds by
default) the migration fails. Nothing of it stays, so end that transaction and run the
migration again.

## Publisher throughput, backoff and deployment

Each poll locks up to `MaxInFlight` (default 16) due rows across every route in
one short transaction with `FOR UPDATE SKIP LOCKED`, ordered by creation, and
publishes them with bounded concurrency; order within a batch is not preserved.
The batch's publications share an `OperationTimeout` context. The transaction
reserves a bookkeeping margin (a quarter of `OperationTimeout`, between 1 and 30
seconds) to record the callbacks' outcomes and commit. A callback that returns a
timeout records a failed attempt when the batch commits. Each callback retains
ownership until it returns.
Idle polling starts at `PollInterval` (100ms) and doubles up to
`MaxPollInterval` (1s). Concurrent `PublishOne`/`PublishBatch` callers wait
briefly for a publication slot and then fail with `fault.Overloaded`.

A failed attempt retries after `RetryDelay` (1s) doubled per attempt up to
`MaxRetryDelay` (5 minutes), plus jitter in `[0, max(Jitter, delay/5)]`
(`Jitter` 1s; zero disables it). With the default budget of 1,000 attempts, the
base retry delays total roughly 83 hours before `attempt_limit`, plus jitter
and time spent polling and publishing. On transient SQL, transaction or
publication errors, `Run` logs `outbox publication batch failed` (or a per-message
attempt failure) with a redacted diagnostic through the application logger,
backs off with jitter and continues. After a batch that failed as a whole, such as
during a database outage, the next one follows after at most 5 seconds, or
`RetryDelay`, `PollInterval` or `MaxPollInterval` when one of them is longer. It returns only when its context ends or on
invalid use. Observer failures are logged and never stop `Run`.

`features.outbox.kernels` selects which running kernels also run the publisher
(`http`, `cli`, `worker`, `scheduler`, `websocket`). Empty keeps the default of
publishing under every kernel. Prefer `["worker"]` or `["scheduler"]` so CLI
commands and HTTP replicas do not poll the outbox. A direct owner uses
`publisher.KernelModule`; an application started without selecting kernels
publishes under every kernel.

## Operations: requeue and prune

`Publisher.Stats` counts rows by state. `Publisher.Failed` lists up to 100 of the
oldest failed rows as safe metadata (ID, kind, destination, name, version,
attempts, persisted reason; never payload, origin or error text). Set its
`Selection.Limit` from 1 to 100; zero means 100.
`Publisher.Requeue(ctx, publisher.Selection{...})` makes failed rows pending
again with a fresh attempt budget and immediate eligibility: select every failed
row (zero selection), one `ID`, or one producer `Kind` such as `job` or `event`.
`Publisher.Prune(ctx, cutoff, limit)` deletes published rows completed before
`cutoff`; pending and failed rows are never pruned. Both change at most `Limit`
rows (1 to 10,000, default 1,000) per committed transaction; repeat until a
batch reports fewer rows. Keep the prune retention longer than any window in
which a consumer may reload a message by its outbox ID.

Register `outbox/command.Declaration` in the application's CLI registry with a
constructor returning `services.OutboxPublisher()`:

```sh
./service outbox stats --format json
./service outbox failed --kind job --limit 20
./service outbox requeue --all            # or --kind job, or --id MESSAGE_ID
./service outbox prune --older-than 720h
```

Configured applications can prune published rows automatically with the
[housekeeping schedule](production-operations.md#housekeeping-schedule) (`features.maintenance.outbox.retention`, default 30 days).

`requeue` and `prune` repeat bounded batches. Bulk requeue visits IDs up to the
highest matching failed ID present at the start and requeues rows that are
failed when their batch runs. Each row is requeued at most once per run. A row
in that range that first fails before its batch runs is requeued once. A typed
committed error stops the operation and the reported count includes the batch
that committed.
Delivery remains at least once: the stable destination identity still
deduplicates a row that was accepted before it failed.

## Publication failure classification

Publisher-owned SQL timestamps use microsecond precision regardless of the
application clock's precision. Eligibility reads and successful completion times
round down. A retry deadline adds the attempt's backoff delay to the original completion clock
sample, then rounds up to the next representable microsecond if needed. This
never makes a retry eligible before its intended deadline; rounding can add less
than one microsecond. Polling cadence can add further latency.

`clock.System` and the `temporal` types already carry microsecond precision. A
custom `clock.Clock` may return finer instants; the publisher rounds them as
above. A raw `time.Time` with sub-microsecond data that a caller binds is still
rejected by the strict SQL codecs.

The publisher treats a wrapped `fault.Invalid` error as a permanent failure.
`fault.Missing` (for example a job or event name/version not yet registered in
this process) stays transient: during a rolling deploy another replica may
already declare it, so the row retries with backoff. A job queue policy
mismatch (`jobs.ErrQueuePolicy`, for example a replica configured with a
different `QueueConfig` during a rollout) also stays transient, so a
misconfigured replica cannot permanently fail rows. A refusal by the Redis
queue itself, such as for its stored state (a corrupt record that maintenance
cannot isolate, an unsupported layout or a key of the wrong type), also stays
transient, although a direct dispatch receives `fault.Invalid`: rows are retried
until the queue accepts them or their attempt budget ends. Other failures retry
under the configured attempt budget.
Inspection is bounded and isolates custom error methods: cyclic, excessively
large/deep graphs or methods that panic or call `runtime.Goexit` remain retryable.
Custom `Is` and `Unwrap` methods must return; `Is` must make a shallow comparison.
The original failure stays in the in-process result without storing its text.

`Options.Unique` is checked when a row is published, not at `Enqueue`. A row
that uniqueness refuses is never dropped: it stays pending, is retried and is
accepted after the window ends, unless its attempt budget ends first. See
[uniqueness](jobs.md#middleware-rate-limits-and-uniqueness).

The publisher waits for each post-commit observer to exit before it continues.
Observer errors, panics and `runtime.Goexit` are logged with a bounded diagnostic.
The run continues after the observer exits, and its publication outcome stays
committed.
