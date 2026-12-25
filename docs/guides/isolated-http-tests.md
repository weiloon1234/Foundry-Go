# Isolated PostgreSQL HTTP tests

The [independent consumer](../../tests/fixtures/consumer/isolatedhttp/application.go)
uses ordinary application assembly, generated ORM declarations, typed HTTP DTOs and a real
PostgreSQL transaction per write. Handlers contain no test schema argument.

<a id="agent-entry"></a>
## Agent entry

- [Isolate PostgreSQL applications](#recipe-isolate-application)
- [Run HTTP or worker kernels](#recipe-run-kernels)
- [See why a request failed](#recipe-failure-cause)
- [Test credential routes over HTTPS](#recipe-https)
- [Act as a user without logging in](#recipe-acting-as)
- [Hash passwords at the lowest cost](password-hashing.md#recipe-test-hash-cost)
- [Record mail and assert dispatched jobs](#recipe-side-effects)
- [Wait for background work](#recipe-wait)
- [Test a schedule at a chosen time](scheduler.md#recipe-test-schedule)
- [Fail every HTTP test on repeated statements](database-runtime.md#recipe-fail-on-repeated-statements)
- [Retain failed test schemas](#recipe-schema-cleanup)
- [Configure Redis tests](#recipe-redis-test-config)
- [Remove one attachment original](#recipe-missing-attachment)

<a id="recipe-isolate-application"></a>
## Isolate an application

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `attachments`, `foundation`, `infrastructure`, `testkit/application` as `appstest`, `testkit/attachments` as `attachmentstest`, `testkit/http` as `httptest`, `testkit/postgres` as `pgtest`, `testkit/postgres/application` as `pgapp`, `testkit/redis` as `redistest`.
In the examples, `models` is the application's model package, and `isolatedhttp` and
`configuredprofile` stand for the application's own packages: each has `Defaults()`
returning its settings, `Build` assembling the application, and (for `isolatedhttp`)
`Migrations()` and the `Receipt` type that its after-commit callback receives. The
example passes a callback that does nothing.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_recipes_test.go#isolated-application -->
```go
func isolatedApplication(t testing.TB) *application.App {
	t.Helper()
	scope, archive := pgtest.Isolate(t), pgtest.Isolate(t)
	settings := isolatedhttp.Defaults()
	env, err := pgapp.Bind(settings.Services.Database,
		pgapp.On(scope, "main", "reporting").WithReads(),
		pgapp.On(archive, "archive"),
	)
	if err != nil {
		t.Fatal(err)
	}
	settings, err = settings.WithDatabaseScopes(env.Settings())
	if err != nil {
		t.Fatal(err)
	}
	settings.Services.Namespace.Environment = scope.Schema()
	app, err := isolatedhttp.Build(t.Context(), settings, func(context.Context, isolatedhttp.Receipt) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Start(t, app,
		infrastructure.MigrationTarget{Definitions: isolatedhttp.Migrations()},
		infrastructure.MigrationTarget{Connection: "archive", Definitions: isolatedhttp.Migrations()},
	); err != nil {
		t.Fatal(err)
	}
	return app
}
```

Use `FOUNDRY_TEST_POSTGRES_URL` only for the explicitly opted-in test database.
Without it these helpers skip ordinary tests; the required acceptance mode fails.
Every configured named connection must appear exactly once in `Bind`. Names in
one `pgapp.On` share a physical schema, while separate `Isolate` calls create
distinct namespaces. The default still aliases its selected named pool.

`Bind` replaces deployment endpoints/credentials with the opted-in test endpoint
and limits each pool to two connections. It preserves the global ceiling and
rejects a selection that exceeds it. Other connection policy stays as configured,
such as `statement_timeout`, `lock_timeout`, `sticky_read_window` and
`slow_query_threshold`. Original read routing is disabled unless
`WithReads` explicitly creates a second scoped pool on that same test database.
This tests routing behavior; it does not simulate asynchronous replica lag.

`WithDatabaseScopes` uses the same persistence targets as feature migration
grouping. Auth, audit, outbox, idempotency, notifications, extensions, reports,
telemetry, webhook and outbound capture, and PostgreSQL cache stores follow their
selected connection. Blank/`public` feature schemas mean the conventional default
and are replaced; another explicit schema must already match the selected scope.
Runtime handlers and consumer config types remain unchanged. Disabled features
are not enabled by the helper.

The failed-job archive is not moved. With `Worker.Archive.Enabled`, set
`Worker.Archive.Schema` to the schema of the scope bound to its connection (the
default connection when `Worker.Archive.Database` is blank). Otherwise
`Environment.Start` refuses its `public` migration target.

`Environment.Start` registers application cleanup before setup. It combines the
application's declared migrations (framework features and `Builder.Migrations`)
with the targets passed to it, validates them, and runs one ordinary migration
registry/history per retained namespace before starting providers. Identical
contributions from intentionally shared connections deduplicate; conflicting
migration definitions fail. Domain SQL must use ordinary
unqualified application tables or explicitly select the owned schema. No helper
rewrites SQL, creates a database/server, or wraps the whole test in rollback.

<a id="recipe-run-kernels"></a>
## Run test-owned kernels

A test builds the application and runs its HTTP kernel:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_recipes_test.go#run-http-test -->
```go
func TestConfiguredHTTPKernel(t *testing.T) {
	app, err := configuredprofile.Build(t.Context(), configuredprofile.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	baseURL := appstest.RunHTTP(t, app)
	client := httptest.Connect(t, baseURL)
	response, err := client.Do(t.Context(), client.Get("/profile"))
	if err != nil {
		t.Fatal(err)
	}
	httptest.AssertStatus(t, response, 200)
}
```

Run a worker kernel the same way. The application needs `Worker.Enabled`, and it
runs once, so it cannot be one that `RunHTTP` runs. Inputs: `t testing.TB`,
`app *application.App`.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_recipes_test.go#run-worker-test -->
```go
stop := appstest.RunKernel(t, app, foundation.Worker)
// Exercise this application's registered jobs before stopping it.
stop()
```

For the production HTTP kernel, run `app.Run(ctx, foundation.HTTP)`, obtain its
address with `app.HTTPReady(ctx)`, and use `testkit/http.Connect(t, "http://"+address)`.
For test-owned kernels, import `testkit/application` as `appstest` and use
`appstest.RunHTTP(t, app)` to obtain the base URL. It waits up to 10 seconds for
HTTP readiness and stops waiting when the application finishes. A boot failure
stops the kernel and fails the test with its run error.

`appstest.RunKernel(t, app, foundation.Worker)` returns an idempotent stop function
and registers it with test cleanup. Stop cancels the run and waits for
`StopDelay() + ShutdownTimeout() + 2*time.Second`. A nil or cancellation-only run
result succeeds. A failure joined with cancellation or an expired drain wait
fails the test. Call stop explicitly to assert on shutdown before the test ends.

An application runs once. A second `RunHTTP`, `RunHTTPS` or `RunKernel` call for
the same application fails the test. To serve HTTP and run jobs in one
application, call `app.RunKernels(ctx, foundation.HTTP, foundation.Worker)`.

The [complete integration test](../../tests/fixtures/consumer/isolatedhttp/isolation_test.go)
shows client, kernel and application ownership. Register clients after the app
so client cleanup runs first. The application drains handlers/tasks before pools.
`testkit/http.New` remains available when a handler-owned test server is enough.

## Parallel execution and application concurrency

When integration tests use `t.Parallel()`, `Environment.Start` limits concurrent top-level test groups to `pgapp.DefaultConcurrency` (8 by default) per test process.

Each bound endpoint has a two-connection pool; `WithReads` adds a separate read pool. Total connection use depends on the configured endpoints and the number of applications each test starts. The limiter does not impose a process-wide database connection ceiling. Set `FOUNDRY_TEST_APP_CONCURRENCY` to a positive integer before starting the test process to override the default. An invalid value makes `Environment.Start` return an error.

Concurrency slots are tracked per top-level test name (`t.Name()` truncated at the first `/`). If a single test or its subtests boot multiple applications (e.g. testing background workers alongside HTTP servers), all applications in that test share the single slot by reference counting. This avoids requiring another slot when a test starts a second application; it does not bound applications within that group. The slot is released only after all applications in that test have completely shut down and drained their connection pools.

> [!NOTE]
> Concurrency limits are enforced per test process. When running `go test -p N ./...`, the Go toolchain executes `N` package test binaries in parallel. Each package process enforces its own concurrency limit against the shared database server.

### Parallel isolation contract

Every test running under `t.Parallel()` must maintain strict isolation across the following resources:

| Resource | Parallel Isolation Requirement |
|---|---|
| **Database Schema** | Allocate a unique schema with `pgtest.Isolate(t)` and bind it via `pgapp.Bind` / `pgapp.On(scope, ...)`. Handlers execute within their isolated schema; never query unscoped public tables. |
| **Redis & Keyspace** | Set a unique namespace on `settings.Services.Namespace.Environment` (e.g. `scope.Schema()`). Never run `FLUSHDB` or `FLUSHALL`. |
| **HTTP Ports** | Bind exclusively to ephemeral ports via `settings.HTTP.Server.Address = "127.0.0.1:0"`. Obtain the assigned port dynamically via `app.HTTPReady(ctx)`. For a native TLS test server, use `NewTLSServer` from the standard library's `net/http/httptest` package. |
| **Storage & Uploads** | Use test-owned temporary directories via `t.TempDir()`. Never write to static or shared filesystem paths. |
| **Clock** | Inject `testkit.NewClock(time)` via `application.WithClock(source)`. Advance application time deterministically via `source.Advance(...)`; never call `time.Sleep`. |
| **Environment Variables** | **Never call `t.Setenv` or `os.Setenv` in parallel tests.** The environment is shared by the whole process, and the testing package rejects `t.Setenv` in tests with parallel execution or a parallel ancestor. Configure settings through typed `Settings` structs or CLI options. |
| **Global State** | Do not mutate package-level variables, `http.DefaultClient`, or `slog.SetDefault`. Pass test-owned clients and loggers explicitly. |

### Marking a test serial

If a test genuinely requires process-wide environment variable mutations or unshareable host state (such as testing CLI commands that read `os.Environ` directly, or spawning external daemon processes), mark the test as serial simply by **omitting `t.Parallel()`**.

Within one test binary, top-level parallel tests wait for top-level serial tests
to finish. Parallel subtests wait for their parent to return. Serial tests also
acquire a concurrency slot through `Environment.Start`.

<a id="recipe-failure-cause"></a>
## See why a request failed

Give the application a logger that writes to the test. `testkit.LogHandler(t)`
writes redacted JSON lines, info level and above, which Go shows for a failing
test or under `go test -v`, and writes nothing after the test's cleanup. Input:
`t testing.TB`. A test that uses `dbassert.RepeatedStatements(t, nil)` as its log
handler already has this log.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_diagnosis_test.go#log-to-test -->
```go
logger := application.WithLogger(slog.New(testkit.LogHandler(t)))
```

By default the server failure record holds types, fault notes, classifications and
panic frames, never error text. For a failed statement it names what PostgreSQL
reported, such as `database_sqlstate` `42703` and `database_condition`
`undefined_column`. For tests and local development, enable

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_diagnosis_test.go#local-failure-text -->
```go
settings.HTTP.FailureText.Enabled = true // http.failure_text.enabled
```

to add `error_text`, the distinct messages of the error chain bounded to 4 KiB, to
that log record and to the failure records of [jobs](jobs-operations.md#failure-logging-and-hooks)
and [scheduled runs](scheduler.md), and nowhere else. Responses, request observations, telemetry and error
reporters stay redacted. `Build` refuses the setting unless
`Services.Namespace.Environment` is exactly `development` or `testing`; there is
no override. An isolated application that needs a unique namespace can set
`Namespace.Application = scope.Schema()` and `Namespace.Environment = "testing"`.
To see which statement failed, turn on the
[statement log](database-runtime.md#development-statement-log) in the same way.

`testkit/http.AssertStatus` adds the public error envelope to its message: error
code, request ID, and up to eight issue paths, codes and messages. For any other
body it reports only the size and media type.

<a id="recipe-https"></a>
## Test credential routes over HTTPS

Credential routes and `Secure` cookies refuse cleartext. `appstest.RunHTTPS(t, app)`
runs the HTTP kernel behind a test TLS server and returns a `*testkit/http.Client`
that trusts its certificate. That server forwards from loopback like a
TLS-terminating proxy, so the application under test must trust loopback:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_diagnosis_test.go#trust-https-test-server -->
```go
builder.Use(foundryhttp.TrustedProxy(foundryhttp.TrustedProxyConfig{
	Proxies:       []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
	Headers:       []foundryhttp.ProxyHeader{foundryhttp.XForwardedForHeader()},
	OriginHeaders: []foundryhttp.ProxyOriginHeader{foundryhttp.XForwardedOriginHeaders()},
}))
```

An application that already declares its own `TrustedProxy` adds those networks
and headers to that declaration instead. A cookie or CSRF policy with an origin
allow-list must allow `client.URL`, whose port changes on each run.
`RunHTTP` serves cleartext.

For a browser-side client test, such as a generated TypeScript client, write
`client.CertificateAuthority()` (PEM) to a file in `t.TempDir()` and give it to
that process as an extra authority (Node.js: `NODE_EXTRA_CA_CERTS`), with
`client.URL` as its base URL.

<a id="recipe-acting-as"></a>
## Act as a user without logging in

Bearer requests work over cleartext, so `ActingAsToken` works against `RunHTTP`.
It issues a real token through the application's token service, without a login
request or password hashing. Inputs: `app`, the `tokens` service the application's
guard uses, and `proof` from `auth.NewProof` for the user. Imports: `testkit/application`
as `appstest`, `testkit/http` as `httptest`, `auth`, `auth/token`, `model`.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_fakes_test.go#acting-on-application -->
```go
// actingClient runs app and returns a client holding a real access token, without
// a login request. tokens is the token service the application's guard uses.
func actingClient(t testing.TB, app *application.App, tokens *token.Tokens[models.User, model.ID[models.User]], proof auth.Proof[models.User, model.ID[models.User]]) *httptest.Client {
	t.Helper()
	client := httptest.Connect(t, appstest.RunHTTP(t, app))
	return httptest.ActingAsToken(t, client, tokens, proof, token.IssueOptions[models.User]{Name: "test"})
}
```

<a id="recipe-side-effects"></a>
## Record mail and assert dispatched jobs

A built application needs no separate fakes: name a custom mail driver and pass the
recording one with `application.WithMailDriver`, and keep jobs on the process-local
driver. Without a worker kernel, dispatched jobs stay queued for assertions.
Imports include `testkit/email` as `emailtest` and `testkit/jobs` as `jobstest`;
`background` and `mailing` stand for the application's own job and mail packages.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_fakes_test.go#faked-application -->
```go
// fakedApplication assembles the application with a recording mail driver and
// the process-local job queue, and runs its HTTP kernel.
func fakedApplication(t testing.TB) (*application.App, *memory.Driver) {
	t.Helper()
	mail := emailtest.New(t, 16)
	settings := application.DefaultSettings()
	settings.HTTP.Server.Address = "127.0.0.1:0"
	settings.Services.Namespace = keyspace.Namespace{Application: "tooling", Environment: "testing"}
	mailer := infrastructure.DefaultMailerSettings()
	mailer.Driver = "recorder"
	sender, err := email.ParseAddress("app@example.test")
	if err != nil {
		t.Fatal(err)
	}
	mailer.Config.From = sender
	settings.Services.Mail.Mailers = infrastructure.Mailers{"default": mailer}
	settings.Services.Jobs.Connections = infrastructure.JobConnections{"default": infrastructure.DefaultJobConnectionSettings()}
	app, err := application.New(settings, application.WithMailDriver("recorder", mail)).
		Jobs(application.Job(background.WelcomeJob, func(application.Services) (jobs.Handler[background.Welcome], error) {
			return func(context.Context, background.Welcome) error { return nil }, nil
		})).
		Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	appstest.RunHTTP(t, app)
	return app, mail
}
```

The test then asserts on the application's own dispatcher and mailer. Inputs:
`app`, `mail` from `fakedApplication(t)`, a `user` ID, and `from`/`recipient` addresses.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_fakes_test.go#faked-assertions -->
```go
connection, err := app.Resources().Jobs.Default()
if err != nil {
	t.Fatal(err)
}
// A request to the application would dispatch this.
if _, err := background.DispatchWelcome(t.Context(), connection, user); err != nil {
	t.Fatal(err)
}
jobstest.AssertPushed(t, connection.Dispatcher(), background.WelcomeJob, connection.DefaultQueue(), func(job background.Welcome) bool {
	return job.UserID == user
})

mailer, err := app.Resources().Mailer()
if err != nil {
	t.Fatal(err)
}
sender, err := mailing.NewSender(mailer, from)
if err != nil {
	t.Fatal(err)
}
if _, err := sender.Send(t.Context(), mailing.Welcome{Recipient: recipient, Name: "Ada"}); err != nil {
	t.Fatal(err)
}
emailtest.AssertRecipientCount(t, mail, recipient, 1)
```

An application runs once, so `appstest.RunKernel` cannot add a worker to the
application that `fakedApplication` runs. To run the queued jobs, set
`settings.Worker.Enabled = true` and, in place of `appstest.RunHTTP`, run
`app.RunKernels(ctx, foundation.HTTP, foundation.Worker)` in a goroutine. Wait for
`app.HTTPReady(ctx)` before dispatching, then [wait for the job](#recipe-wait). Cancel
`ctx` and receive the run result during test cleanup.

<a id="recipe-wait"></a>
## Wait for background work

Never sleep for a fixed time. One helper exists for each thing a test waits for:

| Wait for | Helper |
| --- | --- |
| a job | `testkit/jobs.AwaitState` |
| a scheduled run | `testkit/schedule`, see [Test a schedule](scheduler.md#recipe-test-schedule) |
| a row, a mail or any other state | `testkit.Eventually` |

`AwaitState` returns the job's record once it reaches the wanted state. It fails at
once when the job ended in another state, and after ten seconds otherwise. The
failure names the state, the attempts and the reasons, never the payload. Inputs:
the running application's `dispatcher` and the `receipt` of the dispatch:

<!-- compiled-source: tests/fixtures/consumer/background/module_test.go#await-job -->
```go
jobstest.AwaitState(t, background.WelcomeJob, dispatcher, receipt.ID, "", jobs.Succeeded)
```

An empty queue selects the queue of the job's policy. A job dispatched through
`Definition.On(connection)` is in `connection.DefaultQueue()`: pass that, and
`connection.Dispatcher()`.

`Eventually` calls a check until it returns nil. Let the error name the state that was
found, because the failure shows the last one. `scalar` reads one number here:

<!-- compiled-source: tests/fixtures/consumer/teamworkflow/fixture_test.go#wait-for-state -->
```go
func awaitCount(t testing.TB, db *database.DB, want int64, statement string) {
	t.Helper()
	testkit.Eventually(t, 5*time.Second, func() error {
		if got := scalar(t, db, statement); got != want {
			return fmt.Errorf("%s is %d, want %d", statement, got, want)
		}
		return nil
	})
}
```

<a id="recipe-schema-cleanup"></a>
## Pool scope and retained data

The typed adapter `postgres.Config.Schema` selects one validated existing schema.
New and replacement connections establish it and UTC, verifying schema
existence/USAGE, before application access. A checkout restores them when the
server reports a changed `search_path` or `TimeZone` (PostgreSQL 18; older
servers restore on every checkout) and discards a connection if restoration
fails. A connection whose session created temporary objects is discarded on its
next checkout, even if they were dropped, so session tables never reach another
borrower. A missing scoped table cannot fall back to `public`; a
missing/inaccessible schema fails startup. An empty Schema preserves the
existing unscoped adapter behavior.

The `search_path` lists the application schema and then `pg_temp`, so temporary
tables cannot shadow application tables; PostgreSQL's implicit catalog
resolution remains available. See the [PostgreSQL schema rules](https://www.postgresql.org/docs/18/ddl-schemas.html#DDL-SCHEMAS-PATH).
This adds one bounded driver round trip per checkout (a catalog call when the
scope is unchanged). It does not reset arbitrary
session state or provide a security sandbox for fully qualified SQL/shared roles.
Use `database.Session.Discard` for custom session state such as advisory locks;
do not mutate the pool's schema from domain code. Transactions/session scopes
retain their selected connection until their callback exits.

After a passing test, `testkit/postgres` removes only that test's generated schema,
including its committed rows and migration history. Failure, panic or
`FOUNDRY_TEST_KEEP_SCHEMAS=1` retains it for diagnosis. A test that creates an object
outside its schema must clean up only that exact object on success, with the same
retention rule. Do not add a second cleanup script or remove retained schemas as
routine maintenance. The helper logs namespace identifiers without credentials.
Temporary PostgreSQL session objects naturally expire when their session closes.

Cache/Redis/queue namespaces, local storage directories and external services
need their existing independent test configuration when enabled; schema isolation
does not automatically isolate those resources. Set a distinct application
namespace and use test-owned directories/backends. Tests requiring database-wide
extensions or settings remain separate, explicitly configured integration tests.

<a id="recipe-redis-test-config"></a>
## Configure Redis test connections

Use the testkit parser once, including its optional username and password, then
convert the result to application settings. Give each test a unique application
namespace. Do not read credentials again or flush a shared store.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_recipes_test.go#redis-test-settings -->
```go
func redisSettings(t testing.TB) infrastructure.RedisSettings {
	t.Helper()
	connection := infrastructure.RedisSettingsFromConfig(redistest.Config(t))
	settings := infrastructure.DefaultRedisSettings()
	settings.Connections = infrastructure.RedisConnections{"default": connection}
	return settings
}
```

Inputs: `t testing.TB`, `builder *application.Builder`.

Register key cleanup from the configured builder before `Build` or client startup,
so application shutdown runs first. Every connection in this inventory must use
`Config(t)`'s test endpoint. Inventory cleanup includes derived job, lease and
cache-generation namespaces and ignores pub/sub channels.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_recipes_test.go#redis-test-cleanup -->
```go
inventory, err := builder.RedisKeys()
if err != nil {
	t.Fatal(err)
}
redistest.Cleanup(t, inventory)
```

Passing tests remove only their registered exact key prefixes. Failure, panic or
`FOUNDRY_TEST_KEEP_REDIS_KEYS=1` retains them and logs the prefixes for inspection.
Cleanup uses an independent client, a 30-second timeout, `SCAN COUNT 128` and
`UNLINK` batches of at most 128 keys. Cleanup errors fail the test. A failure in a
cleanup registered before Redis cleanup runs too late to retain keys.

For features built directly, call
`redistest.CleanupNamespace(t, namespace, cache.KeyFeature, cache.NamespaceKeyFeature)`
before opening clients, supplying the features that write keys. Include the
namespace-generation feature when using cache stores. Cleanup appends `*` only
after each exact feature/application/environment prefix; it never flushes a store.

<a id="recipe-missing-attachment"></a>
## Simulate a missing attachment object

Inputs: `t testing.TB`, `manager *attachments.Manager`, `file attachments.File[models.User]`.

Pass the selected file from a collection result or a loaded model slot. The helper
removes that original object and retains its metadata and other files. Use only
test-owned storage. See [attachments](attachments.md) for creating and loading files.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_recipes_test.go#missing-attachment-object -->
```go
attachmentstest.RemoveBackingObject(t, manager, file)
```

