# Database runtime

The `database` package provides connector-based pooling, application lifecycle integration, parameterized SQL execution, streaming rows, callback-scoped transactions and sessions, explicit savepoints, and after-commit callbacks. [Migrations and seeders](migrations-and-seeding.md) build on these contracts. The [PostgreSQL adapter](postgresql.md) supplies the concrete driver.

## Pool ownership

Infrastructure adapters supply a standard Go `driver.Connector` and a safe error classifier through `database.Adapter`. `database.Open(ctx, adapter, database.DefaultPoolConfig())` creates and pings an application-owned pool. It closes a newly created pool on failure and never applies schema changes. Consumers normally use `postgres.Open(ctx, config)` or register `postgres.Module` with application assembly.

`database.Prepare(adapter, config)` validates and constructs a pool without connecting or starting goroutines. Call `Start(ctx)` before operations; earlier calls fail with `database.NotReady`. One connectivity check is shared by concurrent callers, whose waiting deadlines are independent. Within `StartupTimeout` that check retries transient connection failures (unreachable, still starting, connect deadline). The delay starts at 100ms and doubles up to 2s, and each wait is jittered between half the delay and the full delay. Each attempt is bounded by `ConnectTimeout` and by what remains of `StartupTimeout`. Authentication failures (SQLSTATE class 28) and other errors fail at once. A failed start is terminal for that pool; construct a fresh pool to try again. Closing a prepared pool is valid and does not connect.

`database.Module(providerID, poolKey, adapterFactory, config)` integrates this ownership with application assembly. The typed pool key is a `foundation.Key[*database.DB]`. The factory only constructs the adapter; it must not acquire resources. Foundry constructs a fresh pool per application, registers shutdown before connecting, and starts it during provider boot. Later startup failure closes it. The application retains its stopping state until the pool actually drains, even if a shutdown caller stops waiting.

