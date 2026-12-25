# PostgreSQL

`database/postgres` adapts the approved pgx driver to Foundry's [database runtime](database-runtime.md). Consumers use Foundry rows, transactions and errors; they do not need a driver import or process-global registration. The driver version is pinned in root [go.mod](../../go.mod).

## Configuration and application ownership

Start with `postgres.DefaultConfig()`, then supply `Host`, `Database`, `User`, and `Password` (`secret.String`) from your typed application configuration. `Port` defaults to 5432. `postgres.New(config)` constructs an adapter without connecting, `postgres.Open(ctx, config)` opens and verifies a pool, and `postgres.Module(providerID, poolKey, config)` creates a fresh pool during each application's lifecycle. The [executable independent consumer](../../tests/fixtures/consumer/postgres_test.go) registers that module, resolves `foundation.Key[*database.DB]`, executes a bound query and runs a transaction with after-commit work.

`postgres.ParseURL(secret.New(value))` accepts an explicit `postgres://` or `postgresql://` URL with a user, TCP host and database. Credentials and database names are URL-decoded. An omitted port uses the default; an empty or invalid explicit port fails. Only `sslmode` and `application_name` query settings are accepted, once each. Configure other options through typed fields. Unknown settings fail rather than being ignored. Keyword DSNs, Unix sockets and multi-host failover are not exposed by this adapter.

Configuration never obtains credentials or endpoint settings from libpq environment variables, password files or service files. A nonempty `PGSERVICE` is rejected because the upstream parser resolves it before returning its configuration; remove it from the application process and supply Foundry configuration explicitly. Other upstream parsing settings are masked, and session parameters are set explicitly to the selected application name and UTC timezone. Construction never runs schema changes. Apply [migrations](migrations-and-seeding.md) explicitly.

## TLS and resource limits

`postgres.VerifyFull` is the default: TLS 1.2 or newer with server identity verification and no plaintext fallback. An optional standard `*tls.Config` supplies trusted roots, a server name or client certificates. Foundry copies the configuration and certificate pools; certificate/key material must remain immutable after registration, as required by `crypto/tls`.

`postgres.RequireTLS` encrypts transport but does not verify the server's identity. `postgres.DisableTLS` explicitly permits plaintext, for example through the existing isolated local development tunnel. Disabled TLS cannot also receive a TLS configuration. Unsupported modes or conflicting version bounds fail validation.

`Config.Pool` uses `database.DefaultPoolConfig()` as its source of defaults and owns connect/acquisition/commit/startup deadlines and pool bounds. Each connection is recycled at a random point in the last fifth of `Pool.MaxLifetime`, so connections opened together (after a deploy or failover) do not expire and reconnect together.

`StatementTimeout`, `LockTimeout` and `IdleInTransactionSessionTimeout` set PostgreSQL's `statement_timeout`, `lock_timeout` and `idle_in_transaction_session_timeout` once per connection, in whole milliseconds; zero keeps the server default. A statement exceeding its limit fails with `database.QueryCanceled`; a lock wait with `database.LockNotAvailable`; a session left idle inside a transaction is terminated by the server and its next use fails. Configured connections expose them as `primary.statement_timeout`, `primary.lock_timeout` and `primary.idle_in_transaction_session_timeout` (and the matching `read.` keys), next to `primary.pool.commit_timeout` and `primary.pool.startup_timeout`; `slow_query_threshold` of one connection, or of the database settings for every connection without its own, enables [slow-statement logging](database-runtime.md#statement-instrumentation).

With a `Schema`, the connection's `search_path` is the application schema followed by `pg_temp`, so session temporary tables cannot shadow application tables. The scope is validated when a connection is established. On servers that report `search_path` (PostgreSQL 18 and later), a checkout restores the scope when the reported path or `TimeZone` differs. Servers that omit `search_path` restore it on every checkout. Each scoped checkout also discards a connection with a temporary schema (one simple-protocol catalog call when the scope is unchanged), even if the session already dropped its temporary objects. `StatementCacheCapacity` defaults to 512 per connection; zero disables statement caching and uses describe/execute. `MaxProtocolMessageBytes` defaults to 64 MiB and bounds a protocol message body, not the total query result. Streaming consumers must still close rows, set execution deadlines and bound application collections. An oversized protocol message fails the query; normal pool cleanup releases its connection ownership.

