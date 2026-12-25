# Worker operations and failed jobs

The existing [jobs engine](jobs.md) owns typed dispatch, Redis reservations,
automatic retries, backoff, leases and shutdown. These operational APIs reuse that
engine and the application's configured logger, connections and CLI lifecycle.

## Defaults and concurrency

| Setting | Default |
| --- | --- |
| Execution attempts per cycle | 5 total |
| Backoff after failures | 5 seconds, 30 seconds, 1 minute, 5 minutes |
| Additive jitter | Uniformly selected from 0 to max(1 second, delay/5) |
| Attempt timeout | 5 minutes, including preparation and middleware |
| Concurrent jobs per worker | 4 |
| Reservation lease / heartbeat | 30 seconds / 5 seconds |
| Idle polling | 100 milliseconds, doubling to 1 second while idle |
| Graceful drain on shutdown | 5 seconds |
| Backend failure backoff cap | 30 seconds |
| Retained terminal jobs | 7 days |
| History | Last 64 transitions per job |

`jobs.DefaultPolicy(queue)`, `DefaultWorkerConfig` and `DefaultQueueConfig` own
these defaults. Retry delays beyond the backoff slice reuse its last delay.
Queue capacity defaults to 4,096 live (unfinished) jobs and 64 MiB of accounted
envelope storage; a full queue returns the retryable `jobs.ErrQueueFull`
(`fault.Overloaded`). Terminal records are retained separately, with a default
limit of 65,536 (`MaxRetained`). Eviction normally removes the oldest independent
terminal records first, followed by finished workflows. Quarantined
charges and records awaiting Redis cleanup can exceed retained limits.
Unfinished jobs are never evicted.

Redis expiry maintenance removes up to 128 expired workflow groups and examines
up to 128 expired independent records per pass. A group leaves only after Redis
verifies all its retained members. Redis cannot prove a record is independent
while more than 128 workflow groups remain in the queue's catalog, regardless
of their age or state, or when the proof requires reading more than 1 MiB of
workflow group data. Redis defers removing expired independent records in either
case. Retention pressure can then evict a finished workflow ahead of an
independent record, allowing the workflow to run again on replay. An expired
independent record still counts toward retention and deduplicates replays of
its envelope until Redis removes it. Enqueue, reserve, and finish proceed while
cleanup is deferred.

If replay is the first Redis call to discover that a job's reservation expired
and its attempts are exhausted, Redis can acknowledge the replay as a duplicate
and evict the job in the same call. For example, this can happen with
`MaxRetained=1` and a finished one-step workflow. The memory backend has no
catalog proof limit and applies expiry and eviction before checking replay identity.

Each worker runs a bounded number of goroutine reservation loops. Active work has
a heartbeat goroutine; channels coordinate its completion and cancellation.
Redis remains the shared queue authority across processes. The memory adapter is
local and non-durable. Multiple worker processes can subscribe to the same queues.
Redis durability depends on its persistence/failover configuration.

Timeouts cancel context; they cannot terminate a handler that ignores cancellation.
Its slot and owned dependencies remain live until actual exit. Backend failures
(including Redis client overload) never stop the worker. Reservation loops log a
redacted diagnostic, back off with jitter up to `FailureBackoff`, and retry.
With failure logging enabled, the heartbeat allows one renewal-failure log in
flight and skips additional logs while it is pending. After a renewal error,
the heartbeat retries within the last confirmed lease window.
A lost lease cancels only its own handler while the other reservation loops keep running.

On shutdown the worker drains: it stops reserving, lets admitted handlers finish
within `DrainTimeout` while their heartbeats continue, then cancels the rest and
releases them with a refunded attempt. Keep `DrainTimeout + OperationTimeout`
within the application's `ShutdownTimeout - StopDelay`; assembly rejects a
configuration that does not fit.

## Failure logging and hooks