Database modules also bind typed observer declarations before any provider boots. Applications use `database.RegisterObserver` to target an explicit pool key and resolve constructor dependencies through the foundation. The immutable set belongs to that pool and follows its sessions, transactions and child savepoints. A direct `Prepare` caller can attach a `lifecycle.NewObservers(...)` set using `BindObservers` once before `Start`; an opened or module-managed pool rejects manual binding. ORM writes dispatch these observers alongside [declared model hooks](model-hooks.md#provider-observers), including when the model has no local factory.

The registry also accepts `lifecycle.NewRetrievalObserver[M, H]` declarations through that same database registration boundary. Write and retrieval factories retain separate hook types for each model; their names remain unique across the entire pool. `lifecycle.NewDeletionObserver[M, H]` declares a write factory that only deletions dispatch: `HasObservers` and `ObserverFactories` exclude it, `HasDeletionObservers` includes it, and `Observers.ForDeletion` is the set deletions dispatch. `HasObservers` and `ObserverFactories` inspect writes, while `HasRetrievalObservers` and `RetrievalObserverFactories` inspect retrieval registrations. None of these lookup operations constructs hooks. ORM [retrieval observers](model-retrieval.md) connect those factories to complete-model reads after hydration and stream closure.

Modules bind the application's clock during their own boot callback, before pool startup. Earlier manual `Start` calls on a module-managed pool fail with `NotReady`. Direct construction defaults to `clock.System`; the optional `database.WithClock(source)` argument overrides either construction path. The configured source follows sessions, transactions and savepoints and is exposed by their `Clock()` methods. [Managed model timestamps](model-timestamps.md) use this source; infrastructure deadlines continue to use real context time.

`DefaultPoolConfig` returns fresh settings: 16 maximum open connections, 16 idle connections, a 30-minute connection lifetime, five-minute idle expiry, five-second connect/acquisition deadlines, a 30-second `CommitTimeout` and a 15-second `StartupTimeout`. Idle retention equals the open limit so steady load does not close and reopen connections; `MaxIdleTime` still closes connections left unused after a burst. The PostgreSQL adapter recycles each connection at a random point in the last fifth of `MaxLifetime`, so connections opened together do not all expire together. Change the fields explicitly and call `Validate` when integrating them with typed application configuration. Maximum open connections, both deadlines and `CommitTimeout` must be positive; zero `StartupTimeout` makes one connection attempt. Zero idle retention disables retained idle connections; zero lifetime/idle expiry disables the corresponding expiry. Negative values and idle counts above the open limit fail.

Acquisition has its own deadline. When `AcquireTimeout` expires while the caller's context is still live, the pool did not supply a connection in time (it is saturated, or a new connection was still being opened): the error keeps code `DeadlineExceeded` and also matches `fault.Overloaded`, which HTTP reports as a retryable 503 with `Retry-After: 1`; the operation did not start. Once acquired, a statement uses its caller's context; the acquisition timeout does not silently become a query timeout. Use the adapter's server-side `StatementTimeout` for a per-statement bound. `Stats` exposes readiness, pool use, acquisition waits, active owners, and whether shutdown has started; `RoutingStats` reports each endpoint's configured maximum, open/in-use/idle counts and cumulative wait count, wait duration and connections closed by idle count, idle time and lifetime, suitable for metric counters. Acquiring and releasing a resource owner is lock-free.

Readiness (`PingPrimary`, `PingRead`, `ReadinessProbes`) uses one dedicated probe connection per endpoint, opened on demand outside `MaxOpen`. A saturated application pool therefore cannot make every replica report unready, and a probe never waits behind application work.

`Close(ctx)` rejects new work immediately and waits for existing owners. It does not force-close a connection underneath open rows, transactions, or after-commit callbacks. A caller deadline stops waiting while cleanup continues. `Done()` closes only after owners have released and the underlying pool actually closes. Calls may repeat concurrently. Application work and driver operations must honor cancellation; Go cannot terminate uncooperative goroutines.

## Startup diagnostics

Database Modules inherit their application's logger. Startup logs identify the
named provider and primary/read role: Info for starting/ready, Warn for each
transient retry, Error for terminal failure/cancellation, and Debug before each
connection attempt. Records include attempt, elapsed time, next retry delay and
safe code/SQLSTATE. Connection strings and arbitrary driver error text are never
logged. Direct `Open`/`Prepare` callers opt in with `database.WithStartupLog(logger)`.
This adds no query timing, changes no retry classification or timeout, and creates
no detached logging work. Custom log handlers must return promptly; panic/Goexit
are contained while actual handler ownership is retained.

## Raw execution and typed hydration

`DB`, `Tx`, and `Session` implement `database.Executor`. `Exec(ctx, statement, arguments...)` returns a `Result` with `RowsAffected`; PostgreSQL generated keys belong in a `RETURNING` query, not `LastInsertId`.

`Query` returns streaming `Rows`, which retain their connection. Always defer `Close`, iterate with `Next`, call `Scan`, and check `Err`. Exhaustion and scan failure release the stream automatically; explicit early close also releases it. As a safety net, the end of the query's context also closes a forgotten stream, returning its pool connection (or releasing its transaction/session scope) instead of retaining it until shutdown. `Columns` returns a copied list. Keep iteration and scan sequential. `Rows` does not materialize the result set; individual field size and driver buffering remain separate bounds for adapter validation.

`Rows.Observers()` exposes the actual database owner's immutable observer registrations for framework adapters. A forwarding executor retains this ownership by returning the original `Rows`, including for session and transaction queries. The metadata remains inspectable after closing rows or the owning scope; retaining it does not hold a connection open, construct hook factories, or dispatch retrieval events. Callback lifetime and retrieval dispatch are separate lifecycle responsibilities.

Framework read adapters can enter `rows.WithObserverScope(ctx, callback)` before iterating or closing the stream. It retains work ownership independently of the SQL operation. Close rows before callback I/O on the same transaction/session; scope cleanup also closes them on return, error, panic or Goexit. The callback context preserves the supplied values, follows the query caller and owning scope cancellation, and expires after return. If the owning transaction or session callback returns while an observer scope is still running, Foundry cancels and waits for that scope, then fails the owner with `Busy` instead of committing; standard-library automatic rollback may already discard a canceled connection. This primitive does not invoke model retrieval hooks by itself.

`ScanOne(ctx, executor, statement, arguments, destinations...)` requires exactly one row and closes it on every path. No rows yields `database.NotFound`; multiple rows yield `database.TooManyRows`. `ForEach` accepts a typed hydration callback `func(database.Row) (T, error)` and a `func(T) error` yield callback. It retains no collection and closes rows on early return, error, or panic.

Closing rows may drain remaining results through the driver. For immediate server interruption, cancel a child query context before closing or returning from the yield callback. Give potentially unbounded work a deadline. Cancellation may invalidate the connection or transaction; follow the scope's error path rather than continuing an aborted transaction. [Recursive query acceptance](../../tests/fixtures/consumer/recursivequeries/recursive_postgres_test.go) exercises both a deadline and cancellation after the first delivered row.

These SQL strings, arguments, and scan destinations are explicit runtime boundaries. Use placeholders for values. Scan destinations can be partially populated on error and must then be discarded. [Model reads](model-queries.md) and [declared projections](model-projections.md) construct fresh typed records and publish only successfully hydrated values. Do not issue raw transaction-control statements such as `BEGIN`, `COMMIT`, `ROLLBACK`, or custom savepoints through these methods; use the framework's scope helpers.

<a id="no-raw-policy"></a>
### Find raw SQL calls

From the application module, `go tool foundry lint --no-raw ./...` checks calls,
including those in tests, to explicit raw SQL APIs. These include `database.ScanOne`,
`database.ReadQuery`, `database.ForEach`, the database methods `Exec`, `Query`
and `QueryRead`, and `orm.Raw`, `orm.WhereRaw`, `rows.Raw`, `expr.Raw`
or `expr.RawWithCodec`, including the same methods called through an interface
and function values with a matching signature. A finding is
`file:line:column: [raw-sql] symbol: raw SQL call; use a typed model or projection
query. Foundry guide: database-runtime#no-raw-policy`; it never prints SQL text or
arguments, and one finding is kept per line.
Replace the call with a [model read](model-queries.md) or a
[declared projection](model-projections.md). The check is a best-effort source
policy, not a proof that no raw SQL runs.

## Transaction scopes

The [independent consumer example](../../tests/fixtures/consumer/database_example_test.go) compiles a parameterized query and transaction using only public Foundry contracts. It requires a connected database to execute; it is a compilation example, not PostgreSQL acceptance evidence.

`db.Transaction(ctx, callback)` runs one callback exactly once. An optional `database.TxOptions` selects default/read-committed/repeatable-read/serializable isolation and read-only mode. No transaction callback is automatically retried. Callbacks run in owned goroutines so panics and `runtime.Goexit` become safe failures followed by cleanup; the caller waits for actual callback exit.

The caller's context owns the callback phase. When its deadline has expired and a transaction or scoped operation reports a cancellation failure, the database owner reports code `DeadlineExceeded` and preserves `context.DeadlineExceeded` identity alongside the original cause. Explicit caller cancellation remains `Canceled`; server-side `QueryCanceled` retains its classification. Context propagation is unchanged. Once the callback succeeds, `COMMIT` runs detached from caller cancellation and bounded by `PoolConfig.CommitTimeout`, so a client disconnecting during commit cannot turn a committing transaction into an unknown outcome. Rollback after a failure is bounded the same way.

`database.Retry(ctx, transactor, database.DefaultRetryPolicy(), callback)` opts into re-running a whole transaction. It retries only when the previous attempt was a confirmed rollback caused by `SerializationFailure` or `Deadlock`, with full-jitter exponential waits and at most `RetryPolicy.Attempts` executions (up to 10). An unknown commit outcome, any other failure and ctx cancellation return immediately. The callback must be safe to run more than once; put process-local effects in `AfterCommit`, which runs only for the attempt that commits. Retry rejects a `*Tx`, whose savepoint cannot recover a failure of the enclosing transaction.

Retry inspects the entire bounded error graph inside callback isolation. A joined
committed, unknown or unconfirmed outcome vetoes replay even when another branch
reports a retryable rollback. Failed or incomplete inspection also vetoes replay.

Only statements given `tx` belong to the transaction. A statement or `Transaction` given the pool inside the callback takes another connection and commits on its own, also when this transaction rolls back. It can also wait until a deadline ends it: for a row that this transaction has locked, or for a free connection.

Use the supplied `*database.Tx` sequentially. Its operations also observe the begin context even if a caller passes a separate background context. Close query rows before returning. Overlapping operations fail with `Busy`; returning with an unfinished operation or unclosed rows cancels and aborts the outer transaction. Escaped transaction handles reject later use. The callback cannot independently commit and then accidentally continue using its transaction.

Callback failure triggers rollback. After a confirmed rollback, a callback error that contains no database failure is returned unchanged: its identity and message are the application's, not `database transaction: query_failed`. Failures containing a `*database.Error`, or whose error graph cannot be inspected completely, are returned as `*database.Error` carrying the transaction outcome. When rollback cannot be confirmed, an application error is joined with a `NoCommit` database error. A rollback error retains its cause without claiming confirmed rollback. `Tx.State` is terminal after completion; an unknown state can describe failed cleanup as well as an uncertain commit. Begin-context auto-rollback is owned by `database/sql`; when its result is unavailable, Foundry reports no commit attempt rather than asserting server-confirmed rollback.

Unconfirmed rollback and uncertain commit also discard the physical connection. Session state with an unknown transaction outcome is never returned to the idle pool.

## Savepoints and after-commit work

`tx.Savepoint(ctx, func(child *database.Tx) error { ... })` creates a generated safe savepoint name. Use the child inside that callback; the parent rejects concurrent access. A successful child reaches `TxReleased` and merges its after-commit callbacks into the parent. It has not committed. Failure rolls back that savepoint and discards its callbacks. A failed rollback/release poisons the outer transaction even if application code ignores the child error. Leaking work or rows from a child aborts the outer transaction.

`database.Transactor` names the shared transaction callback contract implemented by pools, sessions and transactions. `tx.Transaction` delegates to a savepoint and rejects nested transaction options; configure isolation/read-only settings on the outer transaction. [Model writes](model-writes.md) consume this interface so the same API composes into an existing transaction without committing it.

`tx.AfterCommit(func(context.Context) error { ... })` registers process-local work in order. It runs only after successful outer commit. For `DB.Transaction`, the connection is released first, allowing a callback to acquire another connection even with a one-connection pool. The transaction operation itself stays owned until callbacks finish, so pool shutdown still waits for them. Callbacks receive the original transaction caller's context; a successful commit does not extend a canceled request's deadline.

Callback errors, panics, and Goexit are collected while later callbacks continue. A returned `database.Error` with `Outcome() == database.Committed` means persistence succeeded despite an after-commit/release failure. Do not retry the whole transaction on that error. These callbacks have no crash durability; durable job/event publication belongs to the transactional outbox (`outbox`).

## Return values beside a transaction error

Some operations own their transaction and report what they changed: a removal flag, a count, a one-time value or the changed record. Where an operation's doc comment says its result is returned "only when the error confirms the commit", the report comes back beside an error only when complete inspection of that error confirms `database.Committed`. After a rollback, a rejected commit, an unknown outcome or an error that cannot be inspected completely, the report of that transaction is left out. Operations that say this are the notification inbox changes and delivery resolution; audit, job-archive, capture-log, idempotency and outbound webhook delivery pruning; outbound webhook endpoint registration, update, secret rotation and replay; settings removal and reconciliation; metadata and translation removal, orphan pruning and rescope; session, token and challenge revocation reports and challenge and MFA factor pruning.

An operation that works in several transactions keeps what its earlier confirmed batches reported, so its count is a lower bound and never higher than what changed. The metadata and translation handle methods that run inside the caller's transaction (`ForgetIn`, `ClearIn`) return their zero value on any error, because nothing has committed yet. For every other operation, read its own doc comment: a value beside an error means only what that comment says. Everything in `auth` that issues, rotates, consumes or verifies a credential returns its zero value with any error.

## Connection sessions

`db.Session(ctx, func(session *database.Session) error { ... })` holds one physical connection across sequential operations and transactions. It is intended for infrastructure such as migration advisory locks. Ordinary requests use `DB` or `Tx`.

`session.Transaction` shares the normal transaction implementation, but the surrounding session keeps the connection during after-commit callbacks. Those callbacks cannot reenter the session. A callback acquiring the database pool needs capacity for another connection. Parent session operations fail with `Busy` while a transaction runs.

The callback and all cleanup must exit before the connection is released. Escaped sessions reject use. Callback errors, panic, Goexit, cancellation, and unfinished work discard the connection; `session.Discard()` explicitly requests disposal when session state cannot be cleaned up. An outer session error preserves the transaction's committed or unknown outcome for reconciliation. A session has no outcome of its own, so callback errors keep their identity and message (for example a migration's checksum-drift failure) instead of being relabeled.