## Custom PostgreSQL types

Use `Config.RegisterTypes` to configure native PostgreSQL codecs once for each
physical connection. Foundry calls the hook during connection setup, before the
connection becomes available to queries. The hook receives a `*postgres.TypeRegistry`
with three operations:

- `LoadType(ctx, name)` loads an existing server type and returns `*pgtype.Type`.
- `RegisterType(descriptor)` registers that descriptor with protected conversion
  callbacks.
- `RegisterDefaultPgType(value, name)` maps a Go type to a registered PostgreSQL
  type for queries that need type inference.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database/postgres`.

For example, after migrations have created `app.order_status`:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_postgres.go#postgresql-1 -->
```go
type OrderStatus string

config := postgres.DefaultConfig()
// Supply endpoint and credentials from the application's typed configuration.
config.RegisterTypes = func(ctx context.Context, types *postgres.TypeRegistry) error {
	status, err := types.LoadType(ctx, "app.order_status")
	if err != nil {
		return err
	}
	if err := types.RegisterType(status); err != nil {
		return err
	}
	return types.RegisterDefaultPgType(OrderStatus(""), status.Name)
}
```

The registry is valid only while the hook runs. Do not retain it or mutate
registered descriptors afterward, and let no codec change the type map that pgx
passes to it: nothing contains the code that it puts there, so that a
`runtime.Goexit` in it can block the connection. Foundry contains registry callbacks and keeps
connection-owned descriptor graphs, including their shared child types and
aliases. Registration failures prevent that connection from entering the pool.
Use qualified names with `LoadType`. It resolves the target under the original
search path, restricts native metadata discovery to `pg_catalog, pg_temp`, then
restores the original path. These explicit setup queries run before application
statements and are not query-observer events. Discovery or restoration failure
prevents connection admission. The hook runs again
when the pool creates a replacement connection. Ordinary queries and query
rewriters do not trigger registration catalog reads.

Move calls to native `conn.TypeMap().RegisterType` and `RegisterDefaultPgType`
from query rewriters into this hook. Foundry checks the native encoding-plan
cache before and after a custom rewriter through pgx's public API. Registration
inside the rewriter invalidates that cache, so Foundry rejects the rewritten
statement, directs the caller to `postgres.Config.RegisterTypes`, and discards
the connection without automatically retrying the operation. Even re-registering
the same descriptor pointer is rejected conservatively because pgx invalidates
its cache for that call. Custom rewriters may still change SQL and arguments or
execute their own SQL without changing the type registry. A rewriter can also leave
functions in the connection's type map, so after the first one Foundry converts each
value on that connection in a goroutine of its own. Large reads are then several times
slower; a rewriter that runs often deserves its own pool.

## Errors and transaction outcomes

The adapter classifies structured SQLSTATE values for unique, foreign-key, not-null, check, exclusion and restrict violations, serialization conflicts, deadlocks, `57014` query cancellation (`QueryCanceled`, including `statement_timeout`), `55P03` lock waits (`LockNotAvailable`), `55006` objects in use, `25006` read-only transactions, `25P03` idle-in-transaction timeouts, class 22 data errors (right truncation, invalid text representation, numeric range, datetime format/overflow, division by zero, otherwise `DataException`), class 53 resource exhaustion (`InsufficientResources`, with `53300` connection limits `Unavailable`) and unavailable connections. `database.Error` retains SQLSTATE and constraint identity. Normal error formatting omits statement text, bindings and driver messages; unwrapped driver causes may contain private data.

Only explicit server rejection evidence confirms rollback after a failed commit. For a single statement sent outside an explicit transaction, the adapter confirms no commit only when the request was never written (`pgconn.SafeToRetry`) or the server rejected it with a statement-aborting SQLSTATE class; connection loss, cancellation, resource and unknown-completion failures stay uncertain. `40003` (statement completion unknown), connection loss and unknown driver errors retain uncertainty. A PostgreSQL COMMIT that actually returns ROLLBACK is recognized as rejected. Foundry does not retry a transaction callback by itself; only an explicit [`database.Retry`](database-runtime.md#transaction-scopes) call runs one again. Reconcile uncertain writes through application idempotency information.

## Acceptance and public test helpers

Run `make test-postgres` using the [contributing instructions](contributing.md#postgresql-acceptance). It requires an isolated test URL, runs fresh tests in the root and fixture modules with race detection, and honors the Makefile's package exemptions. It fails if the database configuration is missing. Ordinary tests skip the real database cases when no URL is supplied.

## Connection poolers

PgBouncer in transaction pooling mode gives each transaction, not each client session, a server connection. Foundry transactions and savepoints work because they stay inside one transaction. Session-level state does not survive between statements outside a transaction, also inside a `Session` callback. For the statement cache, use a pooler that supports protocol-level prepared statements (PgBouncer with `max_prepared_statements` set). Setting `StatementCacheCapacity` to zero is not a substitute: the driver then describes and executes a query in two round trips, which the pooler can send to different server connections. Keep `Schema` empty and use schema-qualified names or the pooler's database `search_path`. Run migrations through a direct (session-mode) connection, because they rely on session advisory locks and session settings. Configure server timeouts on the pooler's database or role rather than as per-connection startup parameters when the pooler strips them.

`testkit/postgres.Config(t)` reads the explicit test URL. `Open(t, adjustments...)` creates a test pool and registers bounded cleanup. `Namespace(t, db)` creates a unique schema in that configured test database and returns its safe identifier. The caller owns `db` and its closure. Register application cleanup afterward so shutdown runs before schema cleanup. `Isolate(t)` registers schema cleanup before any scoped pool opens. When setup must name a schema before creating it, `PrepareNamespace(t)` returns its name and a creation function. Call it before registering pool or application cleanup, then call the creation function once when setup is ready. Cleanup owns the schema only after creation succeeds.

Passing tests remove only their own generated schemas. Failed or panicking tests retain them, including a parent's shared schema when a subtest fails. Set `FOUNDRY_TEST_KEEP_SCHEMAS=1` to keep passing schemas too. Cleanup uses an independent pool with a five-second statement timeout and a 100 ms lock timeout. Drops in one database run one at a time, and a drop waits up to two minutes for its turn. Before dropping, cleanup checks catalog dependencies and retains the schema if an outside object depends on it or the check fails. Drop failures are logged without failing the test. A cleanup registered before namespace creation runs after the drop, so its later failure cannot retain the schema. `KeepSchemas(t)` shares the retention decision with tests that clean up exact objects they created outside their schema. The helpers never reset or drop a database. Supply only the project's isolated test database. See [PostgreSQL acceptance](contributing.md#postgresql-acceptance).

Real PostgreSQL coverage includes selected database/user and UTC timezone, exact bound values, streaming and pool exhaustion, cancellation, unavailable endpoints, protocol message limits, rollback, savepoints, after-commit ordering, read-only transactions, constraint metadata, deferred commit rejection, serializable conflicts, deadlocks, concurrent migrations, checksum drift and repeatable seeding. The consumer verifies application assembly and transactions through public imports.

Protocol fixtures separately inject lost commit responses, cleanup errors and callback failures that are difficult to trigger reliably against a live server. TLS settings and configuration isolation have unit coverage; the local acceptance server does not certify a deployed TLS setup. [Model reads](model-queries.md) execute through this adapter; raw scanning remains an explicit runtime boundary.