Configured workers and `jobs.WorkerModule` borrow the application's logger.
`Worker.Config.FailureLog` defaults to true. Disable it through settings or the
generated `SettingsConfigKeys().Worker.Config.FailureLog` override when supplying
another logging policy. Standalone `jobs.NewWorker` accepts
`jobs.WithWorkerLogger(logger)` and does not select a global logger implicitly.

An ordinary failed attempt emits WARN when requesting a retry, or ERROR when
requesting terminal failure. Backend/finalization failures emit ERROR. Successful
work, ordinary rate-limit release and normal cancellation are not failure logs.
An attempt interrupted by shutdown is released with a refund and stays quiet;
its handler never observed completion, so it is not counted as a failure.
A backend operation the worker survives logs `job backend operation failed` at
ERROR with `operation` (reserve, start, renew, or archive for a failure sink that
returned an error), `queue` and a redacted
`diagnostic` (Go type names and fault codes, never error text).
Fields include job ID/name/version, queue, attempt/max attempts, manual retry cycle,
safe reason, requested state, retry delay and whether finalization was acknowledged.
`requested_state` describes the worker's requested transition: a concurrent cancel
can take precedence at the backend. `finalized=false` means no confirmed completion;
inspect the queue before making recovery decisions.

A repeating `Redis job state or operation is invalid` means queue state failed
validation and could not be safely isolated. Workflow corruption and uncertain
membership remain fail-closed. Independently corrupt records can be moved aside
by bounded indexed scans, under the [quarantine rules](#independent-record-quarantine).
A direct invalid-target operation changes nothing. There is no automatic repair.

The logger never receives the payload, raw error, panic value, reservation owner
or retry token. In a `development` or `testing` environment
`http.failure_text.enabled` adds the error's text as `error_text`; see
[local failure text](production-diagnostics.md#local-failure-text). Context-aware handlers retain framework correlation. Existing log
channels own file rotation and retention. Attempt logs are emitted after finalization;
a custom logger panic/Goexit cannot turn completed work into another execution.
A log handler used by workers must not block. Use the configured
[asynchronous sinks](logging.md#asynchronous-sinks) for slow destinations.
Renewal and expiry cancellation continue while a renewal-failure log is blocked.
Finalization waits for that log to return, so the reservation can expire before
the worker confirms completion. The worker keeps its slot and shutdown ownership
through the wait.

For domain-specific diagnostics use `jobs.Middleware[Payload].Failed` with
`Definition.DeclareWith`, or `application.JobWith` in configured assembly. The
constructor returns a typed handler and `jobs.HandlerOptions[Payload]`. `Failed`
receives the actual error for each failing middleware/handler invocation; it is
not a once-only terminal-failure callback and does not cover malformed payloads
or unknown versions. Its context is that of the attempt, so it is already done after
a timeout or cancellation; write with
`context.WithTimeout(context.WithoutCancel(ctx), limit)`. Explicitly select safe fields rather than logging arbitrary
errors or DTOs. `jobs.Current(ctx)` exposes job identity, attempt and retry cycle.

To act once when a job failed for good, for example to mark a row as failed,
[give it a catch job](jobs.md#recipe-job-failed-for-good).

Observation reporters and trace exporters remain optional and separately configured.
Default failure logging does not require enabling observability or adding a reporter.

## Inspect and explicitly retry

`Definition.Inspect` and `Bound.Inspect` preserve payload-specific IDs. The explicit
heterogeneous `Dispatcher.Inspect` and `Dispatcher.List` support operator tools.
Full records contain private payloads. `Record.Summary()` returns only operational
metadata and a retry token when the record is eligible.

`Welcome` is your job payload struct; `WelcomeJob` is its `jobs.Definition[Welcome]`, whose jobs use the `communications` queue. `id` is the retained `jobs.ID[Welcome]` of the job to inspect.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `jobs`.

Inputs: `ctx context.Context`, `dispatcher *jobs.Dispatcher`, `id jobs.ID[Welcome]`, `WelcomeJob jobs.Definition[Welcome]`.

For a retained independent failed job:

<!-- compiled-source: tests/fixtures/consumer/background/guide_retry.go#jobs-operations-1 -->
```go
found, err := WelcomeJob.Inspect(ctx, dispatcher, id, "communications")
if err != nil {
	return false, err
}
record, present := found.Get()
if !present {
	return false, jobs.ErrNotRetryable
}
token, err := record.RetryToken()
if err != nil {
	return false, err
}
// Save token before executing the operator-approved action.
changed, err := WelcomeJob.Retry(ctx, dispatcher, id, "communications", token)
if err != nil {
	return false, err
}
```

`changed=true` with no error means this request reopened the job. `changed=false`
with no error confirms that the same token was already applied. Any error is not
proof of acceptance. Reconcile uncertain network or output failures using the
**same saved token**, never by fetching a fresh token and blindly retrying again.
The token identifies an observed failed state; it does not authorize the operator.

The atomic transition preserves the original job ID, exact payload, envelope
version, policy, attribution, uniqueness declaration and bounded history. It clears
terminal time, resets attempts to zero, increments `Record.Retries` and makes the
job immediately eligible. `jobs.Current(ctx).Number` starts again at one;
`.Retry` identifies the manual cycle. Use the stable ID for side-effect idempotency.
No new enqueue uniqueness window is created, and existing outbox dispatch IDs
continue to deduplicate against the same retained record.

A repeated token cannot reopen that cycle's later failure. A token from an older
cycle conflicts after another manual retry has been applied. Missing/expired,
waiting/running, successful, cancelled and workflow-member jobs are ineligible.
Manual retries are capped by `jobs.MaxManualRetries`. History and terminal retention
remain bounded; retried active work is not expired using its prior terminal time.
The queue applies its live entry and byte limits before reopening a job.
`jobs.ErrQueueFull` leaves the job failed and the saved token valid.

Permanent errors suppress automatic retries, but an operator may explicitly retry
after remediation. Retrying does not prove that a previous side effect failed.
Workflow members are deliberately rejected: replay the appropriate application
workflow using its existing idempotency and authorization rules rather than
silently resurrecting cancelled dependants.

Built-in memory and Redis backends implement the optional `jobs.RetryBackend`.
Custom backends without `jobs.RetryBackend` return an explicit error on manual
retry. Both built-in adapters compare the failed state
atomically; concurrent submissions of one token apply at most once. Redis does
not automatically repeat an ambiguous mutation.

## Application CLI

Register `jobs/command.Declaration` in the application's existing `cli.Registry`.
Its constructor receives `foundation.Resolver`; resolve `application.Services`
with `application.FromResolver` and return `services.Jobs`. See the executable
[consumer declarations](../../tests/fixtures/consumer/background/operations.go).
Parse before building services, register the existing `cli.Module` and run
`app.Run(ctx, foundation.CLI)`. The development `go tool foundry` binary cannot
discover or boot an application's business registrations automatically.

For an application binary exposing this declaration:

```sh
./service jobs failed --connection background --queue communications --format json
./service jobs inspect --connection background --queue communications --id JOB_ID --format json
./service jobs retry --connection background --queue communications --id JOB_ID --token RETRY_TOKEN --format json
./service jobs stats --connection background --queue communications --format json
./service jobs retry-failed --connection background --queue communications --confirm [--name welcome --version 1]
./service jobs flush-failed --connection background --queue communications --confirm
./service jobs forget --connection background --queue communications --id JOB_ID
./service jobs clear --connection background --queue communications --confirm
```

Use the actual ID and `retry_token` returned by inspection. Connection and queue
may be omitted to select their configured defaults. Unknown explicit names fail;
they do not fall back. `failed` returns one bounded page (default 20, maximum 100).
Pass its `next` cursor with `--after`; filtered pages can be empty while a next
cursor exists. `inspect` includes bounded history. Output never includes payloads,
raw errors, secrets or reservation owners.

`stats` reports queue depth (`waiting`, `delayed`, `blocked`, `leased`, `failed`,
`retained`, `quarantined`) from indexes and counters without reading payloads
(`Dispatcher.Stats`, optional `jobs.StatsBackend`). The bulk operations walk the
whole queue in bounded pages and require `--confirm`; `--name`/`--version`
narrow them to one job schema. `retry-failed` (`Dispatcher.RetryFailed`) retries
each independent failed job with the token of the failure it observed, so a
concurrent change is skipped, never overwritten; workflow members, jobs at their
manual retry cap and names this binary does not register are skipped.
`flush-failed` (`Dispatcher.FlushFailed`, optional `jobs.FailedForgetBackend`)
removes independent failures only while each matches the failure that was listed.
`forget` (`Dispatcher.Forget`, optional `jobs.ForgetBackend`) removes a retained
terminal independent record by exact target. Both delete the deduplication
identity, so a later dispatch or outbox republication of that ID is accepted as
new work. `clear` (`Dispatcher.Clear`) requests cancellation of
every unfinished job: waiting and blocked jobs end as cancelled immediately and
running handlers receive cancellation; records stay retained and inspectable.
Each page's changes are confirmed independently; an error leaves earlier pages
applied. Built-in memory and Redis backends implement these optional interfaces.

Retry output reports `acceptance=confirmed` only when the backend confirms the
operation, including a deduplicated retry. An output failure may follow successful
mutation. Operator permissions, shell access and audit of who approved replay
belong to the application's deployment; tokens are concurrency guards only.

## Independent-record quarantine

Redis quarantines a corrupt record only after proving it is independent of every
active and retained workflow. The proof checks all ordinary members, completion,
catch, and finally references in the existing group catalog. It examines at most
128 groups and 1 MiB of encoded group data, with the existing 64 KiB bound per
group. An incomplete or invalid catalog means unknown membership and fails
closed. A record with any workflow field is never quarantined. The immutable
envelope contains no workflow identity and is not used as proof.

Individual deletion uses this same proof, even for a structurally valid record.
Forget, direct/list expiry, retention, and independent eviction cannot infer
ownership from absent `workflow` or `position` fields. Unknown membership fails
closed without deleting or refunding anything. Consequently a catalog over either
proof limit can also block deletion of healthy independent terminal jobs.

Ready scans, expired-lease maintenance, terminal retention, eviction, and ordinary
lists can discover quarantine. An exhausted 128-entry ready window commits safe
quarantine progress but reserves nothing until the earliest valid candidate can
be established. A recovered lease cannot jump older unseen ready work.
Before reserving a workflow candidate, Redis checks its ownership and position
against its group. A mismatch rejects the call before writes; this does not scan
other member records or freeze a group because of unrelated corruption.

Quarantine removes scheduling, lease, and terminal-retention index entries. It
keeps the raw record, envelope, deduplication identity, uniqueness window, and all
accounting charges. The first-quarantine timestamp stays fixed. Ordinary expiry
of a uniqueness window still occurs. Group cleanup never quarantines: it validates
all members and removes them with their group. Missing members retain their group
and fail closed, including groups partially retired by an earlier framework version.

Use the application's existing command declaration:

```sh
./service jobs quarantined --connection background --queue communications --limit 20 --format json
./service jobs quarantined --connection background --queue communications --limit 20 --after JOB_ID
```

`Dispatcher.Quarantined`, optional `jobs.QuarantineBackend`, and
`jobs.QuarantineOptions` provide the same bounded read. See
`QuarantinedWork` in the [consumer operations](../../tests/fixtures/consumer/background/operations.go).
Pages contain only `id` and `quarantined_at`, with `next` when another scan may be
needed. Follow `next` even after an empty page. Cursors use the existing identity
index and remain valid when a prior identity disappears. The memory backend
returns an empty page. Custom backends without this capability return an error.

The quarantine read does not decode records or run maintenance. It remains usable
when unrelated workflow corruption blocks ordinary operations. Normal lists omit
quarantined records. Direct inspect, cancel, renew, start, finish, retry, forget,
and re-enqueue reject quarantined identities. Bulk clear, retry-failed, and
flush-failed cannot act on them. There is no quarantine delete, release, repair,
or replay command.

`stats.quarantined` counts markers. Failed and retained counts preserve their
original charges, including quarantined work. Blocked becomes an upper bound that
also includes quarantined live charges. Quarantined live work can exhaust queue
capacity indefinitely. Retained quarantine can exceed normal retention bounds and
cause eviction of other healthy terminal records. Do not interpret a quarantine
count as a refundable live, failed, or retained count.

Workflow corruption can still stall the queue, including a corrupt blocked
successor reached by lease expiry. Independent corruption can also stall when its
membership cannot be proved within the limits. Present but semantically invalid
envelopes and coherently forged multi-key data are not repaired. Protect Redis
queue keys from unrelated writes and investigate before recovery. Snapshot and
reconciliation decisions belong to the operator; never infer a safe refund from
a corrupt record or delete shared Redis data to clear a stall.

## Queue depth metrics

`jobs.NewDepthMonitor(interval, targets...)` samples `Dispatcher.Stats` for each
`jobs.DepthTarget{Connection, Queue, Dispatcher}` in the background (`Run`) and
serves the latest `jobs.QueueDepth` readings without I/O (`Snapshot`): the
connection, queue, `QueueStats`, sample time and whether the last sample
succeeded. Configured applications with observability enabled run one monitor
over the default queue of each job connection and export it as the `foundry.jobs`
collector (see [observability](observability.md)). Only processes running the
worker or scheduler kernel (or started without selecting a kernel) sample, so
HTTP replicas and CLI commands add no queue-authority load.

## Durable failed-job archive

`jobs/archive` keeps terminal failures beyond queue retention. `archive.New(db,
schema, clock)` is a `jobs.FailureSink`: attach it with `jobs.WithFailureSink`
(standalone workers) or `jobs.RegisterFailureSink` (every worker of a dispatcher),
or enable `worker.archive.enabled` with `worker.archive.database` and
`worker.archive.schema` in a configured application. Apply `archive.Migrations()`
(table `foundry_failed_jobs`) to that schema; `000002_store_original_envelopes`
stores each envelope as its original transport bytes (bounded by
`jobs.MaxEnvelopeBytes` before writing), so `Store.Retry` decodes exactly what
the queue carried. After the queue confirms that it applied `jobs.Failed`,
the worker records the complete envelope (payload included), queue,
reason, attempts, exceptions and manual-retry cycle. Drain archive-writing
workers whose archive uses an execution-and-cycle unique key before applying
`000003_scope_failed_jobs_to_queue`. Start workers that write with the
queue-scoped key after applying it. The migration keeps existing rows and makes
the archive unique per queue, execution and cycle. A worker whose write does
not match the schema logs the archive error and leaves the failure unarchived.

One archive serves one job namespace. Use separate archive tables for
different applications or job namespaces.

Recording is bounded by `OperationTimeout`, logged as a backend failure
when it fails and never changes the job's outcome; a crash between finalization
and recording can miss an entry. A failure is recorded when a worker's finish
confirms it, including a finish that arrives after the job's lease expired at an
attempt or delivery limit (the queue then reports the failure to that lease
once). It is not recorded when no worker returns for the job, for example when
the process died during the final attempt; the queue's failed record still
exists until retention removes it. For a failure reported after the lease
expired, the reason is the queue's (`AttemptLimit` or `DeliveryLimit`) whatever the
attempt itself concluded, the handler may have run to completion, and `Exceptions`
includes the returning attempt's own error although the queue's record does not
count it. Recording stays at most once.

`Store.List` pages entries newest first by `(failed_at, id)` (safe metadata,
never payloads). `Page.Next` is an `archive.Cursor` carrying the last entry's
position. The cursor still works if that entry was pruned. Pass it as
`ListOptions.After` with the same `Name` filter
(`archive.ParseCursor` restores a printed cursor).
`Store.Retry` re-dispatches an entry as a new job through
`Dispatcher.Redispatch` (fresh execution ID, immediate availability, no
uniqueness window or retry deadline) and records `RetriedAt`, and `Store.Prune` deletes entries
older than a cutoff in bounded batches. When the queue may have taken the new job
although an error is returned, `Redispatch` and `Store.Retry` return its ID beside
the error; the ID is zero after a refusal such as `jobs.ErrQueueFull`.
`failed-jobs retry` writes such an ID with `acceptance=unknown`; inspect that job
before retrying again. `failed-jobs list` shows a recorded `RetriedAt` as
`retried_at`. Register
`jobs/archive/command.Declaration` for the `failed-jobs list|retry|prune`
commands; configured applications resolve the store with
`services.JobArchive()`, include `archive.Migrations()` in `app.Migrations()`, and
can prune it on a schedule through the [housekeeping schedule](production-operations.md#housekeeping-schedule).

## Redis queue storage layout

Redis queues require layout 3. Empty queues initialize in layout 3. Unsupported
layout markers fail closed without writes; no layout migration
command exists. Queues with a different stored policy still return `jobs.ErrQueuePolicy`.
Do not reset layout markers or delete quarantine markers to bypass a rejection.

Layout 3 reserves `:finished` for independent terminal maintenance. Terminal
workflow members retain their records, envelopes, identities, and charges until
their group owns cleanup through `:workflows` and `:workflow_finished`.
There is no additional group-member index. A terminal member found in
`:finished` fails closed without detaching or rewriting it. Workflow groups must
contain both `catch` and `finally` as strings; an empty string means no callback.

Envelopes live only in the separate envelope hash. Mutable records with an
embedded `envelope` field are invalid. Independent malformed records can be
quarantined after the existing bounded ownership proof; malformed workflow
members fail closed. Quarantine preserves raw evidence until operator resolution.

These records have no automatic Redis TTL. Terminal retention runs during queue
operations; unfinished jobs and members of unfinished workflows can remain
indefinitely. Prevent old writers or snapshot restores from reintroducing removed
shapes. See the [queue policy](../../jobs/queue_config.go) and
[Redis transitions](../../redis/jobs.lua) for retention and capacity bounds.

## Rollout and limits

Every envelope uses format 3, as described in [job trace envelopes](job-trace-rollout.md).
Sparse records without retry metadata use cycle zero. Lua validates history
array elements before any mutation,
and every record read requires its stored or staged envelope.

Mutable records and history entries accept only their exact canonical field
names. Unknown fields and case variants such as `At` reject before mutation;
`position` without `workflow` is invalid. Redis wire integers, including all
millisecond timestamps and accounting totals, must be nonnegative and at most
99,999,999,999,999. Lua and Go enforce that ceiling so Redis cjson never emits
exponent-form integers that Go cannot decode. The ceiling does not change opaque
application payloads or envelope serialization. A transition that would exceed
it fails before writes. Signed zero (`-0`) is invalid in every field checked by
the shared integer validator, including history attempt/retry and record fields;
ordinary zero remains valid wherever the field's range permits it.
Quarantine inspection in both built-in backends runs no
maintenance, including lease expiry, retention, accounting or workflow advancement.

There is no queue dashboard, autoscaling controller or automatic failed-workflow
recovery. The framework owns queue execution and the reusable operator commands;
the boilerplate supplies domain declarations, configuration and the CLI entry point.

