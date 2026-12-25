# Jobs and the worker kernel

<a id="agent-entry"></a>
## Agent entry

- [Declare and dispatch a job](#recipe-declare-job)
- [Enqueue within a transaction](#recipe-enqueue-job)
- [Keep runs of one job apart](#recipe-job-overlap)
- [Run a follow-up job](#recipe-follow-up-job)
- [Schedule a typed job](scheduler.md#recipe-schedule-job)
- [Mark a row when a job failed for good](#recipe-job-failed-for-good)
- [Wait for a job in a test](isolated-http-tests.md#recipe-wait)
- [Publish durable events](events.md#recipe-durable-events)

## Overview

Workers support shared observations, maintenance admission and optional
trace snapshots. Every envelope uses format 3 (`jobs.CurrentEnvelopeVersion`).
See [job trace envelopes](job-trace-rollout.md). Trace propagation is optional. The [independent consumer](../../tests/fixtures/consumer/background/)
contains compiling public API examples.

[Worker operations](jobs-operations.md) covers automatic failure logging,
failed-job inspection, explicit retry tokens, application CLI registration and
deployment ownership.

<a id="recipe-declare-job"></a>
## Concrete payloads and stable dispatch

`models.User` is your application model with a typed `ID`. Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `database`, `jobs`, `model`, `outbox`.

Declare one named DTO and reuse its definition for registration and dispatch:

<!-- compiled-source: tests/fixtures/consumer/background/welcome.go#job-payload -->
```go
type Welcome struct {
	UserID model.ID[models.User] `json:"user_id"`
}
```

`WelcomeJob` declares a job with a stable name, a payload version and a queue policy:

<!-- compiled-source: tests/fixtures/consumer/background/welcome.go#job-definition -->
```go
var WelcomeJob = jobs.Define[Welcome]("members.welcome", 1, jobs.DefaultPolicy("communications"))
```

The handler calls an application service, here `WelcomeSender`:

<!-- compiled-source: tests/fixtures/consumer/background/welcome.go#welcome-sender -->
```go
type WelcomeSender interface {
	SendWelcome(context.Context, model.ID[models.User]) error
}
```

Register the definition with its handler on a job connection:

<!-- compiled-source: tests/fixtures/consumer/background/guide.go#configured-job -->
```go
func ConfigureWelcome(builder *application.Builder, connection jobs.ConnectionName, sender WelcomeSender) *application.Builder {
	return builder.Jobs(application.Job(WelcomeJob, func(application.Services) (jobs.Handler[Welcome], error) {
		return func(ctx context.Context, payload Welcome) error {
			return sender.SendWelcome(ctx, payload.UserID)
		}, nil
	}).On(connection))
}
```

`DispatchWelcome` dispatches the job through a connection for a user ID and returns the receipt:

<!-- compiled-source: tests/fixtures/consumer/background/welcome.go#dispatch-job -->
```go
func DispatchWelcome(ctx context.Context, connection *jobs.Connection, id model.ID[models.User]) (jobs.Receipt[Welcome], error) {
	welcome, err := WelcomeJob.On(connection)
	if err != nil {
		return jobs.Receipt[Welcome]{}, err
	}
	return welcome.Dispatch(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{})
}
```

**Queue routing.** `WelcomeJob.Dispatch` uses the queue in the job's policy
(`communications` here). A dispatch through `WelcomeJob.On(connection)` ignores
the policy queue: it uses `Options.Queue` when set, and otherwise the
connection's default queue. Prefer one path, `On`, and name the queue the worker
consumes through the connection's default queue or `Options.Queue`; see the
[configured connection example](supporting-services.md#typed-jobs-and-domain-dependencies).
A process whose settings enable a worker logs a warning at start for each registered job of the
worker's connection whose policy queue that worker does not consume, for an
unconsumed queue of queued event listeners on that connection, and once if that
connection has a job or an event outbox and the worker does not consume its default
queue, where `On` and the framework's own jobs send their work. Ignore it for a queue that another worker of
the deployment consumes.
The warning changes no routing.

Handle every returned error. Different payloads, options, IDs, middleware and
uniqueness keys cannot be substituted across concrete DTO types. Registration
rejects duplicate names/versions, interfaces, models, contexts and secret wrappers
in payloads. IDs and immutable values belong in messages; services belong in the
handler constructor. Custom JSON codecs must be deterministic and cooperate.

`Capture` prepares a `Pending[P]` without I/O. Capture once and retry
`pending.Dispatch` when backend acceptance is unknown. It preserves the exact
payload, policy, attribution and dispatch identity. Repeating `Dispatch` with a
zero ID creates a different job. A receipt accompanied by an error is not proof
of acceptance. Reusing an ID for a different envelope conflicts; unchanged IDs
are deduplicated while retained. Retention is finite.

`Options.At` schedules eligibility at an absolute instant, up to `jobs.MaxDelay`
(365 days) ahead; zero means immediately. The built-in queues refuse a later time
with `fault.Invalid`, and an outbox enqueue for a durable backend refuses it
before writing. Redis rounds sub-millisecond eligibility upward so work
never starts early because of timestamp precision. `Options.Queue` overrides routing. Retry delays come
from the policy's bounded backoff plus additive jitter proportional to the delay:
a retry adds a uniform duration in `[0, max(Jitter, delay/5)]`, so a burst of
failures with long backoff does not retry in lockstep. Zero `Jitter` disables it.
`Dispatch` admission queues briefly when `DispatchConfig.MaxInFlight` (default
256) is busy and then fails with `fault.Overloaded`, which HTTP maps to a
retryable 503. Jobs are at least once:
a process may crash after applying a side effect and before acknowledgement.
Use `WelcomeJob.CurrentID(ctx)` or `jobs.Current(ctx)` for stable idempotency of
the handler's own effects, not as the ID of another job: see
[follow-up jobs](#recipe-follow-up-job).
`Current` is valid only during an actual handler attempt, not admission/preparation.

`definition.Encrypted(keyring)` opts one job into payload encryption with an
`encryption.Keyring`: `Capture` seals the payload JSON with the active key
(authenticated to the job name and version) and workers decrypt it before
decoding, so queues, outbox rows, archives and inspection hold only ciphertext;
the envelope reports `Encrypted()` and uses format 3. Producers and workers need
the same keyring (keep rotated keys for decryption); a worker whose definition
lacks it retries the job instead of treating the payload as invalid. Envelopes
captured before encryption was enabled still decode as plaintext.
`Definition.Payload(ctx, envelope)` decodes and decrypts one envelope's payload
for operator and test tooling (`testkit/jobs` assertions use it). The ciphertext
counts toward the payload bound.

Payloads have a 960 KiB bound inside a 1 MiB envelope; shared JSON depth/node
bounds apply to the complete envelope. Payloads are immutable captured JSON.
The Redis authority treats that JSON as opaque text so large integers and exact
keys never pass through Lua floating-point conversion.

## Backend and resource ownership

`jobs/memory.New(memory.DefaultConfig())` is an explicit bounded local authority.
It owns no goroutines, retains deterministic history and accepts an injected clock.
It is not durable and cannot supply an outbox publication route. A job dispatched
through it by a process that runs no worker kernel (for example an HTTP replica)
is never executed and is lost when that process exits. Configured job connections
therefore reject `driver = "memory"` outside the `local`, `development`, `dev`,
`test` and `testing` namespace environments unless the connection sets
`allow_memory = true`; boot fails with an actionable error instead. Use the
`redis` driver in production.

`jobs/inline.New(memory.DefaultConfig())` (configured as `driver = "sync"`) is the
sync driver for tests and local development. Its dispatcher runs each accepted
job synchronously in the dispatching caller, through the same admission,
middleware, overlap, retry and history path as a worker; no worker kernel is
needed. It is not durable and follows the memory driver's environment guard.
Handler failures are recorded on the job and never returned from `Dispatch`. The
sync driver writes no failure logs and calls no failure sinks, so inspect the job
to see a failure. A job released with a delay (admission, rate limit, retry
backoff) runs on a later dispatch to the same queue through the same dispatcher,
or on `Dispatcher.RunPending(ctx, queue)`, once due. A dispatch made by a
running handler executes after that handler returns and before the outer dispatch
returns. One inline run processes at most `jobs.MaxInlineJobs` reservations,
including jobs that fail before starting an attempt.

`redis.NewJobBackend(existingClient, jobs.DefaultQueueConfig())` borrows the
existing framework Redis client. It creates no separate driver or connection
owner. Queue limits must match across processes; incompatible policy fails.
Redis acceptance depends on the deployment's persistence/failover configuration,
not merely the existence of a queue key. Scripts are atomic but not automatically
retried after network ambiguity. Queue keys must be protected from unrelated writes.

Redis queues use storage layout 3. Each immutable envelope remains separate from
mutable state. Lua checks envelope presence and history elements before mutations.
Indexed scans can quarantine corrupt records proven independent within the bounded
group-catalog check, preserving their data and accounting. Workflow members and
unknown membership still fail closed. See [quarantine operations](jobs-operations.md#independent-record-quarantine).

Unsupported queue layouts fail closed. A reserve that makes no maintenance or
quarantine progress writes nothing. See the
[storage layout contract](jobs-operations.md#redis-queue-storage-layout).

`QueueConfig.MaxEntries` and `MaxBytes` bound live (unfinished) jobs. A full
queue rejects enqueue with `jobs.ErrQueueFull` (`fault.Overloaded`, retryable)
and never evicts unfinished work. Terminal records kept for deduplication and
inspection are bounded separately by `MaxRetained` (default 65536) and their own
`MaxBytes` budget. Under retention pressure the backends normally evict the
oldest independent terminal records first, then the oldest finished workflows.
Redis can defer independent expiry or evict a finished workflow first when it
cannot prove independence. See [retention limits](jobs-operations.md#defaults-and-concurrency).
Quarantine preserves uncertain charges indefinitely and can exceed
these retention bounds or consume live capacity. Healthy terminal records do not
consume live capacity. Redis
limits apply per queue; the memory authority's limits apply to its whole
instance. Workflow/uniqueness metadata is also bounded. Redis reports an identity
conflict (`fault.Conflict`), a full queue (`fault.Overloaded`) and a queue policy
mismatch between processes (`jobs.ErrQueuePolicy`, an operator problem that the
outbox keeps retrying) distinctly. Redis maintenance is
incremental; idle queues are reaped on subsequent operations, not by a global
background scanner.

Stop and drain workers/publication before closing the borrowed backend. The
`jobs.ConnectionModule` factory freezes a registry and exposes a typed dispatcher service;
`jobs.WorkerModule` selects its dispatcher, and only
`App.Run(ctx, foundation.Worker)` starts reservations. Provider dependencies
identify the owners of borrowed infrastructure. The foundation keeps these alive
until the kernel and all owned callbacks exit. See the consumer's `Modules`.

## Execution and cancellation

Workers have bounded concurrency and weighted queue subscriptions. Each positive
weight receives service under steady load; running jobs are not preempted. There
is no cross-process strict priority ordering. Eligible jobs are ordered locally
by availability and insertion, and in Redis by availability and stable ID.

Reservations, renewals, starts and finishes compare a live random owner. An old
owner cannot acknowledge a redelivery. Start is idempotent for the current owner
and increments attempts once. Expired attempts remain counted. Malformed payloads
become retained failures. An unknown job name/version is treated as transient by
default (`WorkerConfig.RetryUnregistered`), because another replica of a rolling
deploy may already declare it: it consumes attempts with the envelope's own
backoff and then fails as `unregistered`. A reservation that repeatedly expires
before its attempt starts (for example a payload that crashes its process during
decoding) fails as `delivery_limit` after `max(Attempts, 3)` expiries instead of
being redelivered forever.

A handler that returned nil succeeded, even if the worker began stopping or the
job deadline passed after its side effects; `PreventRetry` with nil is also a
success. Only non-nil errors are classified by cause (cancellation, timeout,
panic, permanent marker or retryable failure).

Timeout cancels the complete preparation/handler/middleware context. Go cannot
kill a context-ignoring callback. The worker keeps its slot and renews ownership
until the callback exits, including during bounded `Stop(ctx)` waits. `Done`
closes only after actual exit. A failed renewal leaves ownership unknown, so the
heartbeat keeps retrying until the lease would really have expired; only a lost
lease cancels that one handler. Other reservation loops keep running, and
idempotency remains necessary after process/network/lease loss.

`WelcomeJob.Cancel` uses a typed ID and checks name/version. Waiting jobs terminate
immediately; running jobs receive cancellation and keep ownership while draining.
`Workflow.Cancel` applies this rule to all members.

Shutdown is a graceful drain. When the worker kernel's context ends (or `Drain`
is called) the worker stops reserving new jobs while admitted handlers keep their
heartbeats and run for up to `WorkerConfig.DrainTimeout` (default 5s); the
deadline then cancels them like `Stop`. An attempt interrupted by `Stop` or by
the drain deadline is released with a refund, so it does not consume its retry
budget on the built-in memory and Redis backends (`Result.Refund`; a custom
backend that ignores it consumes the attempt). Application assembly
rejects a `DrainTimeout + OperationTimeout` that does not fit within
`ShutdownTimeout - StopDelay`. Self-wait through the active handler context is
rejected.

Idle loops poll at `PollInterval` and double the wait up to `MaxPollInterval`
(default 1s). An enqueue, workflow or manual retry accepted by the same memory or
Redis backend instance wakes idle local loops immediately; other processes rely
on the adaptive polling. Each cycle tries every distinct subscribed queue at most
once, starting from the weighted queue, so weights never repeat backend calls.
Backend failures (reserve, renew, start, including `fault.Overloaded` from the
Redis client) are logged as `job backend operation failed` with a redacted
diagnostic; a failed finish is logged as `job completion unconfirmed`. The worker
keeps running. After a failed reserve, start or finish, the loop backs off with
jitter up to `FailureBackoff` (default 30s). One of the local wakeups above can
end that pause early, after at least `PollInterval`, without resetting the
backoff. Without one, a loop can take up to `FailureBackoff` to retry after the
backend recovers; delays are randomised over their upper half. With several
subscribed queues, a cycle stops at the first failing queue and backs off, so a
healthy queue's jobs can also be delayed.

While maintenance is paused, workers and the sync driver hold reservations at
the same gate. A worker with a logger emits
one WARN `job reservations held by maintenance` and, on resume, one INFO
`job reservations resumed after maintenance`, with the subscribed queue count in
`queues`. These messages are independent of `FailureLog`. Drain or cancellation
during the hold emits no resume message.

See [worker operations](jobs-operations.md#failure-logging-and-hooks) for Redis
state validation failures and recovery precautions.

## Middleware, rate limits and uniqueness

`DeclareWith(handler, jobs.HandlerOptions[P]{...})` attaches concrete middleware
and optional admission. `Before` runs in declaration order; `After` and `Failed`
unwind in reverse order. Failures are joined. Panic/Goexit are isolated, including
cleanup; callback errors/payloads never enter stored history.
Error-marker searches also have bounded traversal (256 nodes and 64 unwrap levels
per search). An unclassifiable non-nil handler/admission error still consumes its
normal retry budget; it cannot keep the reservation heartbeat alive indefinitely
through a cyclic unwrap graph. A reached `Permanent` marker remains terminal.
Backend errors are logged and retried by the worker, never stopping it. Custom error methods must return;
these bounds do not limit arbitrary work inside an extension method.

`HandlerOptions.Overlap = jobs.WithoutOverlapping(leases, keyFunc, options)`
holds a typed lease named by the decoded payload from before the attempt starts
until the handler and its middleware actually exit, renewing it at a third of
`OverlapOptions.TTL`. A renewal that fails is tried again while the last confirmed
TTL lasts; losing the lease cancels the handler. Ownership is
owner-token conditional through the shared lease layer, so bind the leases to a
backend every worker shares (Redis in production). A job whose key is held is
released for `Delay` without consuming an attempt (`ReleaseOnOverlap`, the
default) or completed without running (`SkipOnOverlap`). See
[the recipe](#recipe-job-overlap).

### Limits on failures and time

`HandlerOptions.Throttle = jobs.ThrottleExceptions(limiter, keyFunc, backoff)`
uses an ordinary typed rate limiter as an exception budget: its `Limit` is the
number of exceptions allowed per window (for example `ratelimit.PerMinute(10)`).
Each attempt whose middleware or handler returns an error while its context is
still live, or after its `Policy.Timeout` expired, records one exception. An
attempt ended by a worker stop, a cancel request, a lost reservation or lease, or
its retry deadline records none, and neither does an error from `Admission`,
`Skip` or `Overlap`. While the budget is exhausted, jobs with that key are
released for `max(backoff, retry-after)` without consuming an attempt.
Recording is best effort and never changes an
attempt's outcome; the limiter backend must support `Peek` (memory and Redis do).
Releases by admission, throttle and overlap are recorded with reason
`rate_limited`.

`Policy.MaxExceptions` fails a job with reason `exception_limit` once that many
attempts ended with a handler error, panic or timeout, even while attempts
remain; the memory and Redis backends count exceptions per record
(`Record.Exceptions`, reset by a manual retry). `Options.RetryUntil` (or
`Policy.RetryUntil`) is an absolute deadline. A job that reaches it before its
attempt starts releases its reservation and fails with reason `retry_expired`.
The worker checks the deadline again after `Before` middleware, before calling
the handler.
A failed attempt whose retry would
become available after it is final. `Unique[P].UntilProcessing` releases the
uniqueness window when the job's first attempt starts, so another job with the
same key can be queued while it runs; the window still bounds a job that never
starts.

`HandlerOptions.Skip` runs after admission; `true` completes the attempt
successfully without running middleware or the handler, for work that became
unnecessary. An error consumes the attempt like an admission error.

`jobs.RateLimit[P,K](typedLimiter, keyResolver)` reuses the ordinary typed
`ratelimit` service. A denial releases the reservation with a delay and consumes
no execution attempt. Admission errors/timeouts follow the attempt budget.
Shared quotas can span job types by reusing the limiter and key declaration.

`NewUniqueKey[P]` creates a concrete business identity. Set
`Options[P].Unique = jobs.Unique[P]{Key: key, For: duration}` to suppress different
dispatch IDs during a fixed window after enqueue. Only a digest is persisted;
name, version and queue scope the window. Completion does not release it.
Conflicting admission returns `ErrNotUnique`; it is not an accepted receipt.
Uniqueness does not prevent crash redelivery of an already accepted job.

A job recorded through the [outbox](outbox.md#publication-failure-classification)
is checked when it is published, not at `Enqueue`, and its window starts when the
queue accepts it. The outbox never drops a committed row: a row that uniqueness
refuses stays pending, is retried with the publisher's backoff and is accepted at
the next attempt after the window ends. Several waiting duplicates are accepted
one per window. With `UntilProcessing` the window ends early, when the earlier
job's first attempt starts. With the default budget the base retry delays total
roughly 83 hours; a row still refused at its last attempt ends as `attempt_limit`
and runs only if it is requeued. To skip a duplicate instead, decide it inside
the business transaction before `Enqueue`, or make the handler do nothing the
second time.

<a id="recipe-job-overlap"></a>
### Keep runs of one job apart

In a configured application, declare the job with `application.JobWith` and set
`HandlerOptions.Overlap`. `Leases()` needs `services.coordination.enabled`. Set
`services.coordination.driver = "redis"` too when more than one process runs these jobs:
the default driver, `memory`, keeps jobs apart only within one worker process.
`WelcomeLock` names the leases, and the payload's user ID is the key:

<!-- compiled-source: tests/fixtures/consumer/background/guide.go#overlap-job -->
```go
var WelcomeLock = lease.Define("members.welcome", keyspace.TextKeys[model.ID[models.User]]())

func ConfigureWelcomeWithoutOverlap(builder *application.Builder, connection jobs.ConnectionName, sender WelcomeSender) *application.Builder {
	return builder.Jobs(application.JobWith(WelcomeJob, func(services application.Services) (jobs.Handler[Welcome], jobs.HandlerOptions[Welcome], error) {
		manager, err := services.Leases()
		if err != nil {
			return nil, jobs.HandlerOptions[Welcome]{}, err
		}
		locks, err := WelcomeLock.Bind(manager)
		if err != nil {
			return nil, jobs.HandlerOptions[Welcome]{}, err
		}
		send := func(ctx context.Context, payload Welcome) error { return sender.SendWelcome(ctx, payload.UserID) }
		member := func(payload Welcome) model.ID[models.User] { return payload.UserID }
		overlap := jobs.OverlapOptions{TTL: 30 * time.Second, Delay: 10 * time.Second}
		return send, jobs.HandlerOptions[Welcome]{Overlap: jobs.WithoutOverlapping(locks, member, overlap)}, nil
	}).On(connection))
}
```

Two jobs for one user run one after the other, and jobs for different users run
side by side. Choose `SkipOnOverlap` for work that a running job already covers,
such as a cleanup that a schedule starts every five minutes: with
`ReleaseOnOverlap` such jobs wait and then run one by one.
`schedule.Options.WithoutOverlap` does not replace this for a
[job target](scheduler.md#recipe-schedule-job), because it ends when the job is
queued.

## Chains, batches and operational history

The workflow transport reserves the ordinary job declaration pair
`foundry.workflow` version 1.

Convert captured values with `pending.Step()`, then call `NewChain(steps...)` or
`NewBatch(steps...)`. Optional `batch.WithCompletion(step)` adds a success-only
final job. A workflow is an immutable retryable capture; `workflow.Dispatch`
atomically accepts every member or none. A workflow supports up to 256 steps
plus the optional completion, catch and finally jobs (259 members) in one queue
authority. Direct dispatch allows up to 8 MiB of member envelopes. Members must have
distinct IDs and no independent uniqueness window. Cross-queue workflows are
not part of this contract; select a common workflow queue at capture time.

A successful chain member atomically releases its successor. Terminal failure or
cancellation cancels dependent members. Batch failures retain the other members'
execution and suppress completion. Group/member history remains until the entire
workflow finishes and its retention expires. No application callback is executed
inside queue transitions.

`workflow.WithCatch(step)` and `workflow.WithFinally(step)` add callback jobs to a
chain or batch. They are ordinary registered jobs with their own retries and are
released once every member, including the completion, is terminal. The catch job
runs if any member failed or was cancelled. A failed or individually cancelled
batch completion sets `WorkflowStatus.Failed` and releases catch. The workflow
releases finally once. An untriggered catch ends cancelled with reason
`not_triggered`. Cancelling the whole workflow cancels both callbacks. A
workflow finishes once its callbacks are terminal too.

`workflow.Status(ctx, dispatcher)` (or `Dispatcher.WorkflowStatus`) reports
`jobs.WorkflowStatus`: `Total`, `Pending`, `Processed`, `Succeeded`, `FailedJobs`
and `Cancelled` counts over the steps and completion, `Failed`, `Cancelling`,
`FinishedAt`, `Finished()` and `Progress()`. It never reads payloads. A workflow
retired after its retention is absent. The memory and Redis backends implement
the optional `jobs.WorkflowStatusBackend`.

`workflow.Enqueue(ctx, tx, producer)` writes the whole workflow into a business
transaction through a `jobs.Outbox`. The serialized workflow must fit the
1 MiB (1,048,576 byte) outbox payload limit. Larger workflows return
`fault.Invalid`. After commit, the shared publisher submits the workflow as
one atomic group on the job route. Rollback suppresses it. Every member must
be registered with the producer's dispatcher, and the stable workflow and member
IDs deduplicate repeated publication.

`Definition.Inspect` selects one typed job identity. `Dispatcher.List` exposes
bounded operational pages with name/version/state filters and an ID cursor.
Filtered pages can be empty while `Next` is nonzero. Pagination is weakly
consistent during mutation. Returned payload/history snapshots are explicit
private-data boundaries; authorize access before exposing them through HTTP.
History uses bounded classifications rather than arbitrary error or panic text.

Independent failed jobs can be retried explicitly through `Definition.Retry`,
`Bound.Retry` or the application-owned `jobs retry` command. Retain the token
from the observed failed record before retrying. The same token is idempotent
after uncertain responses and cannot reopen a subsequent failure. IDs, envelopes
and bounded history stay intact; each manual retry starts a new attempt budget.
Retry uses the same live entry and byte limits as enqueue. `ErrQueueFull` leaves
the job failed and the token valid for another attempt when capacity is available.
Workflow members cannot be reopened individually because their dependent
transitions have already been committed. See [retry semantics](jobs-operations.md).

Custom queue backends implement `Backend.JobFinish` with a `(State, Reason, error)`
return. Return the state and reason the backend applied, or an empty state and
`NoReason` if the reservation lost ownership. The backend can also report a
recorded `Failed` with `AttemptLimit` or `DeliveryLimit` once to the reservation
whose lease expired at that limit. The worker calls failure sinks only after
the backend confirms `Failed`. A cancellation that wins finalization
returns `Cancelled` and `CancelRequested`.

<a id="recipe-follow-up-job"></a>
### Run a follow-up job

When a second job must run after another one has succeeded, dispatch both as a chain.
The queue accepts both or none and starts the second when the first has succeeded, and
a retry of the first does not dispatch the second again. Both payloads are fixed when
the chain is dispatched, so a chain fits only when the second job needs nothing from the
first except its success. `first` and `second` come from `Capture`, and `WelcomeChain`
is `jobs.NewChain(first.Step(), second.Step())`:

<!-- compiled-source: tests/fixtures/consumer/background/guide.go#follow-up-job -->
```go
func DispatchInOrder(ctx context.Context, dispatcher *jobs.Dispatcher, first, second jobs.Pending[Welcome]) (jobs.WorkflowReceipt, error) {
	chain, err := WelcomeChain(first, second)
	if err != nil {
		return jobs.WorkflowReceipt{}, err
	}
	return chain.Dispatch(ctx, dispatcher)
}
```

When the second job needs a result of the first, such as the ID of the member that an
import created, dispatch it from the first handler and make it unique for that run. An
attempt that fails after the dispatch is repeated, and `jobs.ErrNotUnique` then tells
that an earlier attempt has dispatched the second job already:

<!-- compiled-source: tests/fixtures/consumer/background/guide.go#follow-up-job-once -->
```go
// Import creates the member that Welcome needs.
type Import struct {
	Email string `json:"email"`
}

var ImportJob = jobs.Define[Import]("members.import", 1, jobs.DefaultPolicy("communications"))

type MemberImporter interface {
	ImportMember(context.Context, string) (model.ID[models.User], error)
}

func ImportThenWelcome(members MemberImporter, connection *jobs.Connection) (jobs.Handler[Import], error) {
	welcome, err := WelcomeJob.On(connection)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, payload Import) error {
		id, err := members.ImportMember(ctx, payload.Email)
		if err != nil {
			return err
		}
		run, ok := ImportJob.CurrentID(ctx)
		if !ok {
			return errors.New("import runs only as a job")
		}
		key, err := jobs.NewUniqueKey[Welcome](run.String())
		if err != nil {
			return err
		}
		once := jobs.Unique[Welcome]{Key: key, For: 24 * time.Hour}
		_, err = welcome.Dispatch(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{Unique: once})
		if errors.Is(err, jobs.ErrNotUnique) {
			return nil // An earlier attempt of this job has dispatched it.
		}
		return err
	}, nil
}
```

`For` must be longer than the first job can be retried, manual retries included. When
the first handler writes its result to the database, enqueue the second job through the
[outbox](#recipe-enqueue-job) in the same transaction instead, and skip both when the
result exists already: an outbox checks uniqueness only when it publishes.

Do not give the second job the ID of the first. On the same queue that ID already
belongs to the running job, so every attempt fails with a conflict and the second job
never runs. The same conflict comes from a stable ID whose payload differs between
attempts.

<a id="recipe-enqueue-job"></a>
## Transactional publication

`WelcomeProducer` resolves the job outbox for a connection and keeps it:

<!-- compiled-source: tests/fixtures/consumer/background/guide.go#enqueue-job -->
```go
type WelcomeProducer struct{ outbox *jobs.Outbox }

func NewWelcomeProducer(services application.Services, connection jobs.ConnectionName) (*WelcomeProducer, error) {
	producer, err := services.JobOutbox(connection)
	if err != nil {
		return nil, err
	}
	return &WelcomeProducer{outbox: producer}, nil
}

func (p *WelcomeProducer) Enqueue(ctx context.Context, tx *database.Tx, id model.ID[models.User]) (outbox.ID[Welcome], error) {
	return WelcomeJob.Enqueue(ctx, tx, p.outbox, Welcome{UserID: id}, jobs.Options[Welcome]{})
}
```

In a configured application the job outbox is declared in TOML. `connection` names
an existing job connection (here `background`, declared under `services.jobs`). The
Redis connection it names is declared under `services.redis`, and the worker consumes
only the queues listed in `worker.config.queues` (at most 64, each with a weight
above zero; an empty list means the connection's `default_queue`), so list every
queue the jobs use:

```toml
[services.redis.connections.default]
host = 'redis.example.test'
[services.jobs]
default = 'background'
[services.jobs.connections.background]
driver = 'redis'
redis = 'default'
default_queue = 'reports'
[features.outbox]
enabled = true
database = 'default'
schema = 'public'
kernels = ['worker']
[features.outbox.jobs]
background = 'app.background'
[worker]
enabled = true
connection = 'background'
[worker.config]
queues = [{Queue = 'reports', Weight = 1}]
```

`features.outbox.jobs` maps a **job connection name** to the **outbox destination**
its jobs publish through (`map[jobs.ConnectionName]outbox.Destination`): the key is
the connection, the value is the destination. `features.outbox.events` goes the
other way: it maps an event **destination** to the **job connection** that delivers
it (`map[outbox.Destination]jobs.ConnectionName`). Every key under
`features.outbox.jobs` must name a configured job connection, each destination must
be a semantic name, and at most 128 entries are accepted. `services.JobOutbox("background")`
then returns the producer for that connection; an empty name selects the default
connection, and a connection with no entry fails with "job outbox is not configured". The connection must be durable: only a Redis connection qualifies, and a memory connection is refused with "outbox publication requires a durable job backend".
`schema` and `database` select where the outbox table lives; `kernels` selects which
running kernels also run the publisher.

Tests use isolated keys and test-owned database schemas, removed by
[passing-test cleanup](contributing.md#postgresql-acceptance); no reset or provider
provisioning is needed.

Outside configured assembly, prepare a `jobs.Outbox` with a destination and dispatcher. Inside a business
transaction use `Definition.Enqueue`, or capture once and use `Pending.Enqueue`
when preserving execution identity across uncertain outcomes is necessary.
To enqueue one job per row, capture each and pass them to
`jobs.EnqueueMany(ctx, tx, producer, pending)`: it writes them with one insert per
1000 jobs, records all or none, and keeps every job separate in the queue.
Rollback suppresses publication. The returned typed outbox ID does not establish
outer commit, queue acceptance or handler success.

Apply `outbox.Migrations()` explicitly. Its second additive migration introduces
publication progress while preserving the original migration. Configure
`outbox/publisher.New` with an outer transaction authority and the job producer's
`PublicationRoute`. The publisher locks a batch of due rows (up to `MaxInFlight`,
across every route) with `FOR UPDATE SKIP LOCKED`, publishes them to the durable
queue with bounded concurrency, then records each outcome; see the
[outbox guide](outbox.md#publisher-throughput-backoff-and-deployment) for backoff,
logging and kernel selection. Callbacks remain owned
through actual exit. SQL cancellation or connection loss can release the row lock
earlier, so stable destination identities must also deduplicate overlapping
publication attempts. Multiple publishers normally skip each other's locked rows.

A crash after queue acceptance but before SQL commit republishes the same execution
identity. Set queue retention (and `MaxRetained`) beyond the maximum
publication/recovery window. If the publishing process lacks the job's registered
name and version, the row stays pending and retries within the publisher's
configured retry budget.
The publisher retains failed rows and bounded reason classifications; optional
`Observe` receives private delivery errors in process after a confirmed commit.
`Result.Committed` is true even when transaction cleanup returns a typed
committed error. Unknown outcomes remain unconfirmed.
`publisher.Module` owns its polling task through foundation shutdown.

For configured applications, declare `application.EventOutbox(key, destination)`
through `Builder.Events` and map the destination to a durable connection in
`features.outbox.events`. Foundry constructs `events.QueuedOutbox`, registers its
delivery job on that connection's default queue and adds its publisher routes.
See [durable event assembly](events.md#durable-events-with-applicationnew) for the
TOML and typed producer example, including zero-listener topics and queued listeners.

For advanced composition, `events.NewQueuedOutbox(policy, producers...)` creates
one job declaration and a publication route per destination. Use
`events.QueuedOutboxDefinition(policy)` with `jobs.RegisterJob` and return that
instance's `Declaration` from its constructor, preserving identity, payload type
and policy validation without naming the private payload. Typed event `Enqueue`
then delivers through workers with fresh listener payloads and `Topic.OutboxID(ctx)`
for stable inline idempotency. Earlier listeners can run again after a later failure.

## Terminal attempt failures

`jobs.Permanent(err)` stops automatic retries while recording a failed attempt.
A nil error remains nil. Ordinary wrapped/joined markers remain terminal, even
when a handler timeout has elapsed; cancellation still follows queue semantics.
Error classification runs inside owned callback isolation so custom `Is`, `As`
and `Unwrap` implementations cannot abandon worker ownership on panic or Goexit.
The [email integration](email.md) uses this for permanent/construction failures
and uncertain provider acceptance.

`jobs.PreventRetry(ctx)` marks a live started attempt after a known side effect.
A later timeout, middleware failure or abnormal error classifier becomes terminal
failure; successful jobs still succeed. It returns false for unowned/saved
contexts. This in-memory marker does not survive process/lease loss before the
backend records the result. Email handlers mark known provider acceptance here.

<a id="recipe-job-failed-for-good"></a>
### Mark a row when a job failed for good

A page that shows "pending" has to learn that the job gave up. The handler cannot
report this in every case: a panic or a killed worker ends it early, after a passed
`RetryUntil` it does not start again, and a handler that only compares its attempt
number with the policy misses an error marked with `Permanent`. So put the job into a
chain of one and give the chain a catch job. The queue releases the catch job when the
job has failed for good, whatever the cause:

<!-- compiled-source: tests/fixtures/consumer/background/job_failed.go#job-failed-for-good -->
```go
var WelcomeFailedJob = jobs.Define[Welcome]("members.welcome-failed", 1, jobs.DefaultPolicy("communications"))

type WelcomeMails interface {
	WelcomeSender
	// MarkFailed updates only a mail whose status is still pending.
	MarkFailed(context.Context, model.ID[models.User]) error
}

func ConfigureTrackedWelcome(builder *application.Builder, connection jobs.ConnectionName, mails WelcomeMails) *application.Builder {
	return ConfigureWelcome(builder, connection, mails).Jobs(application.Job(WelcomeFailedJob, func(application.Services) (jobs.Handler[Welcome], error) {
		return func(ctx context.Context, payload Welcome) error {
			return mails.MarkFailed(ctx, payload.UserID)
		}, nil
	}).On(connection))
}

func TrackedWelcome(ctx context.Context, id model.ID[models.User]) (jobs.Workflow, error) {
	send, err := WelcomeJob.Capture(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{})
	if err != nil {
		return jobs.Workflow{}, err
	}
	failed, err := WelcomeFailedJob.Capture(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{})
	if err != nil {
		return jobs.Workflow{}, err
	}
	chain, err := jobs.NewChain(send.Step())
	if err != nil {
		return jobs.Workflow{}, err
	}
	return chain.WithCatch(failed.Step())
}

func (p *WelcomeProducer) EnqueueTracked(ctx context.Context, tx *database.Tx, id model.ID[models.User]) error {
	welcome, err := TrackedWelcome(ctx, id)
	if err != nil {
		return err
	}
	_, err = welcome.Enqueue(ctx, tx, p.outbox)
	return err
}
```

Call `EnqueueTracked` in the transaction that saves the row, so that the row and both
jobs exist together or not at all. When the worker process dies during the last
attempt, the catch job runs after the lease of that attempt has expired.

- The catch job has attempts of its own, so it also survives a short outage of the
  database. Its payload is captured together with the first job and cannot name the
  cause; the worker's failure log and the job's history do.
- It also runs when the job is cancelled on its own. Cancelling the whole workflow
  cancels the catch job too.
- A handler whose lease expired can still finish its work after the queue failed the
  job, and a catch job can run twice like every job. So change only a row that is
  still unfinished.
- Both jobs need the same queue. In this example it is the queue of their policies. A job
  that you capture through `Definition.On(connection)` goes to the default queue of that
  connection, so then capture both that way.
- Neither job can have a uniqueness window (`Options.Unique`).
- `jobs retry` refuses a job of a workflow, and `failed-jobs retry` sends the job
  without its catch job. To try again, set the row back and enqueue a new workflow.