## Errors and verification

Use `errors.Is` with database codes, and `errors.As` for `*database.Error` metadata. Context errors remain discoverable. Structured classification includes SQL state and constraint identity when the adapter supplies them. Normal formatting omits SQL, bindings, driver messages, and panic payloads. Unwrapped causes may contain secrets and must not be logged. Adapter classifier panic/Goexit is isolated so it cannot strand startup or cleanup. Initial wrapped/joined error inspection is bounded: a cyclic or excessively large/deep callback graph reports `QueryFailed` before invoking the adapter, while the actual transaction still determines rollback/commit outcome. Custom matching and unwrap methods must return and keep a stable graph during inspection. Private causes are retained; the bound does not make arbitrary traversal of those causes safe.

Transaction outcomes distinguish `Committed`, confirmed `RolledBack`, `NoCommit` (no commit was attempted), and `Unknown`. An operation that did not start is `NoCommit` too: the pool was full or closed, the server refused the connection, the context ended during the wait, or the connection of a transaction broke at `BEGIN`. `Unspecified` is the default for errors of an ordinary raw operation that had a connection; it makes no persistence claim. Commit transport failures are conservative `CommitUnknown` failures unless the adapter has explicit server rejection evidence. Reconcile uncertain outcomes using application idempotency information.

Adapters classify server-side cancellation (`QueryCanceled`, including `statement_timeout`), lock waits (`LockNotAvailable` for `NOWAIT`/`lock_timeout`), `ExclusionViolation`, `RestrictViolation`, `ReadOnlyTransaction`, `IdleInTransactionTimeout`, `ObjectInUse`, `InsufficientResources`, and data errors (`StringDataRightTruncation`, `InvalidTextRepresentation`, `NumericValueOutOfRange`, `InvalidDatetimeFormat`, `DatetimeFieldOverflow`, `DivisionByZero`, and `DataException` for the rest of class 22). Caller context cancellation remains `Canceled`. Typed query results such as a missing required row are also `*database.Error` values (`NotFound`, `TooManyRows`) built with `database.NewError`. `*database.Error` contributes its code and, unless it is `Unspecified`, its outcome to redacted `errordiag` diagnostics, and also the operation for failures the database runtime classified (not for `database.NewError`). SQLSTATE, constraint, schema and table stay on the error and are not part of those diagnostics.

## Statement instrumentation

`database.WithQueryObserver(func(ctx, database.QueryEvent))` receives every completed `Exec` and `Query` statement on pools, transactions and sessions: endpoint role, operation, SQL text as sent, duration (a query includes the caller's iteration until the stream closes), connection-acquisition wait, affected or returned row count, and code/SQLSTATE on failure. Argument values are never exposed. The observer runs synchronously; a panic is contained and never changes the statement result. `database.WithSlowQueryLog(logger, threshold)` logs statements at least that slow at Warn level with the same metadata, a statement fingerprint instead of SQL text (the 64-bit FNV-1a hash of the text that the [development statement log](#development-statement-log) shows), and `call_site`, the application file and line that started the statement. The field is absent when no application code called, for example in a framework worker. The line is looked up only for a slow statement. A slow statement inside a transaction or savepoint that the framework opened itself, such as the savepoint of an ORM write in your transaction, is logged when that transaction or savepoint ends. Its `sqlstate` is empty for a code that PostgreSQL does not publish. `database.WithSlowQueryThreshold(threshold)` does the same through the owning application's logger, bound by a database Module during boot; `postgres.RoutingConfig.SlowQueryThreshold` uses it, and so do the configured keys `services.database.slow_query_threshold`, for every connection, and `slow_query_threshold` of one connection, which goes first. Without instrumentation the funnel reads no clock.

Standard-library driver protocol fixtures cover ownership, exhaustion, cancellation, row errors, callback rollback, after-commit failures, savepoint order/cleanup, commit ambiguity, session disposal, and application lifecycle integration. `make verify` and `make race` include them. `make test-postgres` additionally requires real PostgreSQL acceptance in the framework, consumer and Go-way fixture modules, and in the two plugin fixture modules because it runs with the race detector. See the [adapter guide](postgresql.md) for concrete coverage and limits. There is no database reset command.

## Development statement log

`settings.Log.Statements.Enabled = true` (`log.statements.enabled`) logs every
statement of every configured database pool at INFO with the message
`database statement`: `sql`, `duration`, `rows`, `outcome` (`ok` or the database
code), `operation`, `role`, `sqlstate` on failure, the logger's `correlation`
group, and `job`/`job_id`/`attempt` or `schedule`/`occurrence_id` inside a job or
scheduled run. It is off by default, and Build refuses it unless the namespace
environment is exactly `development` or `testing`; there is no override.

Argument values are never logged. The SQL text is logged as sent, so a literal an
application writes into raw SQL is visible: pass private values as parameters.
Text is cut at 4 KiB and then marked `sql_truncated`. Framework statements are
included too, such as the search path that selects a feature's schema and
background polling; `BEGIN`, `COMMIT`, `ROLLBACK` and the adapter's own
per-connection setup are not statement events. The log composes with
`application.WithQueryObserver` and also covers the migration and seed
statements of `RunDatabaseCommand`. A migrate or seed command on an application
that is not running opens no log channels, so without `application.WithLogger`
those records go to standard error.

## Query-plan inspection

[Typed plans](query-plans.md) add separate `Explain` and `ExplainAnalyze`
operations to compiled SELECT queries. Locked/transaction sources retain their
`*database.Tx` requirement.

## Optional read endpoint

[Primary/read routing](database-routing.md) preserves raw primary SQL and transaction ownership while routing generated SELECTs through an optional read capability. It includes separate endpoint health, an explicit combined connection budget and shared shutdown ownership.

## Detecting repeated statement shapes

N+1 detection is opt-in and reports repeated SQL shapes, not proof of an inefficient
query. For configured HTTP applications, set
`settings.HTTP.StatementDetector.Enabled = true`. Defaults allow 10 executions per
shape and retain at most 128 shapes per request; configure
`HTTP.StatementDetector.Limits.Threshold` (1–1,000,000) and `MaxShapes`
(1–1,024). Outside
`Services.Namespace.Environment == "development"`, also set
`AllowNonDevelopment` explicitly. Disabled installs no middleware or observer.

Job attempts and scheduled runs have their own settings with the same limits and
environment rule: `settings.Worker.StatementDetector`
(`worker.statement_detector.*`) and `settings.Scheduler.StatementDetector`
(`scheduler.statement_detector.*`). Each requires its worker or scheduler to be
enabled; a process without HTTP ignores the setting of `http`. One scope covers one
job attempt, or one scheduled run including its hooks and, once the scheduler has started, `RunNow`. The warnings have the request record's shape plus
`job`, `job_id`, `queue` and `attempt`, or `schedule` and `occurrence_id`, so
`dbassert.RepeatedStatements` fails a test on them too. Jobs of the worker
connection are covered; jobs of other inline connections are not. Outside
configured assembly use `jobs.WithStatementDetector` and
`schedule.Config.StatementDetector`, and `detector.WithLimits` for different
limits on the same pools.

The application shares one detector across its named database pools; each request
has isolated counters. Existing query observers and the slow-query fingerprint
retain their behavior. The detector delivers warnings through the application
logger after the handler returns. It contains logger panics, `runtime.Goexit`,
and returned errors. A blocking logger delays delivery and can prevent the
client from receiving the response if the server's write timeout expires. The
request stays owned until the logger returns.
You can enable the detector on idempotent routers and on routers with strict
error presentation.
Concurrent queries count safely; close rows before inspecting a scope because
query completion is reported when the stream closes. Framework savepoint commands still reach configured query observers but are
excluded from detector counts using their execution-path provenance. BEGIN,
COMMIT and ROLLBACK use driver methods and emit no statement events. Application
SQL is counted even when its text names transaction control. Counts include failed statements that reached execution.
Nested scopes of the same detector replace their parent's counters.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `testkit/dbassert`, `database/postgres`.

Inputs: `t *testing.T`, `config postgres.Config`, `run func(context.Context, *database.DB) error`.

To assert statement shapes in a test, pass connection settings and an operation
with the signature `func(context.Context, *database.DB) error`. This helper registers
the detector on the pool it opens. The operation must close its rows before returning:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_statement_shapes_test.go#database-runtime-1 -->
```go
detector, err := database.NewStatementDetector(database.DefaultStatementDetectorConfig())
if err != nil {
	t.Fatal(err)
}
db, err := postgres.Open(t.Context(), config, database.WithStatementDetector(detector))
if err != nil {
	t.Fatal(err)
}
t.Cleanup(func() {
	if err := db.Close(context.Background()); err != nil {
		t.Error(err)
	}
})
ctx, scope := detector.Begin(t.Context())
// The operation closes its rows before returning so the scope is complete.
if err := run(ctx, db); err != nil {
	t.Fatal(err)
}
dbassert.AssertStatementShapes(t, scope)
```

Import `testkit/dbassert` for the assertion. Only framework-compiled shapes are
shown as SQL text. The shared compiler renders a shape alongside SQL from its
validated declarations and AST: values become placeholders, repeated IN/ANY and
VALUES elements collapse, and column/cast and array boundaries remain structural.
Shape compilation starts only inside an active detector scope; inactive compiles
retain no fragment state or shape string. Reused plans re-evaluate the execution
context for each statement. SQL and its shape travel through private metadata, bound to
the exact statement. No parser decides whether arbitrary SQL is safe to display.

Raw/executor SQL, utility statements and anything without this metadata appear
only as `untrusted statement <fingerprint>`. An internal bounded normalizer helps
group equivalent raw statements; its output is never displayed. If normalization
fails (including oversized or malformed input), the original text is hashed
instead, never retained or printed. Fingerprints use HMAC-SHA-256 truncated to
128 bits, with a random 256-bit key per detector instance. They are stable within
that instance and differ across instances. Bound arguments never reach detection.
Retained compiler shapes are capped at 16 KiB; larger ones also use a fingerprint.
The normalizer is limited to 16 KiB and delimiter depth 64; hashing larger input
uses bounded temporary memory but time proportional to input length.

Every violation includes up to four distinct `file:line` call sites, captured at
execution entry only when a detector scope is active. The first stack frame outside
the framework module and runtime, `net/http` and testing frames identifies the
caller, even when rows close later. Framework-owned transaction and inspection goroutines retain
their entry call site when no immediate application frame is available. Stack inspection is bounded to 64 frames; an unavailable site
is explicit. File paths are source locations, not SQL or argument data. Exceeding
the shape or call-site cap marks the report incomplete: `AssertStatementShapes`
fails on either, `dbassert.RepeatedStatements` fails only on the shape cap, and the
detector logs one incomplete-observation warning per scope, alongside threshold
violations. Malformed SQL remains countable through its fingerprint and cannot
expose literal or identifier-form values through reports, warnings or assertions.

<a id="recipe-fail-on-repeated-statements"></a>
### Fail every HTTP test on repeated statements

Put this setup in the shared HTTP test builder before building the application.
Inputs are `t *testing.T` and `settings application.Settings`. Import `application`,
`testkit/dbassert`, and the standard library's `log/slog`.
The detector then fails the owning test when one request repeats a shape past the
threshold, or uses more shapes than it can count. It names the call sites, at most four.
Register application shutdown after creating the wrapper so shutdown finishes before
the wrapper's cleanup; later records are forwarded without reporting test failures.
With `nil` the application's log goes to
[the test's output](isolated-http-tests.md#recipe-failure-cause), which Go shows for a
failing test. Pass another `slog.Handler` to send it elsewhere, or
`slog.DiscardHandler` for no log.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_repeated_statements_test.go#fail-on-repeated-statements -->
```go
settings.HTTP.StatementDetector.Enabled = true
settings.HTTP.StatementDetector.AllowNonDevelopment = true
logger := slog.New(dbassert.RepeatedStatements(t, nil))
builder := application.New(settings, application.WithLogger(logger))
```

When one request repeats a bounded statement by design, allow it on that request
instead of raising the threshold for the whole application. Every other request, and
a regression past the limit, still fails. The allowance is a context value, so set it
where the server sees it: in the application code that runs the loop, or on a request
a test serves in-process with `handler.ServeHTTP`. A request sent to a test server
does not carry it:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_repeated_statements_test.go#bounded-repeated-statements -->
```go
// The import writes each of its at most forty lines with its own statement.
request = request.WithContext(database.AllowRepeatedStatements(request.Context(), 40))
```

In application code, pass the returned context only to the loop that repeats. Statements
executed with it are counted apart, each shape up to the limit; the rest of the request
keeps the configured threshold, also for the same statement. A nested call replaces the
limit; when one statement runs under several limits in a request, the highest applies to
their sum. Prefer [one set-based query](query-recipes.md#recipe-batch-lookup) where the rows allow it.

The detector does not count the framework's own transaction settings, such as the
search path that selects a feature's schema. Query observers still receive them.

## Application query observation

Pass `application.WithQueryObserver(observer)` to `application.New` to observe
statements on every framework-configured named database, including primary and
read endpoints, and the short-lived primary pool used by `RunDatabaseCommand`
for migration and seeding.
Direct infrastructure assembly offers `infrastructure.WithQueryObserver`.
A nil or repeated observer is rejected before startup. Each application retains
its own borrowed callback; callbacks are not global or composed implicitly.

The `database.QueryObserver` callback runs synchronously. It must return promptly
and must not query the database or retain the context. The pool waits for it during
shutdown and contains panics and `runtime.Goexit`. Events expose SQL text and
structural metadata without bound arguments. Raw SQL literals remain part of SQL text; use parameters for private
values. Statements using transactions and sessions retain their pool observer.
