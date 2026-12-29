# Changelog

## v1.11.0 — 2026-12-30

One record is locked by its key with one short call. There is no migration, and the deploy tools are the same.

What needs a look before the upgrade:

Nothing.

ORM:

- `orm.RequireKeyLocked(ctx, tx, models.Users.Table, id)` reads one record by its key and holds the lock of `orm.Lock` until the transaction ends, or returns `database.NotFound`. It is `orm.RequireKey` for a record that the transaction is about to change, and it equals `orm.RequireLocked(ctx, tx, orm.Lock(models.Users.Query().Where(orm.Eq(models.Users.Key(), id))))`, which stays the form for any other filter, scope or lock strength.

## v1.10.0 — 2026-12-29

A route that is slow by design can stay out of the latency alert and keep its error reports. There is no migration, and the deploy tools are the same.

What needs a look before the upgrade:

Nothing.

Telemetry:

- `telemetry.RoutePolicy` has a new optional list, `LatencyExcludedRoutes`, for routes that are slow by design, such as a long-polling route that waits for an event. Only their durations are left out: of the latency rule, and of the P95 in `TrafficSummary` unless the read includes excluded routes. Their failures still count for the HTTP errors rule, their backend issues are collected, and a traffic read lists them. Until now a route could not be left out of the latency rule alone: `ExcludedRoutes` and `ExcludedPrefixes` also drop its error reports.
- An application that has such a route in `ExcludedRoutes` for that reason can move it to the new list. A route in both places is refused at `Build`. The configuration key is `features.telemetry.collector.routes.latency_excluded_routes`.

Library updates: smithy-go 1.32.1.

- It ends a data race between event streams of one AWS client. The framework uses no event stream.

## v1.9.3 — 2026-12-29

The libraries are up to date, among them a PostgreSQL driver with three security fixes, and an application that gives up its start says why. There is no migration and no new setting, and the deploy tools are the same.

What needs a look before the upgrade:

- **Upgrade step.** The PostgreSQL driver pgx 5.14.0 supports PostgreSQL 15 to 19 and no longer 14. Move a database that still runs 14 to a newer version first.

Corrections:

- An application that gives up its start because PostgreSQL or Redis is away always names the reason, such as "Redis is not reachable". When the last attempt began just before the end of the startup timeout, the error was now and then only "Redis operation failed" with a deadline.

Library updates: pgx 5.14.0, aws-sdk-go-v2 1.51.2 with `config` 1.34.3, `credentials` 1.22.3 and `service/s3` 1.119.3, smithy-go 1.32.0 and phonenumbers 2.1.3.

- pgx 5.14.0 closes three security reports (GHSA-w722-7wvf-5whx, GHSA-xj8m-whmx-jxhc and GHSA-6h54-xp68-7vc5). `database/postgres` was not affected: it offers no `verify-ca` mode, sends no argument through the simple protocol and has no `CopyFrom`. An application that imports pgx itself should read them.

## v1.9.2 — 2026-12-28

A command of the deploy tools that is cut off, for example because the server restarts, can be finished in four more cases. There is no migration and no new setting.

What needs a look before the upgrade:

- **Blocked server fix.** When the process ended while `ACTION=tools-apply` copied the templates of the new tools, `ACTION=upgrade-resume` answered `tools_version_conflict` each time, and the server refused every other change. The same happened to a repeated `make bootstrap` when the first tools of a new server were copied. Both now remove the half-written file and go on. A server that is already blocked finishes with the tools that it began with, so it needs one step by hand: delete the file `.<name>.<8 characters>` in `/usr/local/lib/foundry/tools/<digest>/server/templates`, and then repeat the command from the same Foundry-Go version.
- **Blocked server fix.** When the process ended directly after `make bootstrap` had created the PostgreSQL cluster, or while a further try removed it, each further `make bootstrap` failed. The cluster was new and had never started. It is now removed completely and created again. One that has started is never touched, as before.
- **Upgrade step.** The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

Corrections:

- `ACTION=backup-keys-rotate` and `ACTION=dns-token-rotate` that fail put back the last key that was proven. After an earlier attempt that was cut off they put back the key of that attempt, although nothing had proven it, and said that the previous one was restored. pgBackRest or Certbot then used a key that could be wrong. A DNS token from such an attempt counts as proven as soon as a test renewal of Certbot passes with it.
- A backup that was cut off left a readable copy of the instance's secrets, or of the backup keys, in a directory that only root can open. The next backup removes it.

## v1.9.1 — 2026-12-28

A client that starts a message and never finishes it no longer locks others out of a plain WebSocket server with a few bytes. There is no migration and no new setting.

What needs a look before the upgrade:

- **Security fix.** A plain WebSocket endpoint with `Backpressure` counted each arriving message in full, as `MaxMessageBytes`, against the bytes that all connections share. With messages of 1 MiB, 256 connections that each sent a few kilobytes of an unfinished message kept every other client out until `AssemblyTimeout`. The shared limits now count what arrived, plus at most 4 KiB for the part that comes next. Set `MaxTerminalBytes` too: without it each open connection still reserves a whole `MaxMessageBytes`, also when it sends nothing. A client that really sends most of a large message still holds what it sent, so check who a client is in the admission step, before the upgrade. A message can now end with 1013 when the shared limits are used up while it arrives, as it always could without `Backpressure`. The room in the message's own connection is still kept for all of it.

## v1.9.0 — 2026-12-28

One server can hold many more plain WebSocket connections, and the deploy tools can raise the number of connections that nginx accepts. There is no migration and no new required setting.

What needs a look before the upgrade:

- **Upgrade step.** The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

Additions:

- `MaxTerminalBytes` in `plain.Limits` sets how many bytes an open connection reserves for its last message. Without it the reservation stays one whole `MaxMessageBytes`, so 255 idle connections of an endpoint with messages of 1 MiB and one message on its way used up the 256 MiB of the server, and `Send` returned `fault.Overloaded` on every plain endpoint. With 4 KiB, 250 connections reserve 1 MB. See [many connections](docs/guides/websocket-plain.md#size-many-connections).
- The server logs a warning at its start when the idle connections of a plain WebSocket endpoint do not fit its bytes before `MaxConnections` is reached, and names the endpoint and the number that fits. A second warning says when all endpoints together do not fit. The server starts as before.
- `ACTION=nginx-connections` raises the number of connections that each nginx worker accepts (768 on Ubuntu, two for each client that nginx passes on) and the number of files that it may open. It changes only these two numbers in `/etc/nginx/nginx.conf`, shows the change before it asks, never lowers a number, and succeeds only when the new workers run with it. From then on Ubuntu's automatic updates skip an update of nginx that brings another version of this file. See [the connections of nginx](docs/guides/deployment-host-services.md#connections-that-nginx-accepts).
- A `backup_stale` problem of the server report says so in its `detail` when the last backup is recent and only the configuration changed after it. The next backup clears it.

Corrections:

- A server whose deploy tools do not know an action yet answers `host_upgrade_required` and names the two commands. When only the tools of a newer release had the action, the answer was "server returned no valid JSON".
- `App.Start`, and `Run` and `RunKernels` with it, return the reason of a failed start also when their context ends at the same moment. They returned `context.Canceled` instead now and then, for example in a process or a test that stops because the application ended; only the log had the reason.

## v1.8.0 — 2026-12-27

Programs that are built with the framework are more than a fifth smaller, `foundry models check` finds an insert that forgets a required column, the labels of enums reach the browser without a list written by hand, and a foreign program on a server can run under a system account of its own. There is no migration and no new required setting.

What needs a look before the upgrade:

- **Upgrade step.** Run `foundry generate`, export the contracts again (`contracts:export`) and build the client. `foundry upgrade` does all three. Every generated model table changes. A table that an earlier release generated still works, but the program becomes smaller only when none of them is left.
- **Upgrade step.** The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.
- **Behaviour change.** In an application with a `Catalog`, the contract export adds each enum with declared labels that an exported type, a request parameter or a table filter uses. The generated constant of an added enum then has `labels`, and its `cases` keep the order of the Go constants; they were sorted by value. The manifest of a portal has only the enums that it uses. A label without a translation in one of the locales refuses the export with `[label-untranslated]`. Remove the definitions from `Sources.Enums` of `manifest.Build`, except those of enums that nothing exported uses, or that have no labels while a page needs their order. A test that counts the enums of the document needs a change. See [enum labels](docs/guides/client-contracts.md#recipe-enum-labels).
- **Behaviour change.** `foundry generate` and its `--check` refuse a `Mutate<Field>` or `Access<Name>` method that does not fit its model, for example because the field is misspelled. Until now the application refused to start. A generated table names its `Mutate` methods, so after you add one the build stops until you run `foundry generate`, and such a method can no longer use the table variable of its own model: the compiler reports an initialization cycle. See [mutators](docs/guides/model-mutators.md#declaration-validation).
- **Behaviour change.** After a rotation, `ReadFile` of the [log file controls](docs/guides/logging.md#authorized-log-file-controls) still accepts the ID that the active file had, and reads the archive that this file became. It answered `fault.Conflict`, so a page that followed the log lost the last records of the old file. `RotateFile`, `ClearFile` and `DeleteArchive` still refuse the old ID.
- **Behaviour change.** The phone number library has newer number data, so numbers of a few countries are accepted or refused differently.
- **Input rejection.** `foundry models check` reports an insert whose source shows that it omits a required field (`[insert-incomplete]`), because it fails each time it runs, and a row of a batch that omits one, because each insert with it fails. It reads `orm.Insert`, `InsertMany`, `InsertEach`, `CreateEach`, `Upsert` and `UpsertMany` with lists that are written at the call or built in local variables. It does not judge a list that comes from elsewhere, a model with hooks, observers or a second table declaration, or a lookup write such as `FirstOrCreate`. The last line of the command says how many inserts it compared. See [create and update](docs/guides/model-writes.md#recipe-write-models).

Additions:

- `"account": "separate"` gives a custom executable role of a feature instance a system account of its own. It is meant for a program of somebody else that accepts connections from outside, such as a media server. All roles of an instance ran under one account, so control over such a program also reached `app.env`, the database password, the storage keys and the uploads of the application. With its own account the program reads its configuration and copies of the secrets that it declares, and writes only to its own state directory. The release plan names a new account under `created_accounts`. A role that already runs can move to its own account when its state is `disposable`; it then starts without its earlier files. A role with a Unix socket or a shared directory cannot have one. See [a program under its own account](docs/guides/host-capabilities-declarations.md#a-program-under-its-own-account).
- `contract.Schema.LabeledEnums` returns the definitions of the labelled enums in a schema, for an application that builds its own document from schemas.

Smaller programs. The results are the same.

- The program of the starter application has 101 MB instead of 131, and 28 MB instead of 35 when it is compressed. Go's linker leaves out the methods that nothing calls, but only when no code looks up a method by a name that it computes. The framework did that for the mutators of each table, for encrypted columns and in the template of the maintenance page. Go's `text/template` and `html/template` do it too, so an application that uses one of them, also through `email.NewTemplate`, keeps the old size. See [mail with and without templates](docs/guides/email.md#typed-messages-and-templates).

Corrections:

- A process that was killed during an upload left the unfinished file in the staging directory of a local disk, where it counted against the staging limits until the application called `Prune`. The store removes such files at its start, and before it refuses a write for lack of staging room. A file that a writer in any process still holds is never touched. See [the local store](docs/guides/storage.md#local-managed-store).
- The context of a WebSocket operation ends before its answer goes out. A fast client could have the answer while a handler that kept the context could still use it.

Library updates: aws-sdk-go-v2 1.51.1 with `config` 1.34.2, `credentials` 1.22.2 and `service/s3` 1.119.2, smithy-go 1.31.2, go-redis 9.24.1, websocket 1.8.17, gav1d and vpx 0.4.1, phonenumbers 2.1.2, goldmark 1.8.8, `golang.org/x/crypto` 0.62.0, `x/image` 0.49.0, `x/net` 0.65.0 and `x/text` 0.45.0.

## v1.7.0 — 2026-12-27

Failures say what is wrong and where, an application gets through short outages of its database, Redis and network, and many things that every application wrote itself are part of the framework. One migration changes the indexes of the outbox. There is no new required setting.

What needs a look before the upgrade:

- **Security fix.** Deploy tools: a frontend package could change the Go program that runs on the server. The release build ran the `client` and `web` builds in the same folder and container as the Go build. A malicious or broken npm package could add a line to `cmd/artisan/main.go`, or change the shared Go cache, and the released program contained it although Git stayed clean. The frontends now build in a [container of their own](docs/guides/deployment.md#invocation), and the Go build takes only their output: `public/`, the private source maps of this version and new files below `client/` and `web/`. A frontend build is refused with `frontend_changed_sources` and the name of the file when it writes outside `client/`, `web/`, `public/` and `storage/`, or when it changes a committed file in `client/` or `web/` that the program embeds. In the second case, remove the output of the build from Git (`git rm --cached`) and let Git ignore it. Files below `public/` are always those of the build, also when the program embeds them. The build command of a [release artifact](docs/guides/host-capabilities-service-files.md) no longer finds the npm packages of `client/` and `web/`. The first release build compiles everything once.
- **Security fix.** Deploy tools: somebody who controlled an application could run code outside the sandbox of its service, because a helper of the tools loaded Python files from the home directory of the application's account. The helper starts in isolated mode now. After `ACTION=tools-apply`, look once for a folder `.local` in `/var/lib/foundry/apps/<name>/` on each server. Foundry creates none, so find out who did.
- **Security fix.** Deploy tools: the application could use the bucket or the access key of the backup repository for a disk of its own, so a compromised application could delete the backups of all applications on its server. Bootstrap, `ACTION=config` and `ACTION=backup-keys-rotate` refuse to add this now. A server that already works this way keeps working. Run `sudo foundry-host-report --pretty` after `ACTION=tools-apply`; when `problems` names `backup_key_shared` or `backup_bucket_shared`, follow [separate storage for backups](docs/guides/deployment-storage.md#separate-storage-for-backups).
- **Security fix.** Application code: when your application was copied from the Starter before the Starter moved to v1.3.2 (22 December 2026), add `http.CredentialRequests()` to every `POST` route that accepts a password, such as those that create an account, change a password or reset one: `http.ConfigureRoute(route, http.Use(http.CredentialRequests()))`. Without it, such a route can accept a password over plain HTTP. See [password login](docs/guides/authentication.md#recipe-password-login).
- **Security fix.** Application code: in an application that was copied before the same date, the filters that a table remembers in the browser stayed when a session ended while no tab of the portal was open. The next account that signed in on that browser could see them. Take `TableMemory` and `createTableMemory` of `web/shared/datatable/table-source.ts`, and the lines of `web/portals/admin/src/App.tsx` that call `claim` and `forget`, from the current Starter.
- **Upgrade step.** Run `foundry generate`, export the contracts again (`contracts:export`) and build the client. The generated settings, the field selectors of `//foundry:query` structs, the TypeScript client and the OpenAPI document change, so their checks report a difference until then. Requests and answers keep their format: the export route of a table accepts one more optional field, `time_zone`, and a 413 for one part of a form can carry an issue. From this release on, `foundry upgrade` does these steps; to use it now, see [upgrade the framework](docs/guides/team-adoption.md#recipe-upgrade-framework).
- **Upgrade step.** The outbox gets the migration `000004_index_failed_messages`, and the ordinary migration command runs it. It drops one index and builds a small one in one transaction, so a failure leaves nothing behind and the next run starts again. Once it has run, a rollback to the release before is refused, as after every new migration. Whatever publishes or enqueues waits while the table is read once, about 0.1 seconds with 300,000 rows; for a very large table, the [outbox guide](docs/guides/outbox.md#explicit-framework-migrations) builds the index beforehand. When another transaction has used the table and is still open, they wait for it too; after 10 seconds the migration fails and they go on. An SQL statement of your own that filters `foundry_outbox` by `kind` loses the index `foundry_outbox_order` and needs one of its own.
- **Upgrade step.** The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy. The plan names a new step, `port_reservation`, that restarts neither PostgreSQL nor Redis. Then run `ACTION=prepare make bootstrap` once for each standard instance: visitors see a small page during a restart, and no longer the "502 Bad Gateway" of nginx, only after that.
- **Behaviour change.** Generated client: only a 401 of the refresh route ends a session. Every other failed renewal of the access token, such as no network, a 502 during a restart, the maintenance mode or a rate limit, signed the person out in every tab. Now the call that needed the token rejects with that error (it resolved to `null`), and the next call asks the server again. An operation of a route without authentication is still sent, without a token. `restoreSession()` rejects too while the server gives no answer: show another try then, not the sign-in page. Tabs that were open before the deployment keep the old client until they are reloaded.
- **Behaviour change.** `APIError.retryAfterSeconds` has waits of up to 86,400 seconds; it was `undefined` above 300. Look at code that uses it as the delay of a timer.
- **Behaviour change.** Every generated client reserves four more type names, also without WebSocket channels: `RealtimeShare`, `RealtimeShareOptions`, `RealtimeFollower` and `RealtimeLiveHandle`. A schema with exactly one of these names gets a longer TypeScript name. An application whose channels keep history answers each resume with `resync` once after the upgrade; clients made with `followRealtime` load again by themselves.
- **Behaviour change.** The OpenAPI document gets keywords such as `maximum`, `maxLength` and `minItems` where a request has plain validation rules. They also stand beside a `$ref` that stood alone, and for a list or a map as `items` or `additionalProperties` with a schema. A test or a program that compares or decodes the document needs a look. In a project made from the Starter, that is `internal/attention/attention_contract_test.go`: declare `AdditionalProperties` as `any` and compare it with `false`. The server accepts and refuses the same requests.
- **Behaviour change.** A request that fails because the database cannot be reached answers 503 `unavailable` instead of 500 when the failed operation wrote nothing: it got no connection, its transaction was rolled back or never began, or the request is a GET or HEAD. A write outside a transaction that loses its connection keeps 500, because PostgreSQL may have run it. Only the failed operation counts, and a client may repeat a request after a 503. So a handler that committed something before returns an answer of its own, such as `http.InternalError.WithCause(err)`. Look also at monitors and client code that test for exactly 500, and at pages that explain each 503 of a route in words of their own, such as "not configured on this server".
- **Behaviour change.** `Outcome()` of a `*database.Error` is `NoCommit` and no longer `Unspecified` when an operation got no connection or its transaction never began, for example because the pool was full. Code that compares with `Unspecified` for this case must change.
- **Behaviour change.** A process that starts while Redis is away waits up to 15 seconds for it, as it already does for the database. It failed at once. That includes commands that need Redis. Set `startup_timeout = "0s"` on the Redis connection to fail at the first attempt.
- **Behaviour change.** The connection limits per client address of the realtime hub (`max_connections_per_ip`) and of plain sockets (`MaxConnectionsPerIP`) count IPv6 clients per /64 network, as rate limits and the login lockout already do. A subscriber usually controls all addresses of such a network and got a fresh allowance with each one. Everybody in one IPv6 network, such as an office, now shares the number, so raise a small limit.
- **Behaviour change.** Work under `Leases.With` ends when the last confirmed lease ends, not at the first failed renewal. Code that adds a grace time of its own after `With` has returned must drop or shorten it, because another process can hold the lease by then.
- **Behaviour change.** The log has new and changed records. An alarm that counts ERROR records can see `scheduler leadership lost` and `scheduler coordination failed` for the first time: they mean that no schedule runs in that process. Two WARN records can appear at each start. A scheduler process names the features with rows that only grow while `features.maintenance.enabled` is off. When it is `true`, the scheduler deletes old rows: read notifications after 90 days, published outbox rows and archived failed jobs after 30 days, unless you set another `retention`. Read the [housekeeping schedule](docs/guides/production-operations.md#housekeeping-schedule) before you turn it on, declare `application.PruneSessions(guard)` or `application.PruneTokens(guard)` for each guard, and switch off the single tasks that the application does itself. A worker says when it does not consume the default queue of its connection although a job or an event outbox sends work there: add the queue, or ignore the record when another worker consumes it. The texts of many start errors change, while codes, `errors.Is` and exit statuses stay the same; the Starter and projects made from it compare one in `TestRealtimeNamedRedisConnection`. The console commands of the framework write their times in the application's time zone, no longer in the zone of the machine. Backend issues of the developer pages get better names, so an open issue continues under a new name once.
- **Behaviour change.** `features.observability.error_log.dont_report_faults` matches more failures, because a diagnostic records more fault codes: those of an application's own `fault.New` and `fault.Wrap`, and a fault behind a driver error, such as `invalid` for a stored JSON value that does not fit its Go type. If you list a code there, check that no failure that you want to see has it.
- **Behaviour change.** `attachments.Manager.ReconcilePending(ctx, limit)` no longer lists uploads that only wait for their grace period, and one call can return more than `limit` results, about four times as many at most, because it also names each upload that it could not settle. A job that repeats until `len(results) < limit` still works; one that tests `== limit` must change.
- **Behaviour change.** `foundry routes check` and `foundry models check` do not prove any more that the project compiles. They fail on every syntax and type error, but a mistake that only the compiler finds, such as a function without a body, passes them now. When a script uses one of them as its only build step, add `go build ./...`. The gates of the Starter need no change.
- **Behaviour change.** `dbassert.RepeatedStatements(t, nil)` writes the application's log to the output of the test, redacted and from the info level up; it threw the log away, so a test that met a 500 showed nothing about the cause. Go shows it for a failing test, with `go test -v`, and for a benchmark. Pass `slog.DiscardHandler` for a test that wants no log.
- **Behaviour change.** Deploy tools: the HTTP role gets the soft Go memory limit `GOMEMLIMIT`, an eighth of the server's memory and at least 384 MiB. It refuses no request. An application that always holds more sets its own limit with `debug.SetMemoryLimit`. A new server with less than about 4.1 GiB of memory gets 105 PostgreSQL connections instead of 40 to 104; an existing one keeps its number until `ACTION=capacity make deploy`, which restarts PostgreSQL and is refused while a feature instance is on the server.
- **Input rejection.** The built-in rules on text refuse a NUL character (`\u0000` in JSON), on the server and in the generated client. PostgreSQL cannot store it, so the request ended as a 500 with an error record, also on public routes. The password rules still accept it, because a password is hashed. `NonBlank`, `NonEmpty`, `Required` and the locales that `translations.Options.Require` demands refuse a text that shows nothing, such as a zero-width space. One visible character is enough: emoji and Persian or Hindi words with joiners pass as before.
- **Input rejection.** `validation.Email` refuses an address with an invisible character that was pasted with it: its owner could not sign in with the address that the page showed. Everything else is accepted as before. The mailers accept less, for example no letters outside ASCII; the [validation guide](docs/guides/validation.md) has a rule for a field whose address receives mail.
- **Input rejection.** The declaration of an event topic refuses a payload type with a credential, such as `secret.String` or `password.Plaintext`, in a field that JSON writes, and an application with such a topic does not start. `encrypted.NewJSON` refuses such a value too. Both wrote the text `[REDACTED]` in its place and returned no error, so the credential was lost. Publish an ID and load the credential in the listener; for `encrypted.NewJSON` use a `string` field, because the whole value is encrypted.
- **Input rejection.** `foundry models check` reports a query builder call whose result is dropped (`[query-discarded]`). `q.Where(...)` returns a new query and leaves `q` as it is, so `if name != "" { q.Where(orm.Eq(Users.Name, name)) }` compiled and read the rows without the filter. Look at what the query is missing before you assign the result: a filter that starts to work changes which rows the code reads or writes. Test files are checked too.
- **Input rejection.** `foundry docs check` refuses a link in `AGENTS.md` or `.claude/skills` to the framework's documentation on GitHub that names another version or commit than the selected one. It called the documents valid while their link still led to the rules of an older release. Write the selected version in the link; `foundry upgrade` does it. A link to a branch, such as `main`, stays accepted.
- **Input rejection.** An uploaded JPEG with more than 100 scans and an XLSX import with more than 64 nested elements are refused. Encoders write about ten scans and spreadsheets nest about ten elements. Before, a JPEG of 44 KB kept the image engine busy for 4.9 seconds, and an XLSX of 68 KB took 2.2 GB of memory before it was refused as malformed.

Additions. For the browser:

- The generated TypeScript client reports the progress of an upload: pass `onUploadProgress: ({ sent, total }) => …` in the options of a call with a multipart body, a `Blob` or raw bytes. `fetch` does not say how much it has sent, so `fetchTransport` sends this one request with `XMLHttpRequest`. The answer, its limits, the errors, `signal`, the credentials and the renewal of an access token stay the same. See [upload progress](docs/guides/client-contracts.md#recipe-upload-progress).
- Every entry of the client has `isOperationError(operation, error)`. Only an entry with detailed errors or a strict error policy had it, and `error instanceof APIError` leaves the answer as `any`, so a misspelled member or a code that the operation never returns compiled. `Operations["pagesCreate"]["error"]` is the type of these errors in every entry. See [client narrowing](docs/guides/http-application-errors.md#recipe-client-narrowing).
- `openRealtimeSocket(url, ticket, signal)` opens the browser WebSocket for `createRealtime`; every project kept a copy of about 60 lines from the guide. `shareRealtime` owns one connection for all channels of a page that have neither history nor presence members: a component calls `live.follow({ channel, attach, onSubscribed, onDenied })` and gets the function that stops it. It opens with the first follower, closes five seconds after the last one, reconnects after a random, growing wait, and calls `onSubscribed` again, where the page reads its state. See [a shared connection for hints](docs/guides/client-contracts.md#recipe-realtime-share).
- `cursorQuery("ordersList", page.links.next)` turns the link of a cursor page into query fields of its operation, to spread over the filters of the page. See [cursor pagination](docs/guides/http-cursor-pagination.md).
- `matchLocale(tag)` returns the supported locale that the server selects for a tag of the browser, or `undefined`. See [localized clients](docs/guides/client-contracts.md#recipe-localized-client).
- An editor shows a doc comment on each method of the generated `API`: the HTTP method, the path, who may call it and the error codes that the application declares for it. A minified build does not contain it.

For HTTP, validation and tables:

- `http.RejectBody(ctx, field, spec, rejection)` refuses a value after validation, for example an email address that a unique constraint finds taken. It answers 422 with one issue at the path of the field, such as `/body/email`, so that a form shows it beside the input. The message of `validation.RejectWith` is in the language of the request. See [a refusal after validation](docs/guides/validation.md#recipe-reject-body-field).
- `foundry generate` writes `<Name>ValidationFields()` for a `//foundry:query` struct, as it does for request bodies, so rules for query and header values no longer repeat their names by hand.
- `datatable.Restrict(spec, read, export...)` declares a table together with the [capabilities](docs/guides/access-scopes.md#recipe-capabilities) that it needs, and its `Routes` method registers the routes with the rules that follow from them. An application wrote that check twice, and a capability that was forgotten in `Spec.Authorize` was missing wherever the table is used without its routes. A table with `Exports` and no export capability does not build. See [tables behind capabilities](docs/guides/datatable.md#recipe-restricted-table). `datatable.RoutesConfig.Authority` may be left out when the authority is the guard itself.
- The export of a table takes the time zone of the viewer, `time_zone` in `datatable.ExportRequest` and in the download link. The page shows date-times in the zone of the browser, but the XLSX file always used the time zone of the application (`time_zone`, UTC by default), so 1 December 00:30 in Kuala Lumpur was exported as 30 November 16:30. Without the field the file uses `Config.TimeZone` as before. See [datatables](docs/guides/datatable.md).
- `Collection.Accepts(ctx, manager, file)` of the attachments checks a file against the policy of a collection without storing it, as the generated slots could already. See [attachments](docs/guides/attachments.md).
- The OpenAPI document states the plain bounds of the validation rules as standard keywords, so Swagger UI and other generators see that a page size ends at 100. See [validation bounds in OpenAPI](docs/guides/client-contracts.md#recipe-openapi-bounds).
- `EventSink.Draining()` tells the producer of an event stream that the server starts to stop. A stream that stayed open held every restart until `ShutdownTimeout`. Select on the channel and return `nil`; the stream then ends normally. See [event streams](docs/guides/http-streams.md#server-sent-events).

For the database:

- [`rows.CountEach` and `rows.CountWhere`](docs/guides/query-recipes.md#recipe-several-counts) read several counts of one table with one statement. A page with nine numbers needed nine calls of `orm.Count`, whose results could contradict each other.
- [`Conflict.DoUpdateAssigned`](docs/guides/model-upserts.md#update-every-assigned-column) updates a conflicting row with every column that the insert assigns. `DoUpdate` needs each column a second time, and a column that was added only to the insert kept its old value on every later save.
- `orm.FindManyFrom(ctx, db, query, key, ids)` is `orm.FindMany` within a query: with deleted models, a filter or relations to load. See [model retrieval](docs/guides/model-retrieval.md#loading-by-key-and-bounded-reads).
- `orm.ContainsElement(column, element)` asks whether a JSON list in a column holds one element, for example `orm.ContainsElement(Admins.Permissions, PermissionManage)`. See [JSON models](docs/guides/json-models.md#whole-documents-and-containment).
- `value.ToOptional` and `value.ToNullable` convert between `value.Nullable` and `value.Optional`. See [typed values](docs/guides/typed-values.md#omission-zero-and-null).
- `services.database.slow_query_threshold` logs slow statements of every connection that has no threshold of its own, so one setting is enough for an application. The record of a slow statement now has `call_site`, the file and line of the application that started it. See [production diagnostics](docs/guides/production-diagnostics.md).
- The record of a failed statement names what PostgreSQL reported, such as `database_sqlstate` `42703` and `database_condition` `undefined_column`. It said only `query_failed`, also in the output of a test.

For files:

- `features.maintenance.attachments` runs the attachment sweep. It removes the files of uploads that were never published, of replaced or deleted attachments whose `cleanup_grace` has passed, and of those whose cleanup after the commit failed. Until now an application had to write a job, a schedule and their registration for that, or declare `application.PruneService` with `application.AttachmentKey`, which no guide showed; one that did neither kept these files forever. It is off until its own `interval` is set: enable `features.maintenance`, set `features.maintenance.attachments.interval`, for example to `"5m"`, and delete the job or the declaration. See the [housekeeping schedule](docs/guides/production-operations.md#housekeeping-schedule).
- `DiscardOnRollback(ctx, prepared, err)` on both slot handles, and `DiscardOnRollback(ctx, manager, prepared, err)` on a collection, ends a write that publishes a prepared upload. When a create failed after `PrepareFile`, for example because a name was taken, the uploaded file stayed on the disk until a sweep removed it. The call discards it when the error of the transaction shows that nothing was committed, keeps it after an unknown commit, and returns the error of the transaction. See [publication and recovery](docs/guides/attachments.md#recipe-publish-files).
- `storage.Disk.SaveFile` and `attachments.Collection.SaveFile` write a stored file to a local path, for a program such as ffmpeg. The file appears under its name only after its length and its stored checksum were verified, and a failed call leaves the earlier file as it was. A range, and an object whose metadata has no checksum, are checked for their length only; an attachment is always checked in full. See [storage](docs/guides/storage.md#save-an-object-into-a-local-file). `attachments.MaxReconcileBatch` names the largest `limit` of `ReconcilePending`.

For processes, logs and Redis:

- The scheduler logs its own trouble. A process that lost its leadership, or never got it because the lease backend refused, ran no schedule and logged nothing. It logs `scheduler leadership lost` or `scheduler coordination failed` with a redacted diagnostic, and `scheduler leadership restored` when it leads again. A run that a deploy, a stop or a lost leadership cancels is logged as `schedule invocation cancelled`; `catch_up=false` means that nothing runs that occurrence again. See [runtime and ownership](docs/guides/scheduler.md#runtime-and-ownership).
- A process warns at start when its worker does not consume the default queue of its connection although a job or an event outbox sends work there. The scheduler warns when `features.maintenance.enabled` is off while an enabled feature has a table that only grows, such as sessions, tokens or published outbox rows; a deployment without a scheduler process gets no warning, and nothing removes the rows there.
- `redis.Config.StartupTimeout` (`services.redis.connections.<name>.startup_timeout`, 15 seconds by default) is how long a start waits for Redis. Five starts that fail at once use up the restart limit of a deployed service in about 20 seconds, and then it stayed down after Redis was back. See [when Redis is away or restarts](docs/guides/redis.md#when-redis-is-away-or-restarts).
- The realtime hub says which connection limit refused a client: a log record with the setting and its value at most once a minute, counts in `websocket.Snapshot`, and the metric `foundry_realtime_refused_total{limit}`. The browser sees only a failed connection.
- A plain WebSocket tells the application why it ended: the error of `Read`, `Send`, `CloseWith` and `ExpireAfter` contains a `*plain.ClosedError` whose `Cause` is, for example, `plain.PeerClosed`, `plain.PongTimeout` or `plain.ServerStopping`. `plain.Limits.SendBackpressure` lets `Send` wait instead of returning `fault.Overloaded` while the queue is full, so an application needs no lock and no retry loop around it. `Send` still returns `fault.Overloaded` when `MaxTotalQueuedBytes`, which all connections of the endpoint share, is used up. `MaxQueuedBytes` must hold at least `InboundQueue` + 2 messages of `MaxMessageBytes`. See [plain WebSocket endpoints](docs/guides/websocket-plain.md).
- `logging.OpenFileReader(path)` reads the log file of another process and its archives, for example the worker's file on an operator page of the HTTP process. See [the log files of another process](docs/guides/logging.md#recipe-other-process-logs).
- The record `HTTP request completed` has the `error_code` of the framework's error response, such as `validation_failed`, and `reason` when a credential route did not arrive over HTTPS or a trusted proxy sent an unusable header. `http.server.access_log_actor` (off by default) adds the account that the request acted as; the log then holds personal data. See [access logging](docs/guides/application-bootstrap.md#access-logging-and-completion-hooks).
- `http.failure_text.enabled` covers the failed job attempts of a worker and failed scheduled runs too. It is still refused in every environment except `development` and `testing`.
- `application.CatalogDeclarations` returns the `FeatureDeclarations` for translations in more than one tree; projects made from the Starter have a copy of it. See [several trees](docs/guides/localization.md#recipe-catalog-trees). `Settings.RealtimeConnection()` returns the settings of the connection that realtime uses.

For development and tests:

- `foundry upgrade <version>` moves an application to a release and does the work that follows from it: `go.mod`, `go mod tidy`, generated code, `models check`, `routes check`, the client contracts and the build of the client, the guide links and the rendered documents. These were about twelve commands in a fixed order. It stops at the first failure, and the same command goes on after the correction. It never commits. At the end it prints what needs a look from the changelog of every release in between, and whether the deploy tools changed. See [upgrade the framework](docs/guides/team-adoption.md#recipe-upgrade-framework).
- `testkit/schedule` runs schedules in a test at times the test chooses, through the production scheduler, without an application and without Redis. See [test a schedule at a chosen time](docs/guides/scheduler.md#recipe-test-schedule).
- `testkit/jobs.AwaitState` waits until a job that a running worker handles reaches a state, and names the state, the attempts and the reasons when it does not. `testkit.Eventually` waits for anything else and fails with the last error of its check. See [wait for background work](docs/guides/isolated-http-tests.md#recipe-wait).
- `testkit.HelperProcess` prepares a second process of the test program that runs one top-level test, for a console command, a signal or a crash.

Of the deploy tools:

- A feature instance can [replace its backup keys and age recipients](docs/guides/deployment-credentials.md#credential-replacement) with `ACTION=backup-keys-rotate` and `ACTION=backup-recipients-rotate`. Both were refused there, so a server with only feature instances could not replace a backup key that had leaked.
- `ACTION=report` has `host.database_connections`: the connections that PostgreSQL accepts, and those that the roles of all instances can open with the default pool. The review of `make bootstrap` warns when they can open more. Two instances on a server with 2 GiB could ask for 102 where PostgreSQL accepted 48.

Faster. The results are the same.

- `foundry routes check` and `foundry models check` do not compile the project any more. For the starter application, a check after an edit of a model and `go build ./...` takes 0.8 seconds instead of 8.4 and writes nothing to the Go build cache instead of 515 MB. With an empty cache it takes 22 seconds instead of 38. (Four processors.) See [the application gate](docs/guides/flat-routes.md#application-gate).
- A page that uses the generated client loads less. A bundler leaves out the texts of the contract that a browser never reads, unless the application uses `manifestJSON` or `contractMetadata()`. The first load of the starter application's user portal is 133.3 kB instead of 136.6 (brotli), that of the administrator portal 167.6 instead of 170.5. A contract with many translated messages shrinks more, in one application from 59.6 kB to 43.2.
- A large upload is no longer copied before it is stored. `PrepareFile`, `ReplaceFile` and `AddFile` of a policy above 64 MiB copied the file of the request and hashed it a second time. Storing 500 MiB on a local disk writes 500 MiB instead of 1,000 and took 0.76 seconds instead of 1.27 (Apple M4 Max with other work running, the median of nine runs).
- An empty poll of the outbox publisher sends two statements in its transaction instead of six, and `outbox failed` and `outbox requeue` use an index instead of reading the whole table. With a million messages, 10,000 of them failed, PostgreSQL reads 52 pages for a list of 50 instead of 18,290, and the indexes of the table take 88 MB instead of 161.
- A telemetry flush counts the stored metric rows only when it adds a new one, and the stored issues likewise. The count read the whole table while other processes waited for the same lock.
- An application that uses `database/orm` or `typescript` no longer compiles and links the code generator and Go's type checker, unless one of its plugins uses `plugin/assets` or `plugin/scaffold`. These are 30 packages less to compile for the starter application.

Corrections of the generated client:

- A page of a cursor list after the first one could not be opened: the client refused the request before it was sent (`missing_url_codec`), unless the application had registered a codec for the type of the cursor.
- An operation whose route declares no authentication also works in a browser that refuses its storage to the page. It was refused before it was sent (`Session coordination is unavailable`).
- `followRealtime` waits as long as a refused ticket or load asks for (`Retry-After`), up to a minute, because maintenance can announce hours and end sooner. It tried again after a quarter of a second at first, and each early attempt spent another call of the same rate limit. `createRealtime` closes a transport that negotiated another subprotocol itself.

Corrections of outages, clocks and stops:

- One failed renewal of a lease ended the work under it. When Redis was away for a second in that moment, the scheduler cancelled every running schedule, and `Leases.With`, a job with `jobs.WithoutOverlapping` and a cache fill were cancelled too, although the lease was still valid for almost twenty of its thirty seconds. A renewal is tried again while the last confirmed time lasts. The answer that another owner holds the lease still ends the work at once. See [validity and failure](docs/guides/leases.md#validity-and-failure). `lease.Manager.Close` reports a failed release only while that lease can still exist, and waits for a job that still holds an overlap lease.
- When the clock of a server was ahead and was corrected back, no schedule ran until the wrong time was reached. The scheduler follows a correction of a minute or more and logs `scheduler clock moved back` with the span of time that it leaves out, because the occurrences in it ran early. A schedule with catch-up goes by its stored position, the last occurrence that ran or was skipped, and `schedule cursor is ahead of the clock` names one that waits for it. When no position was stored, for example with the memory backend, it goes by what this process ran and leaves out the time from before this process led. See [missed occurrences](docs/guides/scheduler.md#missed-occurrences-and-capacity).
- An occurrence with catch-up and `WithoutOverlap` that came due while the lease backend was away for a moment was recorded as failed and never repeated. It waits for its lease, for about `OverlapTTL`, or `Timeout` when that is shorter.
- After a database outage the outbox publisher waited up to five minutes before it looked again. It waits at most 5 seconds, or `RetryDelay`, `PollInterval` or `MaxPollInterval` when one of them is longer.
- After a restart of Redis, each idle TLS connection of a process lost one command: a 503 at a sign-in, a lost lease, a job that was not fetched. The client replaces such a connection before it sends a command there.
- A release that adds, removes or changes a realtime channel starts at once after a clean stop of the previous one. It waited up to 60 seconds for the stored channel policy to expire, and with `Realtime.Shared` the whole site answered 502 meanwhile. After a release that was killed with open connections, the wait lasts until their leases end. A channel with history, and another server that still runs the old release, keep the wait. See the [release guide](docs/guides/deployment-releases.md).
- A response that `ShutdownTimeout` cuts always reaches the client as a broken one. In 9 of 750 tries a cut stream had looked complete.
- `http.statement_detector` no longer stops a worker or scheduler without HTTP that reads the same configuration file.
- An artisan command that Ctrl-C or SIGTERM ends no longer prints `context canceled` twice, as if it had failed. The exit code stays 130. `./artisan dev 2>&1 | head` ended `dev` at its next line but left the Vite servers running on their ports; the first line that finds no reader now stops them too.

Corrections of failure texts. None of these messages holds a credential or the text of a server. The only values of settings in them are the address of a listener and the selected name of a connection, store or disk:

- A mistake in the configuration is reported with its place. `adress` below `[http.server]` prints `unknown configuration field http.server.adress in configuration; did you mean http.server.address?`; it printed only `invalid TOML configuration in configuration`. A syntax error names the line and column, a wrong value the full name of its setting and what it accepts. A setting that selects a connection, store or disk without an entry names both: `services.coordination.redis selects "delivry", which is not in services.redis.connections`.
- A PostgreSQL or Redis connection that fails at start names its setting and the cause, such as `services.database.connections.primary.primary: the server refused the login (SQLSTATE 28P01); check user and password`. A stopped server, a wrong password and an unknown host all printed `database start primary: unavailable`. A failed Redis command names its cause too: not reachable, no free memory, read-only, a missing permission and others; the Redis driver no longer prints each failed connection beside the log.
- A refused endpoint or raw route names its method, path and ID; a duplicate ID and an ambiguous pattern name only the ID, as before. An HTTP listener that cannot start names its address, the setting and the reason, such as an address that is already in use.
- `cli.Report` prints the issues of rejected input below `validation failed`, one line for each, such as `/password: foundry.min_length - password must contain at least 12 characters.`
- `foundry generate` lists the type errors of a package together, up to 20, and tells why it cannot use an imported package and which function signature a `codec=` or `mutate=` needs. `foundry routes check` and `foundry models check` print all type errors of a package, not ten. The files that `foundry make` writes pass the comment rule of an application. The only prose comments left are those of a model's slot fields, which generation copies to the handles.
- The commands of the deploy tools name the missing or unknown field of a JSON declaration and the line and column of a syntax error, also in `config/deploy.toml`. A command that cannot reach the server says so, and that this request was not sent; it said that the outcome of the mutation is unknown.
- Backend issues of the developer pages were named after the outermost error type, such as `*fmt.wrapError`, so different failures of one route were one issue. The name is now the first type that is more than a wrapper, with the database code or the fault code: `*database.Error unique_violation`. Diagnostics no longer lose what is behind a driver error.
- A JSON column whose stored document does not fit its Go type failed with "invalid typed JSON value or schema". The error of a read of models names the column, such as `column users.settings`. For a missing or undeclared member or a wrong kind, every read names the place: `$.theme: expected a string`. An insert without a required column names the table too. An empty `orm.Or()` or `orm.And()` says that it needs a predicate and what to use for a dynamic list.

Other corrections:

- `http.TranslateErrors` also covers an error of the function that opens a download, an inline file or a stream; a missing record there was a 500.
- A file above `Multipart.FileBytes`, or a text or JSON part above `FieldBytes`, answers 413 with an issue that names its field, such as `/body/avatar`, while the whole request fits into `Multipart.Bytes` and the body limit. Keep both well above `FileBytes` when the form should name the file. See [resource limits](docs/guides/http-uploads.md#resource-limits).
- Locale matching uses the script that a region implies. With `zh-Hans` and `zh-Hant` supported, a browser with `zh-CN` or `zh-TW` got the default language, and with `zh` and `zh-Hant` a visitor from Taiwan got Simplified Chinese. Every tag that found a supported locale before still finds one.
- `temporal.Service.StartOfDay` failed for every instant of a day whose clock skips midnight, as in Cairo and Santiago when summer time starts. It returns the first instant of that day. On a day where midnight occurs twice it returns the earlier one.
- A connection that broke during a statement without arguments, at `BEGIN` or during a migration was reported as `query_failed`. It is `database.Unavailable`. When it broke while a migration was committed, the message says that the migration was applied completely or not at all, and to run `migrate up` again.
- An HTTP download of a stored file whose bytes no longer match its checksum could arrive as complete, with status 200: always from a local disk, and from S3 when all bytes had left before the comparison. The checksum is now compared before the last bytes are handed over, so the download of a damaged file breaks off.
- Attachment cleanup could stop for good: `ReconcilePending` always took the oldest uploads first, so as soon as `limit` of them could not be cleaned, nothing behind them was removed. It goes on behind such uploads and still reports each failure. Two sweeps at the same time no longer report an upload that the other one has settled as a failure.
- A process that was killed during an upload or the export of a table left its temporary files on the volume forever, up to 500 MiB for each large video. Only the files of an upload pool were removed at the next start. The next start now removes all files of processes that no longer exist. Upload directories that an earlier release left are removed by the first start that finds them unchanged for 24 hours.
- An application that registered `webhook/outbound.Module` did not start (`invalid resource cleanup`). It starts now.
- The worker logs `held by maintenance` once for each pause. While it drained it could repeat the record.

Corrections of the deploy tools:

- A deploy of a feature instance with a migration closed the site first and took the recovery point then, so the site stayed closed for the whole backup, and until somebody ran `ACTION=reconcile` when the backup storage did not answer. The recovery point comes first now, while every role runs. When it fails, the deploy ends with `failed` and the site stays open. No role can start by itself while the deploy of a feature instance runs, so a role that ends meanwhile, or that waits for its automatic restart when the recovery point begins, is started by the deploy with the new release; a deploy that fails before the stop names the role and asks for `ACTION=restart`. After the deploy the tools archive the keys and the deployment once more, so that the newest archive names the release that fits the migrated database; when only that upload fails, the deploy succeeds with the warning `key_archive_outdated`.
- A deploy or rollback of a feature instance that changes only some roles closed the site and ended with `readiness_failed` when an unchanged role failed during the last checks, because it starts no unchanged role. The instance then refused other operations until `ACTION=reconcile`. It ends with `stale_plan` now, before it stops anything; the next run sees the failed role and starts it.
- After a boot that started nothing, for example because nginx was not ready or an interrupted operation waited for `ACTION=reconcile`, a deploy of a feature instance that changes only some roles failed: with `admission_missing` each time until a plain `ACTION=restart`, or once with `readiness_failed`. It starts every role that should run now, and a role that you had stopped stays stopped. When you had stopped every role, `ACTION=down`, `ACTION=up` and `ACTION=config` with a service secret work too, and a command for one role names the step that comes first.
- When a service of the server started, stopped or restarted while a deploy command installed packages, the command failed with `package_service_changed`, and so did every following one until the server was rebooted. The command still fails once and names every service that changed; the next run goes on from the state it finds then. A running service that stopped, or one that failed, stays refused until it runs again or the server is rebooted, and a changed unit configuration until it is restored.
- The ports of PostgreSQL (55432) and Redis (56379) lie in the range from which Linux takes the port of an outgoing connection. When a connection inside the server held one of them while the service started, PostgreSQL ran without that address and Redis did not start. The tools reserve both ports in the kernel, and keep the reservations of every other program. When PostgreSQL does not listen on one of its addresses, the error is `postgres_port_unavailable` with the port and the command that corrects it; it was "restore credentials".
- While the application of a standard instance restarted, visitors got the "502 Bad Gateway" page of nginx until they loaded the page again themselves. They get status 503 with `Retry-After: 5` and a small page that tries again every 5 seconds. An answer of the application passes unchanged.
- Before a migration the tools took a new backup when the last one was more than 24 hours old, also when the daily backup was about to come. The limit is the one of the report: 24 hours and 40 minutes. `ACTION=config` of a feature instance keeps the record of its key archive. After a takeover of a feature instance with public listeners, the result named only the DNS records of the listeners, or no step when the tools manage these records. It begins with the step for the site's own domain now.
- CI: each job measures the package mirrors inside GitHub's data centres and takes the fastest, and the test servers of the deploy acceptance run no login prompt, because one that started ended those of the others.

Documentation:

- The guide [names you might guess](docs/guides/names-you-might-guess.md) answers a name from Laravel or Go that does not compile, such as `whereIn`, `findOrFail`, `value.Some`, `password.Check` or `Queue::fake`.
- New recipes: [change the shape of a stored document](docs/guides/json-models.md#recipe-change-stored-json), [rows per calendar day](docs/guides/query-recipes.md#recipe-rows-per-day), [delete rows without a related row](docs/guides/model-relationship-filters.md#recipe-delete-without-related), [lock, then check related rows](docs/guides/row-locking.md#recipe-lock-then-check), [refuse a stale edit](docs/guides/row-locking.md#recipe-refuse-stale-edit), [change a part of a setting](docs/guides/settings.md#recipe-change-settings), [keep two runs of one job apart](docs/guides/jobs.md#recipe-job-overlap), [run a job after another one](docs/guides/jobs.md#recipe-follow-up-job), [mark a row when its job failed for good](docs/guides/jobs.md#recipe-job-failed-for-good) and [send webhooks from a configured application](docs/guides/webhooks.md#recipe-webhook-sending).
- For servers: [what visitors see during each deploy command](docs/guides/deployment-releases.md#what-visitors-see-during-a-command), [how to plan a move to another server](docs/guides/deployment-recovery.md#plan-a-move), [who can delete the backups](docs/guides/deployment-backups.md#who-can-delete-the-backups), and [what projects on one server can do to each other](docs/guides/deployment-host-services.md#several-projects-on-one-server).
- Corrected statements: the default settings of `password.Config` bound the memory in use, not the Go heap, which can grow to about twice that; the console exits with 130 or 124 after a signal, not 0.
- The guides now also say: a filter on related rows such as `orm.Has` is judged as of the start of its statement; two calls of `orm.UpsertMany` that write the same keys in a different order can deadlock; only statements given `tx` belong to a transaction; `WithLockout` does not cover the question for the current password; `Daily`, `Weekly` and `Monthly` do not run on a day whose midnight is skipped; a typed endpoint has a payload limit of its own beside `http.BodyLimit`.
- `make docs-check` refuses a guide with Go examples that does not name the module path, and a recipe that the Agent entry of its guide does not link.

## v1.6.0 — 2026-12-24

Database reads, JSON and several other paths are several times faster, and an environment profile can declare public listeners of services that Foundry does not manage. There is no migration and no new required setting.

What needs a look before the upgrade:

- Run `foundry generate`, export the contracts again (`contracts:export`) and build the client. One comment in the generated settings and the generated TypeScript client change, so the checks of both report a difference until then. The wire format of the routes is the same.
- The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.
- A codec of an application must not change the [type map](docs/guides/postgresql.md#custom-postgresql-types) that pgx passes to it. A `runtime.Goexit` in code that it puts there can block the connection.

Additions:

- `password.TestParameters()` returns the lowest Argon2id cost (8 KiB, one pass, one lane) for the [tests of an application](docs/guides/password-hashing.md#recipe-test-hash-cost). `password.Config.Validate` accepts it only in a binary that `go test` built; every other program refuses it, and every other cost below the policy stays refused in tests too. Set it where a test application gets its password settings: with the race detector on an Apple Silicon Mac, a hash of the lowest ordinary cost (19 MiB, two passes) takes 182 ms, and one of the test cost 0.3 ms.
- An environment profile can declare public listeners of services that Foundry does not manage, such as a TURN server, an MQTT broker or a game server, in the optional `external_listeners` object. `ACTION=report` named each such TCP port as `unexpected_public_listener`, on a server with host features also each UDP port, and `complete` was never true there. It accepts a declared socket now while its transport, address and port match and only processes of the declared systemd service hold it. It still names an undeclared socket as before, and now also a declared port on which nothing listens (`external_listener_absent`) and one that another process holds (`external_listener_owner_unverified`). `host.network.external_listeners` lists the declared listeners with their state. Foundry does not start, stop, configure or firewall such a service. Update the tools on a server before its profile declares a listener. See [public listeners of other services](docs/guides/deployment-declarations.md#public-listeners-of-other-services).

Faster. The API and the results are the same, except where a line says otherwise. The times are those of one Apple M4 Max.

- Database reads are several times faster. The framework started up to two goroutines for each value of a row and for each bound argument, so that a panic or `runtime.Goexit` in a codec of an application cannot reach the driver. It started them for the built-in codecs too, which run no code of an application. Now only code of an application runs in a goroutine of its own, and the rows of one collection share it. With a local PostgreSQL, a typed query of 100 rows takes 0.22 ms instead of 2.1, one of 1,000 rows 1.2 ms instead of 17.6, an insert of 100 models that returns them 1.0 ms instead of 3.8, and the check of a request's bearer token 0.11 ms instead of 0.18. After a [query rewriter](docs/guides/postgresql.md#custom-postgresql-types) of an application (not `pgx.NamedArgs` or `pgx.StrictNamedArgs`) has run on a connection, reads on that connection are less than twice as fast as before.
- JSON of requests, responses, cached values, jobs and events is several times faster. The framework called a hook for every value and started goroutines for JSON methods, also for its own types. Now it looks at the type first: a value without such methods needs no hook, its own types need no goroutine, and only methods of an application, such as those of a generated enum, run in one. A type that holds an interface value, and cached data with a map that has string keys, still take the hook, and each `value.List` in them a goroutine. A list of 50 models is encoded in 0.10 ms instead of 0.50 and decoded in 0.17 ms instead of 0.82. A signed-in request that answers with 20 typed rows takes 68 µs instead of 146, without its database work, and starts two goroutines instead of 108. When a method of an application ends its goroutine (`runtime.Goexit`), the failure can now name the operation instead of the method, and the methods of the remaining elements are not called any more.
- `foundry models check` and `foundry routes check` read the packages of an application only once. Each takes 0.8 seconds instead of 2.3 for the starter application, with a fifth of the memory. The same analysis serves `foundry generate`.
- The outbox publisher stores all rows of a batch that it published at the same attempt with one statement: a batch of 16 takes 0.8 ms instead of 4.1 and one of 128 takes 3.6 ms instead of 30. These rows get the same `published_at`. When a claimed row has disappeared in the meantime, the batch still fails as a whole, now with a `conflict` instead of a `not_found`.
- `Client.Do` of an outbound HTTP client starts three goroutines, whatever the size of the response, instead of six to thirty: one of 256 KiB takes 0.13 ms instead of 0.15. `Stream` and `Download` start one more for the function that reads. A borrowed transport and a request body that an application opens still run in goroutines of their own, now one for all reads.
- Downloads from a storage disk read in one or two goroutines instead of two for every 32 KiB; one of 5 MB takes about as long as before. An upload writes its temporary file in pieces of 32 KiB instead of 4 KiB, so that receiving 5 MB takes 4.6 ms instead of 7.8; a local disk still needs most of the time to sync the stored object. `Disk.ReadBytes` allocates an object of up to 64 MiB once instead of about twice its size.
- The developer pages read the stored metrics faster (`telemetry.Reader`). With 324,000 metric rows, as thirty active routes leave behind in thirty days, the overview takes 5 ms instead of 27, the traffic of 15 minutes 7 ms instead of 25 and that of thirty days 0.25 s instead of 1.17.
- The generated TypeScript client reads JSON about twice as fast, both its own contract when a page starts and the answers of the server. On the starter application's administrator portal the contract takes 5.5 ms instead of 9.5, and an answer of 100 rows 0.14 ms instead of 0.27. It still refuses the same documents.
- An application with many tables and routes starts with less memory work, because they are no longer described completely to learn one fact about them: the starter application allocates 6.4 MB instead of 8.1 and starts in 5.3 ms instead of 6.4. A table export starts one goroutine instead of one for each row, and so do inserts and updates that return their rows. `GetMany` and `ForgetMany` of a cache, WebSocket frames and WebSocket broadcasts need half as many allocations or fewer, and an audit record starts no goroutine for a column with a built-in codec instead of one or two.

Corrections:

- JSON encoding called a method that only the pointer of a type has for a value in a map, when a nil pointer had come before it in the same place, such as the second element of a list and then the second member of the map. `encoding/json` does not call it there, and the framework does not any more.
- JSON encoding and decoding of a struct that embeds an unexported struct under a name of its own failed with "marshal JSON panicked" or "unmarshal JSON panicked". It works now for a type without interface values, and for cached data also without a map that has string keys.
- `foundry routes check` did not report a stage of a route builder that is nested in another call when the package knows `http` only through a helper package. It reports it, whichever packages it is asked to check.
- CI: the container and VM acceptance jobs take Ubuntu packages from the mirror inside GitHub's data centre and fall back to Ubuntu's own servers. A slow server made single jobs up to 15 minutes longer.
- CI: the `verify` job also runs `make verify-fixtures`, so a run with every gate has twenty jobs after `changes`, as many as GitHub runs at once. While no other run is active, its longest job does not wait for another one.

## v1.5.2 — 2026-12-24

An open connection to any site on a server no longer makes a deploy fail. Corrections of the deploy tools only, on servers with host features: the Go packages, generated code and configuration keys are unchanged, and there is no migration. The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

What needs a look before the upgrade:

- **Blocked server fix.** One open connection, such as a WebSocket or a large download, could block an instance. It could belong to any site of the same nginx, also to one that Foundry does not manage. A deploy, a rollback, a plain restart, `ACTION=config` or `stop`, and in some cases a restart of one role, `down` or `up`, then failed with `network_old_workers` after the application had been stopped, and `ACTION=reconcile` refused for the same reason until the connection ended. The first change of the nginx routes on a server and after each reboot failed with `nginx_baseline_unverified`, so a first deploy failed and an instance could stay down after a reboot. None of these operations waits for an open connection any more. A service behind nginx starts on a new private port, and no route that Foundry has seen since the last boot points to it. A server that the older tools left blocked is released by `ACTION=reconcile` after `ACTION=tools-apply`. See [open connections](docs/guides/host-capabilities-public-listeners.md#open-connections).
- **Behaviour change.** A plain `ACTION=restart` starts every role on a new private port and writes the service files of the instance again, as a deploy does. It used the same ports and files again, so a change that somebody had made in such a file by hand is gone now. Like a deploy it is refused before anything stops when the instance has no room for another runtime record (`network_inventory`).
- **Behaviour change.** When somebody added a systemd override to a service of the instance, for example with `systemctl edit`, a deploy, a rollback, `ACTION=config`, a restart or stop of one role, `down` and `up` stopped roles first and were refused then (`provision_conflict`). They are refused before anything stops, with the path of the override. A plain `ACTION=restart` accepted such an override and is refused too.
- **Behaviour change.** When a program, a mounted file or a configuration file of the release changed on disk after its deploy, an operation that would start a role with it is refused before anything stops (`service_executable`, `service_bundle`, `service_config_source`). So is an operation that would keep a role with a changed program running, and a changed mounted file also refuses `down` and the restart or stop of another role. Restore the file that the refusal names, or deploy a release that contains another version of it. These commands stopped roles first and failed then, or started the changed program. A plain `ACTION=stop` checks none of this.

Corrected behaviour:

- After an upgrade of the package that contains the program of a role, a plain `ACTION=restart` stopped the instance and could not start it again (`service_executable`). It starts the installed version. Until that restart, an operation that would keep the role running, such as a restart of another role, is refused before anything stops; it stopped its own roles first and failed then. See [operations](docs/guides/host-capabilities-operations.md).
- When an application has paused or resumed itself, the tools follow with `down` or `up` before the next command. When that was refused, for example because a program had changed on disk, `status`, `logs`, `stop` and the deploy that would correct it were refused with it. They work now, the next command tries again, and `status` names the cause as `maintenance_not_followed`. After another failed operation, such as the restart of one role, the tools did not follow the application and nothing said so. While other roles run, `status` names that too, with the command that ends it.
- When such a `down` was refused or interrupted just before its first stop, no later command repeated it, and roles kept running during the pause. The next command repeats it.
- When an application had resumed itself after `ACTION=down` and the next command stopped one role, the other paused roles stayed stopped until a plain restart, also after `ACTION=up`. The next `up` or `status` starts them.
- When an application had resumed itself after `ACTION=down`, a deploy that changed the number of copies could fail after its stop (`readiness_failed`): it did not start a paused role that the release does not change.
- When a role had changed the mode of its shared directory, a deploy of another release stopped every role and failed then (`shared_directory_owner`), and `ACTION=reconcile` was refused until somebody restored the mode. The deploy discards such a directory like any other. When an administrator has changed its owner, the deploy is refused before anything stops.
- After a first deploy that failed before it installed anything, `restart`, `stop`, `down` and `up` are refused with `no_release`, as `ACTION=config` already is. A `stop` succeeded there, and every later deploy was refused with `service_enablement`. On an instance in that state the next deploy ends `stopped`, and a plain `ACTION=restart` then starts the release. An instance on which the earlier tools ran `restart` there stays blocked (`operation_cleanup_evidence`) and has to be set up again.
- `ACTION=report` and `status` name `boot_closure_missing` and `boot_closure_stale` only while a role is enabled.
- `ACTION=report` named the socket on which the time service of Ubuntu (`systemd-timesyncd`) waits for an answer as `unexpected_public_listener`, when it ran in that moment. It proves the owner of such a socket now, as it does for the DHCP client.

## v1.5.1 — 2026-12-23

A deploy of an instance with host features and a release build finish sooner, and three corrections. No migration, no new configuration key and no change of generated code. The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

Faster, with the same guarantees:

- Deploy tools: a deploy, a rollback, a restart, `ACTION=down` and `up`, a copy action and a boot of an instance with host features finish sooner, and its public side is closed for a shorter time. After the last roles started, the tools watched the whole running set for five seconds up to seven times in a row. They watch it once together with the last roles, require the same processes to be ready at every step of the opening, and watch it once more with the public side open. After a step that took longer than five seconds, such as issuing a certificate, they watch it again before the next step. A role that fails, restarts or is not ready at one of these checks is refused as before. On one Mac, with seven units in three start levels, a restart took 29 seconds instead of 63, `down` 14 instead of 35, `up` 17 instead of 43 and a change of the number of copies 20 to 25 instead of 46 to 52. An instance without host features is unchanged. See [how copies start](docs/guides/host-capabilities-copies.md).
- Deploy tools: a release build compiles as many packages at once as the Docker engine has CPUs, with one for each 2 GiB of its memory at most, instead of one at a time, and compresses the archive at gzip's normal level instead of its highest. The binaries stay the same byte for byte; an archive is about 0.4 percent larger. On a 16-core Mac the first compile of an application took 21 seconds instead of 51, and a repeated build of a small application 6 seconds instead of 9.

Corrected behaviour:

- On Linux, `Backend.Prune` of a local disk refused the current time as the cutoff with `storage_invalid`, because `time.Now()` is finer there than the framework's clock. Only a call that removes every unfinished upload up to now was affected.
- A rehearsal on a disposable container could fail at random, because PostgreSQL did not listen on `127.0.0.1` or Redis did not start: an outgoing connection held the port. The container reserves both ports in its kernel.
- A `GROUP BY`, `HAVING`, `ORDER BY` or `DISTINCT ON` list with more than 10,000 entries is refused at once. Such a statement was refused before too, but when its entries were also invalid, the error text first took gigabytes of memory.

## v1.5.0 — 2026-12-23

A deploy shows what each role answered to the start check. Only the deploy tools change: the Go packages, generated code and configuration keys are the same, and there is no migration. The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

Addition:

- The result of a deploy, a rollback and `ACTION=config` lists under `start_check` each role that was asked, with `can_start`, `unsupported` or `skipped`. For a deploy or a rollback of a feature instance the review shows it, before you confirm. A check that every role passed left no trace before. The warnings stay as they are. See [start check](docs/guides/deployment-releases.md#start-check).

## v1.4.0 — 2026-12-23

A deploy asks every role whether it can start before it stops the running release, and a failed migration is named with its reason. No migration, no new configuration key and no change of generated code. The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

What needs a look before the upgrade:

- **Blocked server fix.** On a standard instance, a deploy with a failed migration could not be settled: `ACTION=reconcile` refused as long as the migration was pending, and every other command waited for that reconcile. `ACTION=reconcile` starts the roles that ran before, with the release before, whatever the failed release left in the database, and runs no migration or seeder. Then deploy a corrected release. A server that the older tools left blocked is released the same way after `ACTION=tools-apply`. See [a failed migration or seeder](docs/guides/deployment-releases.md#a-failed-migration-or-seeder).
- **Behaviour change.** A deploy, a rollback and `ACTION=config` are refused with `role_start_refused`, and the running release keeps serving, when the `http`, `worker` or `scheduler` role cannot start. The error names the role and the reason. The tool learned this only after it had stopped the running release. An application that takes something exclusive while it is built, such as a lock file, an embedded database or a port, is refused while the running release holds it: take it when providers boot. See [the start check](docs/guides/deployment-releases.md#start-check).
- The check asks the program of the release. A release built with an earlier framework, or with its own console that does not declare its service commands with `AllowCheckStart`, is deployed without it, with the warning `start_check_unsupported`. A role that can need files of another role to start is not asked, with the warning `start_check_skipped`.
- **Behaviour change.** A deploy with a failed migration ends with the code `migration_failed` and names the migration, the statement and PostgreSQL's code, for example `Migration app/000012_orders failed at statement 2: SQLSTATE 42P07 duplicate_table`. It was `command_failed` without a cause. The message of PostgreSQL stays in the server's log, because it can contain stored values.

Additions:

- Console: `Command.AllowCheckStart()` declares a service command, and the leading flag `--check-start` (`cli.CheckStart`) asks it whether it can start: it loads its configuration, builds its application, prints one JSON line and starts nothing. `serve`, `queue:work` and `schedule:work` of the framework's console have it, and `command:list` shows it as `check_start`. See [let a deploy check a service command](docs/guides/developer-tooling-and-testing.md#let-a-deploy-check-a-service-command).
- Migrations: `migrate.RunResult.Failure`, `failure` in the JSON of `migrate up`, holds the statement, the database code and PostgreSQL's code with its name. The error text of an ordinary migration names them too. See [read a failed migration](docs/guides/migrations-and-seeding.md#read-a-failed-migration) for the common codes and what to look for.

Corrected behaviour:

- A standard deploy that is refused with `migration_reconciliation` names the migrations that the release does not contain or has changed, as a feature review does.
- The log of slow statements shows every `sqlstate` that PostgreSQL publishes. It left out most of them, such as a missing table or a syntax error.

## v1.3.3 — 2026-12-23

Corrections of the deploy tools only. The Go packages, generated code and configuration keys are unchanged, and there is no migration. The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

What needs a look before the upgrade:

- **Blocked server fix.** On a server with host features, a deploy that failed before its start, for example in a database migration, stopped the application, and then no command could release the instance: only a replacement server could. The same happened to any operation that failed in its first steps, or that a crash, power loss or reboot interrupted. `ACTION=reconcile` releases the instance after a failure in any phase. It starts nothing, runs no migration and restores no backup. Then deploy a corrected release or the same one again, or roll back when the failed release applied no migration. A server that the older tools left blocked is released the same way after `ACTION=tools-apply`. See [recover from a failed or interrupted operation](docs/guides/host-capabilities-troubleshooting.md#recover-from-a-failed-or-interrupted-operation).
- **Behaviour change.** After such a deploy, `restart`, `stop`, `down` and `up` refuse with `release_unfinished` until a deploy or a rollback succeeds, because the database can lack what the release needs. `ACTION=config` stores the setting, starts nothing and ends with that error. `ACTION=status` and `ACTION=reconcile` report `release_unfinished`.
- **Behaviour change.** After a reconciled failed start, `ACTION=config` starts every role that should run. It left them stopped, or refused a change of only a service secret.
- **Behaviour change.** A feature rollback refuses a release whose migrations and seeding never completed on the instance. `previous` in `ACTION=status` is the release that the last successful operation left live, not one that failed after it.
- **Behaviour change.** A release that does not fit the database is refused with `migration_reconciliation` and the names of the migrations that it does not contain or has changed. The refusal was `command_failed` without a cause. `ACTION=migrate-status` returns the reason `reconciliation_required` with the problems of each target, as its guide says; it returned `command_failed`.

Corrected behaviour, on a server with host features:

- `ACTION=status` answers after a deploy that failed while it removed or added a role. `maintenance` is null when the interrupted operation left no usable configuration.
- A first release that brings a service secret can be reconciled when it does not start.
- `ACTION=config`, and a deploy that brings a new service secret, refuse settings whose storage belongs to another instance before they stop anything.
- A process that was killed, or a server that lost power, while it wrote the record of an operation left a temporary file or a record without a result. Every later command refused because of it, or the next deploy failed after it had stopped the application. Neither blocks anything, also when older tools left it.
- After a boot that started nothing, for example because nginx was not ready, a deploy, a rollback or `ACTION=config` starts every role that should run. It took them for roles that you had stopped, and left them stopped. `down`, `up` and a change of one role refuse at once and name what comes first; they waited for the stopped roles and then failed.
- `ACTION=report` answers while a release removes copies or a role, and after it failed.
- `ACTION=reconcile`, `ACTION=status` and `ACTION=logs` work when the local profile already describes the next release.

## v1.3.2 — 2026-12-22

Corrections only, from a check of the whole codebase against its own documentation: every guide, comment, example and skill was compared with the source, and the defects found on the way are fixed. No migration, no exported API change and no new configuration key. Pin, regenerate and rebuild the client as for any release. The deploy tools bundle changes, so run `ACTION=tools-plan` and `ACTION=tools-apply` on each server before its next deploy.

What needs a look before the upgrade:

- **Security fix.** The trusted proxy example in the guide declared `Forwarded` beside `X-Forwarded-For`. Behind a proxy that writes only `X-Forwarded-For`, a client could choose its own IP address through `Forwarded`. If you copied it, declare only the headers your proxy writes. See [trusted proxies](docs/guides/http-trusted-proxy.md).
- **Security fix.** Request capture stored the content of a multipart file part whose file name was empty, in an unreadable encoding, or in a header that cannot be read. Redacted capture keeps only its name, media type and size, and masks a part whose header leaves its kind open.
- **Data-loss fix.** Orphan inspection, pruning and extension cleanup treated an owner hidden by a model's global scope as deleted and could remove its translations, metadata and attachments. Every stored owner row counts as existing.
- **Data-loss fix.** Translations, metadata and attachments written after a table rename under a pinned `StorageModel` became unreadable at the next rename. New rows record the storage model. Rows already written that way still depend on the table keeping its name.
- **Data-loss fix.** A row stream whose context ended before the last row could look complete. `Rows.Err` now returns the context's error.
- **Data-loss fix.** An outbox job or workflow that the Redis queue refused because of its stored state was marked permanently failed on the first attempt. It stays pending and is retried under the publisher's attempt budget.
- **Data-loss fix.** A plain WebSocket handler that was behind on its input lost the messages it had not read when the peer closed. `Read` returns the messages that arrived whole, then `fault.Closed`. A shutdown of the server and an expired session still end input at once.
- **Data-loss fix.** A catch-up schedule with overlap protection skipped an interrupted occurrence while a dead or cancelled run still held its overlap lease. It waits for the lease up to `OverlapTTL`, no longer than `Timeout`, and runs when it is free; an occurrence that is still blocked then is skipped as `overlap_busy`.
- **Behaviour change.** `str.Slug` deleted vowel signs, tone and voicing marks outside Latin and Greek, wrote Cyrillic й, ї and ё as и, і and е, and left Hangul decomposed. It keeps such letters and marks in composed form, so a slug built from such text can differ from a stored one. ASCII, Latin, Greek and Han slugs are unchanged.
- **Behaviour change.** A wrong or rotated OAuth client secret, or another client configuration that the token endpoint refuses, is an operational error (500, reported as a server failure). It was `auth.Unauthenticated` (401). A used or expired code still is.
- **Behaviour change.** `EventLogout` names the owner of the revoked credential, or no subject when that cannot be read. It named the caller of the request, who can be another account. `BrowserSessions.Logout` reports the event too.
- **Behaviour change.** `Dispatcher.Redispatch` and the archive's `Store.Retry` return the new job ID beside an error when the queue may have accepted the job. `failed-jobs retry` prints that ID with `acceptance=unknown`, and `failed-jobs list` shows `retried_at`.
- **Behaviour change.** Failures of different jobs and schedules with the same outer error type were merged into one telemetry issue that named none of them. Each operation has its own issue, whose code reads `name kind error-type`. The merged issues age out under `Retention.Issue`.
- **Behaviour change.** On Unix, `dev` gives its helpers no terminal input. One Enter could stop a helper such as Vite and hang the portal. Keyboard shortcuts of a helper no longer work.
- **Behaviour change.** A release that adds, removes or changes a realtime channel can start under the same realtime namespace once the previous release is stopped. Its hub waits up to twice the connection TTL (60 seconds at the default) for the old channel policy to expire, with one warning in the log. It failed at once with `websocket.PolicyConflict`, which failed the deploy, and still fails when a channel of the previous release keeps history longer than the wait. With `Realtime.Shared` the HTTP server starts after the wait. A new namespace avoids it. See [rolling deploys and cutover](docs/guides/websocket-distributed.md#rolling-deploys-and-cutover).
- **Behaviour change.** A realtime process reports `websocket.PolicyConflict`, not corrupt state, when its channels declare no history and the namespace holds the history layout, and when more connections are stored than its lowered `MaxConnections` allows.
- **Behaviour change.** With a Redis `PoolTimeout` shorter than `OperationTimeout`, a request that finds every pooled connection in use is answered 503 with `Retry-After: 1` and logs no error. It was a logged 500. By default the two are equal and the operation deadline ends the wait first, as before.
- **Behaviour change.** The Redis realtime script has a new digest. Its first load starts a new history epoch, so a client that resumes from a saved position resynchronizes once after the upgrade.

Input that is refused:

- **Input rejection.** An application that declares a queued listener with `features.events.queued_listeners` off is refused at Build, unless one of its providers constructs an `events.ListenerQueue` for the bus. It started and then failed every dispatch of that topic. Enable the setting or listen synchronously.
- **Input rejection.** Auditing a model with a custom-codec column that declares no parameter type is refused at construction, naming the column. It rolled back every audited write that captured the column: a create, a delete, or an update that assigned or changed it. Declare it with `codec.WithParameterType`.
- **Input rejection.** `features.maintenance.defaults.disabled = true` is refused at Build while `features.maintenance` is enabled; it turned nothing off. Set `disabled` on a task, or `features.maintenance.enabled` to `false`.
- **Input rejection.** `down`, `up` and `maintenance:status` fail with a memory maintenance store. They reported success while the serving processes were never paused. Configure a shared `maintenance.store`.
- **Input rejection.** Typed JSON checks the elements of a `value.List` like those of a slice: unknown, missing, wrong-case and null members are refused. Stored documents of a type that holds a `value.List` can stop loading if their list elements lack a required field that was added later or keep a removed one. This covers JSON model columns, typed Redis values, queued payloads, events and audit records. Rewrite such documents, or make the added field `value.Optional`.
- **Input rejection.** A Redis user other than `default` needs a password; the driver connected without authenticating. A Redis host with a port or brackets is refused; use the `port` setting. A bare IPv6 address is accepted.
- **Input rejection.** The outbox refuses a job or workflow scheduled more than `jobs.MaxDelay` (365 days) ahead on a durable backend, so the business transaction fails. Publication failed permanently later.
- **Input rejection.** A NUL character, an unpaired backslash at the end of a `like` value, and an unsigned value above `math.MaxInt64` in a datatable filter on an integer column are answered with 400. They were a 500.
- **Input rejection.** A semaphore refuses an empty encoded key, with which every caller without an identifier shared one resource. `Leases.Export` is refused on a backend without `lease.TransferBackend`, where the token could not be restored.
- **Input rejection.** `config.DecodeObject` refuses a nil value for a built-in string or secret setting, which became the text `null`. `validation.ULID` refuses shorter strings that contain U+017F.
- **Input rejection.** A server-sent event's `Retry` between zero and one millisecond is refused. It was written as `retry: 0`, which tells the client to reconnect at once.
- **Input rejection.** Generation refuses `//foundry:ignore` followed by other text on an enum constant, a `client:"max=..."` option on a setting that is not a plain string, and a `client:"env=..."` name that is not a JavaScript identifier.
- **Input rejection.** A frontend catalog key with `$plural` forms in one locale needs them in every locale that defines it. The export names the locale, file and key.
- **Input rejection.** `foundry make` run by a tool of another framework release is refused before it writes anything.
- **Input rejection.** `Disk.PutFile` refuses a FIFO or another special file at once. A FIFO without a writer blocked the call.
- **Input rejection.** Test kit: a second `RunHTTP` or `RunHTTPS` for an application that already serves or has served HTTP fails the test at that call. The event fake fails every assertion after `MaxEvents` dispatches instead of answering from an incomplete record.

Corrected behaviour:

- Database: an ambient `PGSSLCERTMODE` no longer withholds the configured client certificate. A negative sticky read window has its own message. Rolling back over a migration that `migrate up` can finish says so.
- ORM: `DetachMany`, `UpdatePivot`, `SyncWithoutDetaching` and `Toggle` succeed on a source with more links than the relation write limit when the links of the passed targets fit it. An update that assigns an encrypted pivot field works without hooks. `rows.InsertFrom(...).Values` stores native enum values and custom codecs without a parameter type.
- Model check: `foundry models check` handles renamed columns and tables, changed column types, enums of the framework, plugins and other modules, prerequisites in the order the registry runs them, constraints after a `NOT ENFORCED` one, and `char(n)` columns whose trailing spaces change a comparison.
- Lint: `foundry lint --no-raw` checks directories that hold only test files, and external tests that import their package both directly and through a helper.
- Extensions: text stored before a translated field's `MaxBytes` was lowered stays readable; the limit applies to writes.
- Attachments: a stored file whose name is empty, too long or holds control characters attaches to an email under a cleaned or shortened name. After `Policy.MaxFiles` was lowered, an owner with more files can be listed and loaded; only further appends are refused.
- Storage: a listing with a prefix without a final slash returns the child prefix. A partly failed `DeleteMany` reports an unknown outcome. Objects over a lowered size limit can be deleted, and a listing counts them as skipped. A conditional copy streams with the source's size. A copy within one S3 bucket reports an oversized source as `LimitExceeded`. An SVG that starts with a comment is detected as SVG.
- Jobs: `jobs.ThrottleExceptions` counts an attempt that ended at its `Policy.Timeout`. `Publisher.Failed` accepts a selection without a limit and lists up to 100 rows. The startup warning about a queue that this process does not consume covers the queue of queued listeners.
- Scheduler: a date whose midnight is skipped by daylight saving, and zones that change by half an hour, are visited correctly; a job restricted to Saturday no longer runs on Sunday. An occurrence that waited for a free slot when maintenance began is recorded as missed when it is older than `Grace`. A cancelled manual run is recorded as stopped, and a lost overlap lease as `overlap_lost`.
- Cache: `Pull` always reads the store. Invalidating a file cache removes every entry of the namespace or returns an error. Processes that start a file cache on the same empty root at the same time all start. A refresh that finds another instance filling the key is no longer logged as failed.
- Leases: an acquisition cut off by `Manager.Close` returns `fault.Closed`, which still matches `context.Canceled`. Of a concurrent `Export` and `Release`, one wins.
- Redis: `pubsub` supervision ends at once when the key codec fails or the broker closes. A received message over the payload limit ends its subscription before it is copied. A realtime revision advances when expired presence is removed, so the member is reported as left at the next refresh.
- WebSocket: a new local subscription receives events in publication order. A failing `Left` hook no longer leaves the generated client subscribed. A frame sent while the server drains a connection no longer aborts the drain. A full byte budget disconnects the connections that hold it.
- HTTP: a path below a file, or a name too long for the filesystem, is a 404. Local downloads and directory assets use sendfile again, and a response that leaves the request body unread half-closes the connection. A paginated endpoint delivers the page its handler returned when the deadline has just expired. The 412 and 416 answers of a download are localized. An event stream whose connection fails ends normally instead of being logged as a failed response.
- Webhooks: a delivery without a declared length that exceeds the limit is answered 413. Recording an attempt that failed before sending is bounded to 10 seconds.
- HTTP client: `Do`, `Stream` and `Download` return the response of a server that answered before it read the whole upload. `Download` reports a long non-2xx response as `status_failed` and retries retryable statuses. A `Stream` callback that fails with another call's status error is captured as `consumer_failed`.
- Authentication: issuing a session or token and changing an MFA factor succeed when the context ends during or just after COMMIT; they returned an error although the change was committed. `BrowserSessions` still returns the context's error and sets no cookie. A password reset or an email verification whose after-commit work fails returns the changed model beside that error and still sends its event, and the reset still clears its lockout. `IssueTicket` succeeds while a refresh of the same token family commits. `mfa.ProvisioningURI` encodes spaces as `%20`.
- Validation and values: `str.Singular` returns cache, headache, menu, emoji and API for their plurals. Concurrent `countries.SetDefault` calls wait for each other. The depth and node limits of typed JSON count JSON levels only, not pointers or `value` wrappers.
- Contracts: a manifest with a large example or a long `OneOf` list can be read and projected. Every client surface entry of an application with public configuration declares `PublicEnv` and `decodePublicEnv`. A multipart part named `body` keeps its own file limits.
- Generator: a DTO can use the generated `<Union>Kind` and message `<Name>Key` types of its own package. An interrupted plugin publication recovers after a dropped file was already deleted. `make migration --create` quotes the table name. The owner example of a model scaffold compiles.
- TypeScript client: a tab that loads while another tab renews the session waits for the new token. An origin-relative signed link works with a path in `baseURL`. List rows use the new labels after a locale switch. A null list passes `Distinct`, as on the server.
- Datatable: an import keeps the reader's error, and returns its report when a callback panics.
- Images: a still GIF keeps transparency and exact colors. `Frames(imaging.FirstFrame)` works with `ToSRGB()` and preserved metadata, except for AVIF sequences. An invalid EXIF orientation reads as normal, and stray bytes before a JPEG marker are skipped. A JPEG converted to PNG or ICO has 8 bits per channel. An ICO decodes its deepest entry. A word that fits is no longer wrapped because of the space after it.
- Telemetry and logging: latency and HTTP-error rules judge the last minute while the current one has too few requests. A 404 from a declared route is no longer a security issue, and only a real `.env` path matches that probe. Log times use the local zone when it is configured. A full request log context can be decoded.
- Application: statement logging and the application clock also apply to `migrate` and `seed` run through `App.RunDatabaseCommand`. A configured realtime publisher logs through the application logger. A managed task that fails during boot is reported as the failure, once. A provider that gives up on its own deadline is named. Telemetry together with `application.WithObservability` is refused with an error that names telemetry.
- Console: Ctrl-C ends a password prompt. `--during-maintenance` accepts configuration flags with `jobs`, `down`, `up` and `maintenance:status`. A large maintenance state can be read back.
- Development server: a `Watched` glob that starts with `./` or `../` matches, a directory named there is watched even when it is hidden or a symlink, and the last line of a process without a newline is shown.
- Test kit: closing a closed WebSocket client returns nil. `pgapp.Bind` keeps the application's connection policy. `plain.DialURL` returns a redirect instead of following it. `factory.Faker.TimeBetween` stays in its range.
- Tools: `foundry deploy`, `docs` and `doctor` find a module cache saved with `go env -w`. `docs check` ignores an application's own variable that is named like a retired package, and reads a skill in a folder named like a build directory.

Deploy tools:

- `ACTION=config` accepts a setting that only a newer uploaded release declares, so a release that requires a new setting can be deployed without a second release. See [configuration](docs/guides/deployment-releases.md#release-lifecycle-and-configuration).
- Standard instances: a recovered release can be rolled back to. Deploying the current or a retained archive again after a profile edit works. An interrupted source-map copy is completed on retry. A runtime setting with a Unicode line separator no longer leaves the instance stopped.
- Feature instances: one earlier automatic restart of a service, at any time since its start, no longer fails every named restart, stop, `down`, `up`, configuration change or release that keeps that service running.
- Feature instances: after a failed restart of one role or copy, every later operation refused, with no action that released the instance. `ACTION=reconcile` now does and leaves the other services alone, also when one of them restarted or stopped meanwhile or when cleanup could not prove that everything was closed. A failure message names that step when it applies, and says so when it does not: a failure before the start, such as a failed migration, still cannot be released.
- Feature instances: `down` and `up` refuse with `admission_pending` before they change the shared pause when the last release or restart did not complete. The pause changed, and then the action failed.
- Feature instances: the first backup and a deferred certificate check run after the release is recorded, so an interruption of either no longer stops the public release. A setting sent before the first release is refused with `no_release` and the way forward.
- Feature instances: a deploy or rollback starts a failed or crash-looping enabled service and leaves a service that an operator stopped alone. After `up`, a copy that was not running before `down` stays stopped, and `status` restarts nothing. A cleaned failure can be reviewed. Deploying the current release again keeps `previous`. Operating one copy while a sibling restarts is refused before any change. More than 16 service secrets are accepted.
- Network and certificates: a deploy that failed after the managed DNS step can be reconciled. A host name of a release that was only reviewed is not added to the public opening. Firewall rules are compared without regard to order. A failed first certificate can be issued again, the renewal check covers every open copy, and a feature deploy retries a deferred check.
- Hosts: a pending package install resumes after a reboot. An interrupted tool upgrade or first install resumes with the same command, and an upgrade refuses a tool bundle that lacks any of its files. A restore works when `max_connections` changed around the base backup.
- Hosts: a certificate renewal that was running when a package installation began, or a backup that was waiting for an interrupted one, left that installation unfinished: every retry was refused with `package_service_changed`. The start and the end of such a scheduled run are ignored there and between the review and the confirmation of a release. A failed run still refuses.
- Rehearsals: the clock no longer renews the test certificate during a rehearsal that crosses 00:00 or 12:00 UTC. A renewal between a plan and its confirmation made the rehearsal fail.
- Client: a release build includes a prebuilt executable under `deploy/bin/`. Following logs or an open server shell no longer blocks other commands of the same checkout.

Documentation:

- Every guide, README, package comment, field comment, compatibility rule, example and skill was checked against the source, and the statements that no longer held are corrected.
- Every exported constant and variable, and every field an application sets, has a comment that says what it is for, so `go doc` and an editor hover answer for all of them. 3,536 had none; no declaration is staged without a comment any more.
- The `Table` field of a generated model table has its own comment. Regenerate with this release; `foundry generate --check` reports the older output as changed.

## v1.3.1 — 2026-12-22

Faster checks, fewer duplicate tests and corrected guides; no exported API, wire format, configuration key or deploy tools bundle change.

- Checks: `make verify` is `make verify-source` followed by `make deploy-tools-check`, which now runs the deployment tools' test files several at a time. Tests run in batches of 32 packages, and slow tests that only waited run in parallel or on a virtual clock.
- Checks: source, compiler-message and real-editor tests no longer repeat under the race detector, which finds nothing in them. `make test` and `make fixture-check` run them, and `make fixture-check` also tests the deployment acceptance application.
- CI: the deployment host matrix runs for changes to the deployment tools, the acceptance application's own source or the workflow, not for Markdown or regenerated files. Each push to `main` keeps its own run.
- Tests: removed duplicates of a check that remains elsewhere, and history-only checks of migrations that are finished.
- Guides and blueprint: corrected statements that no longer matched the source, and removed the delivered plan series (`consumer-startup`, `typed-api`, `model-extension-slots`, `security-hardening`); their contracts are in the guides.

## v1.3.0 — 2026-12-22

Compatible additions from a review of the framework against the code four applications wrote by hand; no migration, and the deploy tools bundle is unchanged from v1.0.10. Pin, regenerate and rebuild the client as for any release.

- HTTP: `http.TranslateErrors(http.AnswerWith(http.NotFound, database.NotFound), http.AnswerWith(SlugTaken, database.UniqueViolation))` answers domain causes returned by a handler or preparation callback, and publishes the declared errors with the endpoint. Before, `database.NotFound` from a handler was a 500 unless each feature mapped it. Validation, authentication, authorization and declared HTTP errors are never replaced, and an error whose write committed or may have committed stays a 500. See [translate domain causes](docs/guides/http-application-errors.md#recipe-translate-errors).
- ORM: `orm.SetNullable(column, value)` and `orm.SetNullableIfPresent` write a `value.Nullable` without a branch into `Set` or `SetNull`. `orm.FindMany(ctx, db, table, keys)` returns the visible models of many keys as a map, in batches. `orm.AllWithin(ctx, db, query, max)` returns every row or `orm.ErrRowLimit`, never a truncated list. See [loading by key](docs/guides/model-retrieval.md#loading-by-key-and-bounded-reads).
- ORM: a refused mutation names the case and the `table.column`: undeclared, assigned more than once, or invalid. Before, one message covered all of them.
- Test kit: `dbassert.SchemaMatches(t, ctx, db, tables...)` compares declared models with the migrated PostgreSQL schema and reports missing tables and columns, required columns no model declares, and nullability, key and type differences together. See [the recipe](docs/guides/migrations-and-seeding.md#recipe-schema-check).
- Test kit: `httptest.Call(t, client, endpoint, input)` sends typed input through the endpoint's own route, query, headers and body and returns the typed response; `httptest.CallError` does the same for an expected error. `appstest.RunHTTPS` runs an application behind a test TLS server, so credential routes and `Secure` cookies work. `factory.Override(assignments...)` replaces columns a factory already sets. See [typed calls](docs/guides/developer-tooling-and-testing.md#recipe-typed-endpoint-calls).
- Test kit: a failing `AssertStatus` prints the public error envelope, and `testkit.LogHandler(t)` writes the application's log to the test output.
- Diagnostics: `http.failure_text.enabled` adds bounded error text to the server failure record of the request log. It is off by default and refused outside the `development` and `testing` environments; responses, telemetry and error reports never carry it. See [see why a request failed](docs/guides/isolated-http-tests.md#recipe-failure-cause).
- Performance: typed JSON requests and responses are checked in place. A request with a 100-item response makes 108 allocations instead of 3,800 and takes about half the time. Wire bytes, refusals, issue paths and limits are unchanged. Allocation ceilings now also guard a guarded request, a cache hit, a job execution and a WebSocket publication, and compile-footprint ceilings guard datatable, job and channel declarations.
- Application: a feature declaration refused because its feature is disabled names the declaration kind and the settings key, and a duplicate catalogue message names the locale and key. A process whose settings enable a worker logs a warning for each job of its connection whose policy queue it does not consume; routing is unchanged.
- Console: the `console` package is the application console that projects copied: serve, queue and schedule processes, migrations, seeding, maintenance, contracts, setup, development, scaffolding and typed application commands. `console.Main(application, commands...)` is the whole of `cmd/artisan`; command names, flags, output and exit codes match the copied one. See [the application console](docs/guides/application-console.md).
- Authentication: `ormauth.Provider(name, db, table, eligible)` and `ormauth.PasswordModel(db, table, login, hash)` build a model-backed provider and the lookup, lock, hash and rehash callbacks from a generated table. They read the primary pool. The application still states its second-factor policy. See [password login](docs/guides/authentication.md).
- Authorization: `auth.NewCapability(permission, effect)` declares a permission and the access scope of the same name once, and `http.Holds(capability, ...)` requires both for each one named. `AccessScope.WithEffect` classifies a scope as reading, exporting or writing; stored grants and the wire are unchanged. `appstest.AssertWriteScopes` fails when a guarded write route can be reached without a write scope. See [access scopes](docs/guides/access-scopes.md).
- Services: `services.rate_limits` and `services.lockouts` configure one memory or Redis store each, read with `s.RateLimits()` and `s.Lockouts()`. Redis keys equal those of the declared stores, so an application can switch without losing counters. `application.Service(key, construct, requires...)` declares a service with one constructor.
- Localization: `//foundry:message keys=a,b` declares messages that share one argument struct, with a closed key type. `i18n.CheckComplete` reports missing and undeclared translations, and `manifest.Sources.RequireFieldLabels` refuses a validated request field without a label. `message.FormatRequest` and `Catalog.RequestLabel` use the request's locale. See [localization](docs/guides/localization.md).
- Logging: a sink accepts `format = "json"` (the default, unchanged) or `"text"`. `log.statements.enabled` logs SQL text, duration, rows and correlation, never arguments, and is refused outside `development` and `testing`. Repeated-statement detection also covers job attempts (`worker.statement_detector`) and scheduled runs (`scheduler.statement_detector`). See [logging](docs/guides/logging.md).
- Tools: `foundry make relation Order.Buyer --belongs-to User --key BuyerID` adds a relation field and its `OrderLinks` entry after type-checking the result. `foundry make endpoint --access guarded --actor User` writes a guarded route and handler.
- TypeScript: an entry whose operations name a scope or permission exports `operationRequirements` and `meetsRequirements` with literal-typed names, to decide what a UI shows. The server still authorizes. Other entries are byte-identical.
- Development: `http.DevProxyFallback` serves a frontend development server on loopback with the application's page data and keeps its hot-reload connection open. `devserver.Options.Commands` runs further commands of the server binary, such as a worker, and restarts them with it after each rebuild. An invalid provider ID is named in the build error.
- Documentation: [an index of every guide](docs/guides/README.md) as a learning path with short choices between similar features, a compiled example in `go doc` for each service family, and corrected factory documentation that named methods which do not exist.

## v1.2.0 — 2026-12-17

Compatible additions; no migration, and the deploy tools bundle is unchanged from v1.0.10. Pin, regenerate and rebuild the client as for any release.

- Datatable: `datatable.FilterRefused(message, args)` is the answer of a request filter that the client must narrow, for example one that would judge too many rows. The response is a 422 with the translated message and the path of that filter (`/body/filters/0` for a query, `/query/request/filters/0` for an export's download). Before, every resolver error was a 500. See [request filters](docs/guides/datatable.md#recipe-request-filter).
- Database: `database.ClockOf(executor)` returns the application clock behind an executor, so a request filter can judge time like the rest of the application.
- Generated client: `TableMetadata.filters` describes the filters a table declares beside its columns (name, label, kind, operators, enum cases), so a table UI can render them. It is optional and absent on a table without such filters.
- Plain WebSocket: `plain.Limits.Backpressure` stops reading instead of closing when a connection is over its message rate, input queue or byte budget, for a trusted peer that streams in bulk; it needs `MaxQueuedBytes` of at least `InboundQueue` + 2 messages. `MessagesPerSecond` accepts up to 10,000 (was 256). The default behavior is unchanged. See [limits](docs/guides/websocket-plain.md).
- Database: `database.AllowRepeatedStatements(ctx, limit)` allows a known, bounded repeat for one request or one loop and counts it apart from the rest of the request, so a test does not have to raise the detector's threshold for the whole application. See [the recipe](docs/guides/database-runtime.md#recipe-fail-on-repeated-statements).
- Repeated-statement reports: the framework's own transaction settings are no longer counted or reported as "untrusted statement", and statements of exports, after-commit callbacks and other framework-run work name the application's call site instead of "unavailable".
- Attachments: deleting an owner, clearing a collection or replacing files records the cleanup with one update, and one insert per 1000 files, instead of two statements per file. Removing the stored files after the commit still settles each file on its own.
- Jobs: `jobs.EnqueueMany` writes captured jobs to the transactional outbox with one insert per 1000 jobs, all or none.
- ORM: a relation load over its budget names the limit to change (`RelationLimits.MaxRows` and `orm.WithRelationLimits`).

## v1.1.0 — 2026-12-17

Compatible additions; no migration, and the deploy tools bundle is unchanged from v1.0.10. Pin, regenerate and rebuild the client as for any release.

- ORM: `HasMany.Limit(n)` loads at most n related rows per parent in the relation's order, for example the newest 50 installs of each phone on a page: `PhoneLinks.Installs.OrderBy(orm.Desc(Installs.CreatedAt)).Limit(50)` inside `With`. One statement per key batch; with an index on the foreign key and the order it reads only n rows per parent. Direct, polymorphic and has-many-through relations support it. See [newest N per parent](docs/guides/model-relations.md#recipe-newest-per-parent).
- Datatable: `Spec.RequestFilters` with `datatable.DefineRequestFilter` declares a filter whose condition a Go rule builds for each request, with the request context, the read transaction, the trusted authority and the parsed values. Use it when SQL cannot express the rule. See [request filters](docs/guides/datatable.md#recipe-request-filter).
- Test kit: `dbassert.RepeatedStatements` fails an HTTP test when one request repeats a database statement past the detector's threshold, so a query in a loop is found by the test. See [the recipe](docs/guides/database-runtime.md#recipe-fail-on-repeated-statements).
- Test kit: removing a test's schema no longer blocks other tests. The wait for its turn held a transaction open, which stopped every `CREATE INDEX CONCURRENTLY` in the same database, and the dependency check read the whole catalog. One application's suite of 177 tests went from 111 to 78 seconds, and its longest wait for a migration from 44 to 4 seconds.
- Test kit: the message of a skipped PostgreSQL or Redis test names the variable to set and the one that turns the skip into a failure.
- Guides: [query recipes](docs/guides/query-recipes.md) for common query shapes, and what a join to a soft-deleted row drops.

## v1.0.10 — 2026-12-12

- Deploy tools: in a single-role restart on a feature instance, a role that the restarted role depends on, and that is not itself restarted, is no longer always watched for a fresh 5 seconds after the stop. When its first check passes and systemd reports one consistent start time and invocation for its process, its stability is counted from the start of that process; otherwise it is watched as before. Every other readiness check is unchanged, and the checks after the start still watch every running role. This usually shortens the service gap of such a restart by about 5 seconds. The tools bundle changes; a server gets it with a tools upgrade.

## v1.0.9 — 2026-12-12

- Deploy tools: a prepare review printed each operator-side warning (`listener_unencrypted`, `cloudflare_ranges_stale`) twice, once from the operator-side check and once from the server plan. It prints each once. The tools bundle is unchanged.
- Guides: the server preparation block waits for first-boot initialization and for the apt lock; steps to mount a reused upload volume; the rebuilt-server procedure says where the `backup_repository_not_empty` refusal comes and that a rerun continues.

## v1.0.8 — 2026-12-11

- Security: the framework toolchain is Go 1.27.5 for GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052 (`net/http`, `mime/multipart`, `encoding/json`; denial of service by crafted input), and deploy builds gain a reviewed `golang:1.27.5` image pin. Applications set `go 1.27.5` in `go.mod` so production builds use it; the deploy builder selects its Go image from that line. `golang.org/x/net` is v0.64.0 (and `golang.org/x/crypto` v0.60.0, which it requires).
- No framework source changes. The deploy tools bundle is unchanged from v1.0.7.

## v1.0.7 — 2026-12-11

Deploy tools, from the first bootstrap of a consumer on a rebuilt server. The tools bundle changes for the first time since v1.0.3; an existing host takes it with `tools-plan` and `tools-apply`. No host migration step.

- **Behaviour change.** A first backup configuration refuses a repository path that is not empty. Before it saves a passphrase or runs `stanza-create`, bootstrap lists the path and refuses with the new code `backup_repository_not_empty`, naming the bucket and path. Before, a bucket that still held a replaced server's repository failed inside `stanza-create` with pgBackRest's own error after the settings were written, and a path holding unrelated objects was accepted. Until the repository is registered, a rerun lists again and accepts a path that is not empty only when its metadata is readable with this host's saved passphrase. A destination corrected before first use is listed the same way. A failed listing is `backup_repository_unhealthy` (first creation and rerun) or the existing conflict codes (correction). Recovery, rehearsal, key rotation and a host whose repository is registered are not affected.
- A closed HTTPS port is reported. When UFW is active and drops inbound TCP 443 on both IPv4 and IPv6, `ACTION=prepare` shows the warning `firewall_https_closed` at review and the host report lists the problem of the same name for deployed instances that are not stopped. Deploy and status probes run on loopback and cannot see this. The report gains the root-only field `host.network.http_ports` (TCP 80 and 443 per family: `open`, `closed`, or `null` when unknown or UFW is not active). Nothing is refused: a tunnel-only or not yet cut over server is a valid state. TCP 80 is optional, because certificates use DNS validation.
- `package_plan_refused` names the remedy when the transaction would change installed packages: update the server's packages, including phased updates. `firewall_inactive` points to the guide section below.
- Leftover pgBackRest candidate configurations from an interrupted backup configuration are removed at the next one.
- Documentation: "Prepare a new server" in the deployment guide owns the exact package and firewall commands, and the host-services, host-capabilities and recovery guides link to it. "Fresh bootstrap on a rebuilt empty server" lists the steps proven necessary for an existing profile (SSH host key, cleared `host.host_id`, empty backup path, upload volumes) and states the limit that the tools cannot tell a rebuilt empty server from an address that points at another machine. The uploads guide states the rule for a reused volume, and the maintenance section states what `down`, `up` and `restart` stop and start.

## v1.0.6 — 2026-12-10

- **Behaviour change.** Removal reports in `auth` follow the commit, by the rule v1.0.5 introduced: a removal flag or count is returned beside an error only when the error confirms the commit, and the zero value beside any other error. Before, every one of these returned `false` or 0 with any error, so a logout or revocation that had committed was reported as not done when a late step failed (a failing after-commit callback or connection release).
  - Sessions (`auth/session`, `auth/session/postgres`): `Revoke`, `RevokeID`, `RevokeAll`, `RevokeOthers`, `Logout`, `RevokeCurrent`.
  - Tokens (`auth/token`, `auth/token/postgres`): `Revoke`, `RevokeID`, `RevokeAll`, `RevokeOthers`, `Logout`, `LogoutRefresh`, `RevokeCurrent`, and the backend's `RevokeRefresh` (the removed family's subject).
  - Challenges (`auth/challenge`, `auth/challenge/postgres`, and `auth/passwordreset` and `auth/emailverification`, which pass them through): `Revoke`, `Prune`. MFA (`auth/mfa`, `auth/mfa/postgres`): `Prune`.
  - `EventLogout` and `EventOtherDevicesLoggedOut` follow the report: they are sent for a removal that is confirmed committed also when the operation returns the late error. Before, an observer missed a logout that had happened. `RevokeOthers` beside an error returns its count and sends its event only when the count is above zero, because a zero count beside an error is not evidence that the revocation ran.
  - The typed bindings apply the check themselves, so a value that an application-supplied backend returns beside an error is used only when that error confirms the commit.
  - Not changed: everything that issues, rotates, refreshes, consumes or verifies a credential (`Create*`, `Rotate`, `Refresh`, `ResumeActor`, `IssueTicket`, challenge `Issue` and `Consume`, session `ConsumeID`, every MFA factor change) and `RevokeAllIn` inside the caller's transaction return their zero value with any error. A caller that reads the value only after checking the error sees no difference.
- Documentation: the authentication guide lists `LogoutRefresh` among the operations that send `EventLogout`; `PruneExpired` of sessions and tokens says its total is a lower bound when it returns an error.
- CI: the runner's own package-index refresh before installing the VM tools retries up to five times. The deploy tools bundle is unchanged from v1.0.3.

## v1.0.5 — 2026-12-10

- **Behaviour change.** A result returned beside a transaction error now follows the commit. Operations that own their transaction and report what they changed (a removal flag, a count, a one-time value, the changed record) return that report beside an error only when the error confirms the commit, and their zero value beside any other error. Before, some claimed a change that a rejected or unknown commit had not made, and others reported nothing although the commit was confirmed and only a later step (a connection release or an after-commit callback) had failed.
  - Claimed a change that was not committed: `notifications.Manager.ResolveDelivery` returned `true`; `outbound.Service.UpdateEndpoint` returned the new endpoint settings; `outbound.Service.RotateSecret`/`RotateSecretWithGrace` returned a signing secret that was not stored; the capture-log prune batch returned its candidate count.
  - Reported nothing after a confirmed commit: `Inbox.Delete`, `Inbox.MarkRead`, `Inbox.MarkUnread`; `outbound.Service.CreateEndpoint` (the endpoint ID and its one-time secret were lost, and a retry registered a second endpoint), `outbound.Queue.ReplayFailed`, `outbound.Service.PruneDeliveries`; capture-log pruning (`webhook/capture`, `httpclient/capture`); `settings.Key.Remove` and `settings.Reconcile` (`Upgraded`, `Presented`); `metadata.Key.Forget`, `metadata.DeleteAll`, `metadata.PruneOrphans`, `metadata.Rescope`; `translations.Field.Forget`, `Field.Clear`, `translations.DeleteAll`, `translations.PruneOrphans`, `translations.Rescope`; `attachments.Manager.PruneOrphans` (it reported `Published` with `Affected` 0).
  - The handle methods that run inside the caller's transaction (`metadata` `ValueHandle.ForgetIn`, `translations` `TextHandle.ForgetIn` and `ClearIn`) return their zero value on any error; before, they returned the value also when the savepoint failed.
  - A caller that reads the value only after checking the error sees no difference.
- **Behaviour change.** Attachment reconciliation reports only a state its transaction committed. `Manager.Reconcile`, `Settle` and `ReconcilePending` return, beside an error, the committed row after a confirmed commit, the last row read under lock after a rollback, and only the operation ID when the commit outcome is unknown. Before, a rejected or unknown commit could report the new state (for example cleanup pending), a confirmed commit followed by a late error reported the old one (a cleaned file stayed in the pending-cleanup list), and a failed update could lose the operation ID. What is deleted from storage, and when, is unchanged.
- **Behaviour change.** `attachments.Manager.PruneOrphans` reports `Published` only when the commit is confirmed by complete inspection and this call pruned at least one row; an error with conflicting commit evidence reports `PublicationUnknown` and leaves the cleanup to reconciliation.
- **Behaviour change.** Three commands print a confirmed result before they return the error: `notifications resolve` (when the delivery changed), `webhooks replay --failed` (when the count is above zero) and `metadata`/`translations rescope --apply` (the page that was moved). Before, they printed nothing and a rerun could not show what the first run had done. Output formats are unchanged.
- **Behaviour change.** `audit prune --format json` carries the `area` key also when `--area` is not given, with the default area the text output already printed.
- Documentation: the database runtime guide states the rule for results beside a transaction error and names the operations that follow it; `prune.Registry.Run` and `notifications.BulkResult` say exactly what their counts and lists cover (the registry total is a lower bound: a failing batch is not counted even when its error confirms the commit); the recorded TypeScript benchmark table is re-measured on Go 1.27.4.
- CI: the acceptance guests and containers retry the package-index refresh up to five times with growing pauses, after an Ubuntu mirror that was mid-sync failed one VM job. The deploy tools bundle is unchanged from v1.0.3.

## v1.0.4 — 2026-12-09

- **Behaviour change.** Four operations return a count that follows what the database kept. `Inbox.MarkAllRead` and `audit.Scope.PruneBefore`/`PruneRetention` work in one transaction per batch and now count a batch whose transaction committed and then returned an error (a failed connection release or after-commit callback); before, they dropped that batch's rows from the count. `Manager.PruneInbox` and `jobs/archive.Store.Prune` now return 0 with the error unless the error confirms the commit; before, they returned the rows a rolled-back transaction had deleted. All four use the check the outbox publisher already used. With an error the count is a lower bound: an unknown commit outcome, or an error that cannot be inspected completely, is not counted.
- Documentation: the guides now mention eleven exported names that only had code comments (`http.WithRequestObserver`, `http.InvalidEndpointOption`, `orm.CompileLocked`, `notifications.ParseDeliveryID`, `token.GraceBackend`, `session.ConfirmationBackend`, `modelbinding.ValidateResolver`, `modelbinding.DescribeEndpoint`, `modelbinding.DescribeAuthenticatedEndpoint`, `Leases.WithLifetime`, `idempotency.Result.FailureSource`), and the deploy tools README describes the manual readiness stress driver `tools/deploy/tests/readiness_stress.py`.
- CI: the VM acceptance jobs allow for a slow package installation on the runner, and the nginx worker listing in the container acceptance tolerates a worker that exits while it is read. The deploy tools bundle is unchanged from v1.0.3.

## v1.0.3 — 2026-12-08

- **Behaviour change.** A PostgreSQL package update no longer leaves the Foundry database stopped. Before this release, when unattended upgrades (or any `apt` run) updated the `postgresql-<major>` package, the package stopped `postgresql@<major>-foundry.service` and Ubuntu started only clusters set to start automatically, through its umbrella service; the Foundry cluster is `manual`, and the umbrella is masked on hosts where Foundry installed the packages, so the database stayed down until someone started it. The application kept running, `/health/live` stayed 200 and `/health/ready` returned 503. The deploy tools now install two `apt` hooks (`/etc/apt/apt.conf.d/99foundry-postgresql`, `/usr/local/sbin/foundry-postgresql-dpkg-hook`): before a package run they note whether the Foundry cluster is running, and after it they start the cluster again only if it was running before and is enabled. A cluster that was stopped before the run stays stopped; a failed unit is never started; each `systemctl` call is cut off after ten seconds and the hook can never fail a package transaction. The cluster's `start.conf` stays `manual`. On every host run `ACTION=tools-plan` and then `ACTION=tools-apply` to install the hooks: the plan lists the step, nothing is restarted and the tool generation is unchanged. A host whose database is already stopped needs `systemctl start postgresql@<major>-foundry.service` first.
- **Behaviour change.** `ACTION=report` and `ACTION=status` add a `shared_service_inactive` problem that names a registered PostgreSQL, Redis or nginx unit that is inactive or failed. Before, a report listed the unit's state without a problem, and status could answer `healthy` while PostgreSQL was down.
- The Redis job queue is guarded against a change that would break a rolling deploy: the v1.0.0 job script is kept as test data, and after every backend call of the shared job contract suite each job or workflow record whose stored value is new or changed must be accepted by the other script (current writes by the v1.0.0 script, v1.0.0 writes by the current one). The eleven key names are pinned. The v1.0.0 Go code is not run by this test.
- Blueprints keep present design and status only: the dated acceptance records, per-slice checkpoints, replaced walkthroughs and measurement baselines are removed (8,412 to 4,441 lines); history lives in this changelog.
- The container acceptance runs a real `postgresql-<major>` package transaction on Ubuntu 24.04 and 26.04: with the hook file moved aside the cluster stays stopped, with it in place the cluster comes back by itself, also with the umbrella service masked; a cluster stopped on purpose stays stopped.

## v1.0.2 — 2026-12-08

- **Behaviour change.** Activating a feature release that is not the current one, on an instance with cloud storage, runs the release's storage probe after the configuration check and before anything is switched, as a standard deploy does. Before, a feature release could go live with storage credentials or a bucket that did not work. Rollback, restoring a release from the selection history, recovery and activating the release that is already current do not probe. On hosts with feature instances, run `ACTION=tools-plan` and then `ACTION=tools-apply` to install the updated tools; the tool generation is unchanged.
- **Behaviour change.** When `BrowserSessions.StopImpersonating` finds that the actor's session has ended, the cookie removal it stages is now sent with the handler's response whether the handler returns a result or an error (a 401 when it returns the error as given). Before, every error response dropped it, so the browser kept the dead impersonation cookie although the guide said it was cleared. A handler that panics, or a request whose deadline ends first, still sends none. Every other staged session cookie is still dropped with an error response.
- **Behaviour change.** Missing-only attachment variant generation looks up the ready rows of the declared variant names only. Before, ready variants of names that are no longer declared could fill the lookup, and a variant that was already ready was rendered and staged again before publication discarded it.
- **Input rejection.** The environment file parser refuses a bare carriage return at the very end of a value when no line feed follows it, as it refuses one anywhere else in a value. It was silently dropped.
- **Input rejection.** `Recorder.CollectSamples` refuses a collector sample that claims a built-in Foundry metric family, such as `foundry_operations_total`, and counts it as a collector failure, as a Prometheus scrape already did. Both paths take the names from one list.
- Dependencies: `aws-sdk-go-v2` 1.49.0, `config` 1.33.26, `credentials` 1.21.7, `service/s3` 1.117.1; the type-check toolchain uses `vue` 3.5.47. `go-redis/v9` stays at 9.22.0: 9.24.1 makes three footprint probes compile about 3,060 more functions each (`framework_application_control` 4,184 to 7,244 against a budget of 4,295), which the footprint budgets refuse.
- Documentation: every guide, blueprint and README was compared with the code and corrected where a statement was stale (182 documents changed). Among the corrections: a credential response is checked against the request context when it is encoded, not after; the attachment variant journal bound of 64 rows counts ready variants of names that are no longer declared; a Redis history scope cap that is lowered evicts one scope per newly indexed scope; a session touch judges expiry at the instant the request was admitted; the offline enum check proves an omitted case only against live CHECK constraints that always pass.
- Removed unused fixture helpers, examples whose guides were removed or rewritten, four dated deploy handoff notes, two unused internal functions and the redundant `security-tools-check` Make target. The exported API and the deploy tools are not affected by the removals.
- The VM acceptance reboots a guest with a serving feature instance and requires the instance back without any management action, on Ubuntu 24.04 and 26.04.
- The retired-names check refuses a changed signature of an exported name on a stable line, as it refuses a removal: a function that gains a parameter, a field that changes type or tag, an interface that gains a method or a changed constraint fails `signature-change-on-stable-line`, and there is no ledger entry for it. `internal/retirement/exported-surface.txt` and its release baseline now record a signature column, and also the members of the types an exported signature names without exporting them (unexported types and types of `internal` packages) and every embedded field, so removing or changing one is refused; parameter names, type parameter names, the spelling of a constraint and an alias used inside a signature do not count as changes, while a type that becomes an alias does. No public API or runtime behaviour changes.

## v1.0.1 — 2026-12-08

- **Behaviour change.** A JWKS fetch for OpenID Connect ID-token verification is no longer ended by the caller that started it. It runs on a context that keeps request values but not the caller's cancellation, bounded by a 10-second fetch deadline, and every fetch records its provider outcome so the one-minute refresh floor applies to it. Before, a provider slower than the callers' deadlines never completed a fetch: every sign-in failed and each one sent another request to the provider. The starting caller still returns its own context error, but only when the fetch ends, at most 10 seconds after it started; a fetch that reaches the deadline is reported as a provider failure (`fault.Timeout`, not a context error) and the refresh floor applies to it.
- **Input rejection.** `Disk.CopyTo` copied an object onto itself when two disks located the same physical object, such as one managed local directory opened through a symlink, and the streamed copy could overwrite a newer concurrent write with the old bytes. It now refuses the copy with `Invalid` and `Unchanged` before any I/O when the adapters of both disks report the same object address (for example one managed local directory opened through a symlink). A copy between different keys on aliased disks is unchanged.
- **Behaviour change.** A job the queue failed because a worker's own lease expired at the attempt or delivery limit now reaches the `FailureSink` (the handler may have run to completion; the recorded reason is the queue's) (the failed-job archive) when that worker's finish arrives. The queue reports `Failed` with its reason to that lease once, where it returned the empty state before. A failure is still not recorded when no worker returns for the job (for example the process died during the final attempt); recording stays at most once. No stored layout, key or exported declaration changes: the Redis record keeps its existing `owner` string on such a failed record, which a v1.0.0 process reads as before.

## v1.0.0 — 2026-12-08

- **Stable line.** v1 is the stable line. v1.0.0 has the runtime source of v0.69.0: no API, behaviour, migration or deploy tools change, so moving to it is a pin change. From v1.0.0 a patch release carries corrections only, a minor release adds compatible additions, and breaking changes are collected into the next major release with a migration guide. A correction may still refuse input that an earlier release accepted with a wrong result; its entry starts with `Input rejection.`, `Behaviour change.`, `Security fix.` or `Data-loss fix.`. See [release lines](docs/compatibility.md#release-lines) and the supported versions in [SECURITY.md](SECURITY.md).
- The retired-names check refuses a removed or renamed exported name on a stable line, whether or not the ledger names it, and `exportsurface --release` refuses a tag that the module path does not serve or that is lower than the recorded release.

## v0.69.0 — 2026-12-07

- **Behaviour change.** The TypeScript authenticated transport could replay a mutation after its handler returned a declared 401. Renewal and replay require the guard's bare `Bearer` challenge in `WWW-Authenticate`, even when the header carries other challenges. A handler must not return the framework's unauthenticated error after committing an effect; an application that serves CORS headers itself (a proxy or custom middleware) must expose `WWW-Authenticate`.
- **Input rejection.** A collector could duplicate a built-in histogram sample. Its `_bucket`, `_sum` and `_count` names are now reserved at collector registration and sample emission.
- **Input rejection.** `ContextFields` could decode successfully and lose all fields when canonicalization pushed it over the byte limit. Decoding now returns `fault.Invalid`.
- **Input rejection.** A workflow larger than the 1 MiB outbox payload limit could fail with a generic JSON error. `Workflow.Enqueue` now refuses it with a fault that names the limit.
- **Input rejection.** Portable TIFF admission could accept images whose live buffers exceeded `WorkingBytes` during strip inflation.
- **Input rejection.** `Discard` could retire a prepared upload from another locale.
- **Input rejection.** A JSON null in a named table's built-in string or secret field could become the literal text `null`.
- **Input rejection.** Translation `SyncIn` could leave omitted locales after a concurrent commit. Use READ COMMITTED for synchronization.
- **Input rejection.** XLSX import could accept more than 4096 ZIP directory entries when the declared count wrapped.
- **Input rejection.** Frontend export could accept a misspelled plural form and produce a catalog the browser rejected. Export now reports the locale, file, and key.
- **Input rejection.** Go generation could emit unconditional output for a Foundry declaration under an active build constraint. It now refuses the declaration at its source.
- **Input rejection.** A public setting whose name needed TypeScript quoting could produce uncompilable output. Manifest export now rejects the setting by name and accepts valid Unicode identifiers.
- **Input rejection.** `Count` and numbered pagination could count input rows when an order expression, including raw SQL, formed one implicit group. The count pass now retains expression orders and can reject invalid expressions it previously discarded.
- PostgreSQL JSONB separator spaces could make an in-limit audit payload roll back its business write or stall telemetry persistence. The shared scan codec applies the byte limit after compacting, with a raw cap of twice that limit.
- File cache `Increment` could replace a live record after a read failure, and `Expire` could report it absent. Operations that need the previous payload now return the read failure.
- Cancelling a log file control could leave its barrier in the record queue and cause the next record to be dropped.
- PostgreSQL cache `Add` could report success for a replacement that expired while waiting for a row lock. On the database-clock path, the conflict update now computes expiry after acquiring the lock.
- A coordinated cache waiter could invoke its loader after its wait ended if the read following lease acquisition ran long. It now returns `fault.Timeout` before invoking the loader.
- Public readiness could cache a `503` caused by maintenance and keep returning it after the application resumed. The cache now stores only dependency health.
- An OTLP export could report success after a truncated response body. Body reads now count errors within the response read cap as export failures.
- Telemetry could lose runtime samples when a capture was rejected or a pending batch expired without counting them in `Dropped`.
- `PutMany` could panic on a zero-value cache handle. It now returns `fault.Invalid`.
- Applications or namespaces sharing a failed-job archive table could lose failures when queue, execution ID and retry cycle matched. Use one archive table per job namespace.
- Redis could evict a finished workflow before a newly terminal independent job, allowing the workflow to run again on replay. This can still happen when the workflow catalog exceeds the independence proof budget.
- Calendar filters could displace eligible scheduler catch-up work or hang catch-up when a timezone boundary pointed backward.
- Failed renewals could keep a job handler's context live after its reservation expired, until the next heartbeat or until a stalled renewal-failure log returned.
- A job could run again after its handler succeeded if a successful lease renewal was acknowledged after the previous lease deadline.
- A job handler could start after `RetryUntil` expired during `Before` middleware.
- A dispatch using a saved context from a completed inline run could leave the job queued.
- Closing a lease manager could leave semaphore contenders asleep between probes until their own deadline.
- An attachment could become unreadable after several changes to its variant names. Reads now count only ready variants named in the current declaration.
- Formatting a struct with private encryption context or ciphertext fields could expose the binding or envelope bytes.
- A blocked lifecycle log handler could keep `Start` or `Shutdown` waiting past the caller's deadline.
- A kernel factory or kernel that exited via `runtime.Goexit` could make `Run` report success.
- Document that cache drain applies to started applications and that shutdown before startup can finish while a refresh is still running.
- An invalid credential source that no selected disk used could prevent a storage probe.
- Clarify that AWS cleanup can leave delete markers for objects without a recorded version ID, including objects stored before versioning was enabled.
- Document that a blocked devserver output writer delays helper process-group cleanup.
- Testkit local disk cleanup could close its backend while an admitted write was still running.
- Maintenance bypass cookies could use a second key ring with its own encryption budget.
- A startup timeout could appear twice when a provider returned the deadline cause.
- An outbound capture exclusion warning could disappear at build time when the application owned a file logger.
- Selecting a configured database alias for migrations could skip its history when the alias supplied no target.
- The storage HTTP error mapper could return 500 for a closed attachment manager.
- `Canvas` could paint its background over transparent source pixels.
- GIF dithering could change colors even when the animation fit one 256-entry palette.
- Foundry's CORS middleware now exposes `WWW-Authenticate` automatically on allowed origins, so a browser client on another origin can read the bearer challenge the renewal rule above depends on.
- XLSX export could write a tiny nonzero decimal as a number that reimported as zero. Decimals that cannot round-trip through a spreadsheet number now stay text.
- `value.NewJSON` could silently replace invalid UTF-8 in a `value.List`. It now rejects that input.
- A translation slot fetch could switch supported locales after splitting a large batch. The fetch now uses one locale snapshot.
- `decodeReceived` could return an unknown enum value missing from its declared type for request-only schemas.
- `models check` could record a constraint for an existing column or remember a phantom column from `ALTER TABLE IF EXISTS` on a missing table.
- `docs render` could double the carriage returns when a CRLF source excerpt went into a CRLF document.
- A generated union's `Match` could shadow a concrete payload type with its result type parameter.
- A TypeScript HEAD event-stream call could return an open stream despite its `Promise<void>` signature. The client now releases the response and returns `undefined`.
- The TypeScript SSE client could reject data at the declared byte ceiling by charging a trailing line separator.
- `EncodeJSON` could fail when an `omitzero` interface held a typed nil pointer. It now omits the field as the native encoder does.
- `ExistsAll` could report truncation when its final issue filled the cap. The flag now indicates that the cap prevented another check.
- Routing guide: reuse another route's logic through a shared service, not by dispatching the route from a handler.
- A write stream closed by cancellation before its completion hook was installed could lose its sticky-read window.
- `LatestOfMany` and `OldestOfMany` could reject a relation already ordered by primary key. Earlier explicit orders take precedence, and the helpers add a primary-key tie-breaker only when needed.
- `EachRead` with retrieval hooks could reject `DISTINCT ON` queries that `All` accepted. Batching retains explicit orders and fills in missing distinct keys before the primary-key tie-breaker.
- Migration `Status` could miss a definition when finalization committed between the history and progress reads. Both reads now share a snapshot.
- The hook guide could lead a `Creating` hook to expect a generated UUID. A UUID the framework generates is assigned after `Creating`, and `Created` can read it.
- A confirmed distributed presence leave could return `unavailable` or `operation_timed_out` when only the notification publish failed. The client now receives `unsubscribed`, and other hubs reconcile periodically.
- Password hasher documentation could imply that a deadline discarded a completed hash or match. The timeout bounds admission, and a started computation returns its result.
- Relation writes guide: a batch pivot write does not re-read a pivot's target after lifecycle hooks; a hook must not change the target of a pivot it receives.

## v0.68.0 — 2026-12-07

- **Breaking for custom queue backends.** `jobs flush-failed` could erase a successful retry and its deduplication identity after reading an older failed record. `FlushFailed` now forgets only the failure it listed and requires the backend to implement `jobs.FailedForgetBackend` (`JobForgetFailed`); the memory and Redis backends do.
- **Breaking input rejection.** `Money` could emit JSON that exceeded `decimal.MaxDigits` after minor-unit padding. Construction and validation now refuse such amounts. Already-stored amounts, including those in JSON snapshots, no longer load if they have more whole digits than `decimal.MaxDigits` minus the currency's minor digits.
- **Breaking narrowing.** A capped multiple-attachment collection could exceed its file cap and become unreadable after `AddIn` or `ReplaceIn` at REPEATABLE READ or SERIALIZABLE. Publish in a READ COMMITTED transaction.
- **Migration required for archive users.** Failures with the same execution and retry cycle on different queues could be dropped. Drain old archive-writing workers, apply `000003_scope_failed_jobs_to_queue`, and restart workers on this version immediately. An old worker finalizing a failure on the migrated schema, or a new worker finalizing one on the old schema, logs the archive error and leaves the failure unarchived.
- **Behaviour change.** A failed distributed WebSocket leave now closes the connection through the retry drain, normally with close code 1013. A hub already shutting down, for example after a policy conflict, keeps its own close code. The operation reply and close frame are best effort. Previously, the heartbeat could keep renewing a leftover membership for the life of the connection.
- **Application change.** An envelope captured under the ordinary job name `foundry.workflow` version 1 is interpreted as a workflow marker and can fail publication permanently. Rename any ordinary declaration using that pair and let its queued jobs drain before upgrading.
- **Input rejection.** XLSX imports could deliver truncated text when escape decoding hid the clipping. A clipped cell now produces a `length` issue.
- **Input rejection.** Spreadsheet date-times in a time zone gap or overlap could be silently shifted or assigned to one occurrence. XLSX and CSV imports now report these wall times as `type` issues.
- **Input rejection.** The Go generator could emit unconditional code for declarations in files with a platform suffix. It now refuses those declarations with a source-located build-constraint diagnostic.
- **Input rejection.** A frontend plural entry missing `other` could pass export and fail during browser initialization. Export now rejects it with its locale, file, and key.
- Pub/sub supervision now backs off when subscription cycles deliver no payloads and end before `MaxBackoff`, counting adapter cleanup before interruption detection. Previously, such cycles could cause retries at the initial delay indefinitely.
- Invalid WebSocket upgrade requests are now rejected before cluster admission. Previously, they could trigger a cluster open and close.
- Concurrent webhook registrations could exceed `MaxEndpoints` and cause `Publish` to fail with a fan-out conflict. Registrations now take a transaction advisory lock scoped to the schema before counting.
- `Inbox.MarkAllRead` could leave later batches unread when a concurrent call marked some selected rows read. It now continues until a batch finds no unread records.
- Outbound capture could record excluded calls whose URLs used a trailing host dot, dot segments, or duplicate slashes. Exclusions now match either the decoded path or its normalized wire segments.
- `Request.QueryPair` could reorder and re-encode existing query parameters, changing signed or order-sensitive URLs. It now preserves the existing bytes, reuses a trailing separator, and validates the resulting URL.
- Idempotent endpoint validation could report a missing response codec for a multi-status JSON response. It now reports the single-status requirement.
- Document that `rows.DistinctSource` applies the source window to distinct match keys and mapped values for updates and deletes, and to the insert projection for inserts.
- An autocommit decoder could return an error that resembled a server rejection or mask a real rejection received at statement completion.
- Resuming a migration checkpoint could backdate new migrations. Rollback now reverses selected dependents before prerequisites even on older history.
- Pool shutdown could finish while a query observer was still running.
- An annotated simple page could load relations for its hidden lookahead row and exhaust the page's related-row budget.
- A write through one database could send another database's reads to its primary in the same request. Sticky scopes now also remove expired entries on their next read or write.
- XLSX imports could read dates from 1904-system workbooks 1,462 days early. The importer now uses the workbook's date system.
- `docs render` could overwrite an edit saved after it loaded the document. It now compares the current bytes before rewriting and reports a conflict on a changed file.
- Translation `Sync` could admit a locale added after the operation began. Validation, upsert, and deletion now share one locale snapshot.
- A custom `IsZero` method could exit the goroutine calling `value.EncodeJSON`. Omission inspection now reports panic and Goexit as internal faults.
- TypeScript `validateRequest` could lock a raw upload stream before submission. Stream wrapping now starts when the request is sent.
- TypeScript `followRealtime` could leave a socket open when `load` synchronously aborted the signal. The follower now settles and closes the socket.
- A conditional `FileMaxSize` could become an unconditional form limit in the manifest. The published control limit now excludes conditional rules.
- TypeScript could return more precision than Go for a decoded `float32`. The decoder now rounds to the declared width.
- `DoneExports` could close while a completed artifact was still being removed. It now waits for export generation and shutdown cleanup to drain.
- The TypeScript client could drop a final SSE event whose blank line ended with a bare CR. It now delivers that event at EOF.
- OpenAPI could require `expires` for permanent signed links. It now describes expiry as optional on routes that allow them.
- CSV imports could reject a quoted first heading after a UTF-8 byte-order mark. The importer now strips the mark before CSV parsing.
- `collection.Chunk` could panic for a positive size such as `math.MaxInt`. It now accepts every positive size.
- Redis expiry maintenance could refuse enqueue, reserve, or finish. Those operations now proceed when expiry cleanup is deferred. Redis defers removing expired independent records while more than 128 workflow groups remain in the queue's catalog, regardless of their age or state, or while proving independence would exceed 1 MiB of workflow group data. Those records still count toward retention and deduplicate envelope replays. The memory backend clears expired independent records regardless of workflow count.
- Scheduler catch-up could skip every occurrence after a dense burst exceeded its forward scan limit.
- Cancelling `RunNow` could release its overlap lease while the handler was still running and admit a second invocation.
- A job could start an attempt after its `RetryUntil` deadline passed during admission.
- `outbox requeue --all` could requeue the same row twice after it failed again and leave another failed row untouched.
- An outbox transaction could commit successfully, then return a cleanup error that hid committed progress from observers and zeroed row counts.
- A draining scheduler could start fresh work after a catch-up cursor read returned.
- A semaphore could start one more probe at the wait deadline and acquire a newly freed slot.
- The sync job driver could reserve and execute jobs while maintenance was paused.
- `audit prune` could delete rows from an inherited context area when `--area` was omitted. It now uses the recorder's default area and prints the selected area in text output.
- File cache reads could report an unreadable record as absent, and `Add` could overwrite it. Both now return the read failure.
- Auditing could fail a business write when JSON redaction pushed a field over the size limit. Capture now keeps a size-only marker.
- A runtime metric with a NUL label or a batch that exceeds the storage encoder's limit could block telemetry persistence. Capture counts rejected samples. After confirmed rollback, the writer skips rejected batches and counts only their issues and runtime samples.
- Cancelling a public readiness request could discard its dependency check and cause the next request to repeat it. The shared check respects the probe timeout and application shutdown, and a result that finishes after shutdown cannot make a request ready.
- A stalled stderr writer could block logging callers through a sink notice. Each sink now sends best-effort notices independently of record delivery and file control, with a bounded notice drain on close.
- A settings page could exceed its JSON byte limit after an upgrade expanded its values. It now charges upgraded values and preserves admitted rows when a later row cannot fit or be converted.
- Redis increments could replace malformed long counters and reset their expiry. Both plain and tagged counters now reject invalid stored data without changing the entry.
- A PostgreSQL cache `Put` could return an already-expired value after waiting for a conflicting row lock. The database-clock path now computes expiry on the locked conflict update.
- Memory cache tag resolution could evict metadata from the snapshot it was returning. It now protects the selected tags through eviction.
- An in-flight read could restore stale data to the request memo after a write through the same context. Memo invalidation now prevents that read from installing its result.
- A coordinated cache waiter could start a loader after its wait expired. It now returns `fault.Timeout`.
- One error reporter could alter the diagnostic seen by a later reporter. Each reporter now receives an independent copy.
- Editing grouped fields returned by `AttrsFromContext` could change later log records. The returned groups now own their members.
- A slow settings read could extend stale cache data past its configured TTL. The TTL now starts when the read starts.
- Future buckets could inflate telemetry traffic totals. The reader now excludes buckets after the database's current time.
- The logging guide could lead operators to treat successful UDP syslog startup as proof of a receiver. It now explains the transport's startup behavior.
- A file cache sweep could delete an expired record with a bad checksum. It now counts the record as corrupt and leaves it in place.
- The caching guide could lead callers to expect `ForgetMany` to abort on an unusable entry. It now describes removal without counting the entry as a live hit.
- A failed attachment regeneration could retire a previous variant before the remaining new variants were ready.
- A committed variant replacement with a lost acknowledgement could be listed as failed. Regeneration now returns the unknown outcome with the attachment's operation ID.
- Cross-pool extension cleanup can erase old extension data when an owner is recreated under the same key after the absence check. Use fresh keys for new owners.
- Overlapping missing-only attachment jobs could replace a ready variant and invalidate its links.
- Configured `prune run` could skip model deletion observers and leave extension data behind. It now uses the running application's services or owns a one-shot CLI run that preserves its caller's deadline.
- Loaded attachment links could accept files from another owner scope with matching collection and disk labels.
- Browser guards with equivalent cookie domains could overwrite each other's session cookies.
- Portable TIFF decoding could exceed its admitted workspace by holding the canvas, inflated pixels, and strip or tile tables together.
- Configured cache shutdown could finish while a refresh still needed the store's dependencies.
- Loaded attachment and variant signing could outlive attachment manager shutdown.
- A blocked devserver input reader could keep cancellation from reaping child process groups.
- Scoped test cleanup could lose the first shutdown error and remove a PostgreSQL schema while the application still ran. A completed shutdown that repeats an already-reported boot error lets the test handle that error.
- Attachment detach could delete the original while a variant write still awaited acknowledgement.
- Variant cleanup could leave a retained version behind, including when a metadata read omitted a recorded version. A missing variant ETag could keep a detached original pending indefinitely.
- A startup deadline during the ready log record could surface as an interrupt or allow startup to report success before the timer callback ran.
- A shutdown with no cleanup callbacks could report success after exceeding its budget.
- An owned logging channel could drop the first and last application lifecycle records. The bootstrap logger now writes them to standard error.
- A FIFO used as a mounted configuration value or deployment descriptor could block startup before type validation.
- A relative devserver binary name could launch an executable from `PATH` instead of the freshly built server.
- A one-frame animation could fail GIF conversion solely because its play count exceeded the GIF loop limit. Single-frame conversions produce still GIFs.
- Denied void elements such as `embed` could cause HTML sanitization to discard the passive text after them.
- A successful storage probe could leave its uploaded version and a delete marker behind. An unacknowledged write could also leave a version without reporting the key.

## v0.67.0 — 2026-12-07

- **Security fix.** Impersonation resume could restore actor access after the actor rotated their credential. Competing resumes could also invalidate a credential already returned to the actor. Resume now requires the credential generation verified at Start, and only the request that removes the impersonation can issue a replacement. Apply the PostgreSQL session migration `000005_bind_session_impersonator` (adds the digest column and a check constraint, then validates it) before upgrading. Custom session adapters must persist and return the actor digest and implement the new `Backend.ConsumeID(ctx, address, identity, id, digest)`, which removes the identified session only while it still carries the presented digest and is live, and reports whether this call removed it. Ending an impersonation (`Resume` and `Stop`) uses it, so a request admitted before the impersonation credential rotated or expired no longer ends it or issues an actor credential.
- **Data-loss fix.** An aliased S3 move could delete the only copy. Moves now refuse matching object addresses, including equivalent spellings of a compatible endpoint, or matching ETags, sizes, and modification times observed during the move at the same bucket and key. Concurrent rewrites or inconsistent routing can still hide aliases. [Storage move rules](docs/guides/storage.md#conditions-listing-and-copies)
- **Breaking.** MFA rotation could rewrite factors from other namespaces sharing the table. Pass the complete set of MFA bindings for the configured namespace as `mfa.RotationBinding` values. `Store.ReencryptStale(ctx, cursor, limit)` → `Store.ReencryptStale(ctx, cursor, limit, bindings...)`, `application.MFACommand()` → `application.MFACommand(first, rest...)`, `command.Declaration(construct)` → `command.Declaration(construct, first, rest...)`, and `Command.Run(ctx, store, output)` → `Command.Run(ctx, store, output, bindings...)`. `mfa.Backend` now requires `RotationBackend`, with `StaleCiphertexts(ctx, active, after, limit)` → `StaleCiphertexts(ctx, scopes, active, after, limit)` and `ReplaceCiphertext(ctx, stored, next)` → `ReplaceCiphertext(ctx, scopes, stored, next)`, including on the PostgreSQL adapter.
- **Breaking.** Relation writes could accept draft assignments that sent pivots to the wrong endpoints. Remove assignments to either endpoint key from pivot create and update drafts. The relation derives both keys from the selected models.
- **Breaking.** A default upsert could update and return a soft-deleted row. Conflict updates now honor the destination's soft-delete visibility and registered scopes. Use `WithTrashed()` to keep the previous conflict eligibility.
- **Breaking.** Every `Topic.Enqueue` now limits canonical event JSON to 982,672 bytes, 8,942 nodes, and depth 62. The previous limits were 1 MiB, 10,000 nodes, and depth 64. An event that previously delivered can now fail at enqueue, such as an array of 9,000 zeros with default job policies. A queue whose byte capacity is below the job envelope plus its wrapped payload can never admit that event.
- **Breaking for custom queue backends.** `JobFinish` returns the applied `(State, Reason, error)`. Previously, cancellation could win finalization and the worker could still archive the job as a failure.
- Add `make fuzz` and nightly CI fuzzing with failing-input artifacts. CI race shards now cover both standalone plugin fixtures, and `keyspace` tests cover namespace syntax and typed key encoding.
- A same-store local copy could replace a healthy destination with corrupt source bytes, and a move could then delete the source.
- A signed attachment or variant link could serve active content inline through a response type override, a legacy JavaScript MIME type, or a malformed download disposition.
- Outbound HTTP capture could retain webhook receiver response bodies while the delivery client drained them.
- Mismatched `fmt` verbs could expose `secret.String` values and bypass redaction on other credential, signing, ORM, and upload types. Safe diagnostic labels retain their ordinary string formatting.
- A correct password could succeed if its shared login address locked during verification. Completion now checks the address, pair, and account windows together. An address denial preserves all three windows. Custom lockout backends adopt `LockoutFinishWithCeiling(ctx, pair, account, ceiling, ceilingPolicy)` with two `lockout.AdmittedWindow` values and three returned decisions.
- A failed OpenID Connect JWKS refresh could trigger more provider requests within a minute. Provider failures now count toward the refresh floor, and a fetch cancelled by its caller leaves later sign-ins free to fetch keys.
- The OpenID Connect guide now spells out the issuer contract. A declaration that mixed separate subject namespaces could map accounts with the same subject to the same link key.
- XLSX exports could give distant dates the same serial number or round a date-time forward into the next second, day, or year. Serial conversion now uses calendar days and truncates the wall time to milliseconds.
- The `WallTime` and `LocalDateTime` SQL codecs could silently truncate text with more than six fractional digits. Scans now reject that text before changing the destination.
- `ExistsAll` could report a present value as missing when data changed between lookups. Each reported index now has its own failed observation.
- Generated OpenAPI documents and standalone JSON Schemas could allow an empty string that a `NonEmpty` codec rejects. The shared renderer now emits `minLength: 1` for those strings.
- Generated TypeScript clients could accept whitespace inside quoted integers and floats that Go rejects. Regenerate application clients to pick up the corrected decoder.
- Memory and Redis manual retries respect the same live entry and byte limits as enqueue. Previously, a retry could reopen a failed job even when the queue was full.
- A failed or individually cancelled batch completion marks the workflow failed and releases its catch job in memory and Redis. A Redis batch in flight at upgrade time can report `Failed=false` until settlement, and a catch job the previous version already cancelled when it released finally stays cancelled.
- Settings batches count cached values toward their JSON byte limit. Previously, a selection rejected cold could exceed the limit after the cache warmed.
- Memory cache tagged writes preserve their tag metadata during eviction. Previously, a successful write could evict its own tags and become unreadable under its snapshot.
- Shutdown removes the application's cancellation registration from its start context. Previously, a live parent context could retain stopped applications and their services.
- The routing guide states the contract for dispatching from inside a handler with the handler's own request context: it continues the same request, sequentially only. Concurrent dispatches on one request context are not supported.

## v0.66.0 — 2026-12-07

- **Breaking.** `http.ApplyMiddleware` now enforces the idempotent-response contract around an already wrapped idempotent router and around a parent that dispatches to an idempotent router through `http.DefineFallback`. A previously accepted unmarked wrapper fails assembly with `middleware has no idempotent-response contract: <id>. If this wrapper preserves idempotent responses, mark it with PreservesIdempotentResponses()`. For a response-preserving wrapper, pass `wrapper.PreservesIdempotentResponses()` to `ApplyMiddleware`.
- **Breaking.** Plain WebSocket expiry takes a duration measured from the call, so an application with its own clock passes the remaining time instead of converting to wall time. `c.SetDeadline(at, final, code)` → `c.ExpireAfter(time.Until(at), final, code)`, or `at.Sub(appClock.Now())` with an injected clock. Compute the duration immediately before the call. A zero or negative duration expires the socket at once.
- `http.StatementDetector` is admitted on idempotent routers and on strict routers, including strict routers without idempotent operations. It contains logger panics, `runtime.Goexit`, and returned errors. A blocking logger delays delivery and can prevent the client from receiving the response if the server's write timeout expires. The request stays owned until the logger returns.
- The host-side release reader hashes and reads each uploaded archive through one open file, so an upload replaced between the checksum and the extraction can no longer be extracted. Fresh feature publication compares the inspected and extracted manifests by canonical digest.

## v0.65.3 — 2026-12-07

- The `backup.py rebind` command is removed. It wrote the host registry without the host lock, so a root operator who ran it by hand could overwrite a newer registry. The tool upgrade now rebinds the backup commands and timers as one of its own steps, under the host lock and the backup repository lock. A failed rebind still leaves the upgrade pending: resume it with the original bundle. Run `ACTION=tools-plan` and then `ACTION=tools-apply` to install it.
- The rollback review for a standard instance is removed. No shipped client requested it, and its confirm never compared the target digests it recorded. `release-plan` for a standard instance answers `capability_unavailable`, and a standard rollback that carries `plan_token` answers `invalid_request`. A standard instance rolls back by direct confirmation with `EXPECTED_CURRENT`, as before. Feature reviews are unchanged.

## v0.65.2 — 2026-12-06

- A scheduled backup no longer refuses a reviewed deploy. Reviews of a feature activation, a feature rollback and a standard rollback bind `host_configuration_sha256` instead of the registry revision: a digest of the host registry without the journal revision, the update timestamps and the per-instance backup receipts. Any other registry change still answers `stale_plan` and names that key. A review made by the earlier tools answers `stale_plan` once: review again. Run `ACTION=tools-plan` and then `ACTION=tools-apply` to install it. See [Diagnose a stale release review](docs/guides/host-capabilities-troubleshooting.md#diagnose-a-stale-release-review).
- VM acceptance waits for the guest's diagnostic unit to end before the first package step: a fast boot let it end during a recovery takeover's installation, which the tooling refuses (`package_service_changed`). The feature acceptance scenario runs a real scheduled backup between a rollback review and its confirm; its CI job limit is 75 minutes.

## v0.65.1 — 2026-12-06

- A fresh successful feature deploy can remove up to eight copied private source-map keys. It keeps keys named by a canonical release or any remaining release manifest and keeps the batch when the inventory is incomplete. The response reports `release_retention.maps_removed`. An interruption can leave partial maps, and pruned lookups can return not-found. On feature hosts, run `ACTION=tools-plan` and then `ACTION=tools-apply` to let the next eligible deploy start draining the backlog. See [feature release retention](docs/guides/deployment-releases.md#feature-release-retention).
- Update the AWS SDK for Go v2 `config`, `credentials`, and `service/s3` modules to patch releases. No Foundry-Go API changes.

## v0.65.0 — 2026-12-04

- After a fresh successful feature deploy, the host can remove up to four of its oldest eligible release directories. It keeps the configured newest releases, payloads needed by managed readers, and releases whose eligibility it cannot prove. Declaration records, old publication records, copied source maps, artifacts and helper bundles stay on disk. On hosts with feature instances, run `ACTION=tools-plan` and then `ACTION=tools-apply`. The first successful deploy after the upgrade can start removing the backlog. Retention can hold the locks for up to its 15-second observation and rename budget, with filesystem latency still possible. Deletion runs after unlocking and an interruption can leave detached trees for an administrator. See [feature release retention](docs/guides/deployment-releases.md#feature-release-retention).

## v0.64.3 — 2026-12-03

- Root `ACTION=report` counts feature release directories and shared artifact leaves, including before the first selection, using the time left after ordinary report collection. Feature deploy review and replacement recovery silently record verified publication when possible. Releases without matching evidence count as unknown until a verified review writes or repairs their publication record. On hosts with feature instances, run `ACTION=tools-plan` and then `ACTION=tools-apply`.

## v0.64.2 — 2026-12-03

- Selected feature instances report boot and opener failures and closure freshness in root `ACTION=report` and `ACTION=status`. After a deploy commits, its response reports degraded health for a currently failed boot unit. Install the updated host tools with `ACTION=tools-plan` and `ACTION=tools-apply`.

## v0.64.1 — 2026-12-03

- Feature boot admission accepts enabled workload starts queued behind the coordinator after a reboot. Maintenance-held copies stay stopped while continuing copies can start. Restarting nginx leaves a serving feature instance and its routes alone. Before this release a feature instance stayed closed after a host reboot until the next deploy or restart, and an explicit nginx restart could close a serving instance. On hosts with feature instances, run `ACTION=tools-plan` and then `ACTION=tools-apply` to install the updated tools and units. Automatic boot startup takes effect at the next boot.

## v0.64.0 — 2026-12-02

- HTTP scopes can map framework failures to a generated one-field error DTO while preserving each source status. Opted-in endpoints can enforce `no-store`, and their manifest, OpenAPI responses and TypeScript error unions describe the same status/code pairs.
- Upgrade notes. Use keyed literals for `http.EndpointInfo` (adds `ErrorPresentation`) and `manifest.Operation` (adds `ErrorPresentation` and `ErrorVariants`). Existing positional literals for either type need updating. The existing opaque structs `manifest.Manifest`, `http.Middleware`, `http.Route`, `http.RouteRegistration`, `http.Router`, `http.Scope` and `idempotency.Result` gained private fields. `http.Response` replaced its private refresh-cookie callback. Framework-classified operation failures now retain their source in the result. For an invalid key, `idempotency.Operation.Run` still returns a `BadKey` error, false from `Committed()` and `Replayed()`, and empty encoded bytes. Its `FailureSource()` method now returns `BadKey, true`, so a reflection zero-value check returns false.

## v0.63.1 — 2026-12-02

- `testkit/websocket/plain.DialURL` dials a plain WebSocket route at an `http`, `https`, `ws` or `wss` URL, such as an application started by `testkit/application.RunHTTP`, and returns the same peer and first handshake response as `Host.Dial`; `plain.WithHTTPClient` supplies a client for TLS roots.
- VM acceptance: the guest seed re-executes the service manager before SSH starts. A re-execution in cloud-init's final stage that overlapped the first login's user-manager start left every login of that user hanging on Ubuntu 26.04 (systemd 259); a readiness failure now carries the guest's own SSH and session state from the serial console.

## v0.63.0 — 2026-12-02

- HTTP supports [typed plain WebSocket endpoints](docs/guides/websocket-plain.md) with typed HTTP admission before upgrade, renewable session deadlines, application-selected private close codes and per-listener connection ownership. Consumers that import only HTTP gain an indirect requirement on `github.com/coder/websocket` when they upgrade with `go get github.com/weiloon1234/Foundry-Go@latest`.

## v0.62.0 — 2026-12-02

- Upgrade notes. (1) Apply the host tools before the first deploy on this pin (`ACTION=tools-plan`, then
  `ACTION=tools-apply`): the tool generation stays 20 and the bundle changes; on an instance with custom
  services or host capabilities this order is required. (2) The deployment guide is split: an application
  document that names `deployment#recipe-storage-probe` writes `deployment-storage#recipe-storage-probe`
  (the full anchor map is the last entry of this release); `deployment-releases#recipe-upgrade-tools` is the
  tool upgrade recipe. (3) The tooling floor is generation 20 for hosts and clients. (4) On an instance with
  custom services or host capabilities: a request's file input (`_FILE` value, service-secret alias, release
  archive) that lies inside a directory the history cleanup manages, or that is spelled with `//` or
  non-normalised components, is refused before anything is staged; an operation id whose records were
  cleaned up is refused with `operation_identity` (use a new operation UUID); rollback by review needs the
  target release's published artifact trees and no longer a saved launch. (5) `ACTION=validate` prints no
  `Minimum deploy-tool generation` line and its JSON has no `minimum_generation` fields.
- Feature deployment requests reclaim unreferenced private intents, runtime resolutions and their
  environment and admission files. Status and root reports show the retained and reclaimable counts.
  Rollback review verifies the retained release's published artifacts independently of launch history.
  Cleanup first retires local operations and allows up to 32 attempts per bounded directory. Installed and loaded units and surviving
  trails retain their startup inputs, and an interrupted trail removal remains attributable to its instance.

- Deploy tools: the admission of a unit's start also removes the `/run` base (`/run/foundry/services/<instance>/<resolution>/<unit>`)
  of every older resolution that nothing names, at most 64 per start, so a unit that starts no longer
  keeps one base per deploy until the next boot. Only a unit's own start removes that unit's older bases;
  bases of units that do not start stay until the next boot. A base stays for the start's own and the selected
  resolution, for an origin of the unit in the retained record of the selected or previous resolution, and for
  any resolution a kept receipt, pin or view names. Nothing is removed when this Python cannot remove directory trees safely.
- Deploy tools: the floor for hosts and clients is generation 20 (the generation stays 20).
  A host below generation 20 is recreated and recovered from its backups; a client below generation 20
  pins a current framework release. The per-instance minimum-generation checks are removed (the
  stored `minimum_generation` field is kept, a new selection stores the protocol client floor, and only recovery compares the stored value, refusing an archive above the host tools generation with `host_upgrade_required`), and
  so is the `Minimum deploy-tool generation` line of `ACTION=validate` together with the
  `minimum_generation` fields of its JSON result. The `hello` response no longer carries
  `supported_protocols`, `archive_schema`, `inspection_schema` or `capabilities`. The container
  acceptance upgrade phase starts from the oldest published release at the floor (v0.56.0).
- Deploy tools: the operation records of a feature instance clean up after themselves (the generation stays 20).
  New reviews and operation requests reclaim the instance's operation journals, cleanup owners, trails under
  `/var/lib/foundry/feature-operations`, staging under `/opt/foundry/<instance>/operations` and operation pins under
  `/run/foundry/runtime-pins/operations` older than its newest 50 finished operations, at most 32 attempts each against journals, owners
  and review trails per pass under a shared 15-second deadline. A cached review returns before its own pass.
  The selected operation, the last attempt, the requested
  operation, the operation a recovery came from and every unfinished or unreadable record are kept; a trail that
  the pass cannot prove belongs to the instance (the host's trail directory is shared) is never touched; the
  releases of removed journals are recorded in the selection history first. Validation permits of removed
  operations are reaped like those of finished ones. The 1024 bound refusals give the count and any cleanup
  reason recorded by the issuing process, and `admission_use` reports `used` (kept) and `reclaimable` (removable) records
  from the same classifier. An operation UUID with a finished release record whose live trail has retired is
  refused with `operation_identity`. `operations.clean_staging` removes sealed trees and refuses a link. A host
  takes this with `ACTION=tools-plan` and `ACTION=tools-apply`.
- Fix: a completed shutdown that exceeded its budget reports `fault.Timeout` also when a cleanup hook
  returned its own error (for example a database close that observed the expired deadline).
- Documentation: the deployment and host-capabilities guides are split into task files.
  `deployment.md` (deploy, status, logs, maintenance, server shell, host report) and
  `host-capabilities.md` (task table only) are the two entry pages; each names the file for every task.
  Every anchor keeps its id in the new files. Applications whose documents name
  `deployment#recipe-storage-probe` write `deployment-storage#recipe-storage-probe`. Anchor map
  (old fragment, then the file that holds it now; a fragment not listed stays in its file):
  `deployment`: `recipe-storage-probe`, `r2-attachments` in `deployment-storage`;
  `large-upload-ingress`, `parameterized-upload-routes`, `provision-the-upload-filesystems` in `deployment-uploads`;
  `container-acceptance`, `vm-acceptance`, `bundle-interfaces` in `deployment-acceptance`;
  `tool-protocol-and-upgrades`, `release-lifecycle-and-configuration` in `deployment-releases`;
  `validate-declarations-offline`, `application-input-and-identity`, `process-topology` in `deployment-declarations`;
  `bootstrap-prompts-and-secrets`, `credential-replacement` in `deployment-credentials`;
  `host-layout-and-registry`, `postgresql-redis-and-foreign-services`, `service-capacity`, `cloudflare-and-certificates` in `deployment-host-services`;
  `backups`, `repository-credential-custody`, `pitr-and-restore-drills` in `deployment-backups`;
  `recovering-onto-a-replacement-host` in `deployment-recovery`;
  `agent-entry`, `recipe-deploy`, `invocation`, `journal-logs`, `migration-status`, `server-shell`, `host-report` stay in `deployment`.
  `host-capabilities`: `recipe-preview`, `capabilities-and-limitations`, `operator-commands`, `recipe-host`,
  `host-preparation-and-operations`, `maintenance-holds-and-shared-application-state` in `host-capabilities-operations`;
  `recover-a-closed-health-failure`, `diagnose-a-runtime-helper-refusal`, `start-receipts-and-their-cleanup` in `host-capabilities-troubleshooting`;
  `backup-and-replacement-host-recovery`, `back-up-and-recover-numbered-copies` in `host-capabilities-recovery`;
  `recipe-declarations`, `declaration-ownership`, `worked-example-app-with-an-authenticated-media-relay`, `recipe-bindings`, `load-bindings-in-the-application` in `host-capabilities-declarations`;
  `topology-field-reference`, `profile-field-reference` in `host-capabilities-reference`;
  `outbound-proxy-protocol`, `managed-cloudflare-dns`, `external-dns-and-docker-host-nat`, `one-public-port-per-copy` in `host-capabilities-public-listeners`;
  `recipe-unix-sockets`, `unix-socket-listeners`, `loopback-confined-roles-and-wildcard-private-listeners` in `host-capabilities-private-listeners`;
  `secret-configuration-templates`, `obs-config-tree`, `mediamtx-style-yaml`, `release-carried-artifacts` in `host-capabilities-service-files`;
  `numbered-copies`, `select-and-inspect-numbered-copies`, `roll-back-a-release-with-removed-copies`, `numbered-copy-consumers`, `copy-scoped-secrets`, `lists-of-placed-copies` in `host-capabilities-copies`;
  `shared-file-directories`, `scheduler-to-obs-example`, `enforced-limits-and-access`, `lifetime-reports-and-cleanup` in `host-capabilities-shared-directories`;
  `rehearse-locally` in `host-capabilities-rehearsal`; `agent-entry` stays in `host-capabilities`.

## v0.61.0 — 2026-12-02

- Breaking: the built-in validation message `validation.after_or_equal_now` is removed. The rule
  that produced it, `validation.AfterOrEqualNow`, was retired earlier and no rule produces the key, so
  `validation.MessageDefinitions()` no longer lists it. A catalogue that still carries the key is
  refused at load as an unknown message key. Fix: delete `after_or_equal_now` from every locale's
  `validation.json` (the Starter keeps them at `lang/shared/<locale>/validation.json`), run
  `foundry generate`, and rebuild the client.
- Comments: doc comments that named options under spellings that do not exist (`WithBodyLimit`,
  `WithActorMiddleware`, `WithDocumentation`, `WithPermanentLinks`, `WithIgnoredParameters`,
  `WithValidation`) name the functions (`BodyLimit`, `ActorMiddleware`, `Documentation`,
  `PermanentLinks`, `IgnoredParameters`, `http.ValidateInput`). The note on the server's body limit
  setting is one of them, so regenerating an application's settings updates that note. No API or
  behaviour changes.

## v0.60.1 — 2026-12-02

- Deploy tools (tools generation 20): a feature unit's start removes the admission receipt, runtime
  pin and prepared view of every earlier start whose executor is proven gone, and issuing a validation
  permit removes the permits of finished operations, so repeated restarts keep a unit within the 64-receipt,
  32-view and 128-permit bounds. Deploy, rollback, restart, configuration change and
  recovery activation check those bounds before anything is stopped and refuse with
  `admission_retained`, `service_preparation_retained` or `admission_journal`, naming the unit and
  the bound. `ACTION=status` of a feature instance returns `admission_use`; a root host report adds it
  and the problem `admission_use_high` at three quarters of a bound. The bundle's digest changes:
  apply it with `ACTION=tools-plan` and `ACTION=tools-apply` before the first deploy with a pin that carries it.
  A host that already refuses at a bound recovers with `tools-apply`, `reconcile` when the last attempt
  needs it, and a whole-instance deploy or rollback. The guide
  [host capabilities](docs/guides/host-capabilities-troubleshooting.md#start-receipts-and-their-cleanup) describes the bounds.
- Documents: the guides, the root and tool READMEs and the ORM README were audited sentence by sentence
  against the code. About forty statements the code contradicts are corrected, among them API names in
  prose (`http.Documentation`, `http.BodyExample`, `http.ResponseExample`, `RelativeRouteURL`,
  `RelativeEndpointURL`, `SignedAuthenticated`, `orm.SetNull`, `orm.ContainsDocument`,
  `orm.ContainedByDocument`), the status of a request cancelled during validation (503), the mail driver
  list, the workflow member limit and the operations a feature instance refuses. Wording that described
  history or plans states the present fact. Records of past acceptance runs, measurements without a
  reproducing command and pointers to evidence that left the repository are removed; kept measurements
  carry their command, conditions and date. No API or behaviour changes.

## v0.60.0 — 2026-12-01

- Breaking: `websocket.ClusterConfig.ExcludeRemoteConnections` is removed. `ExceptConnection` and
  `RelayToOthers` always carry the excluded connection in the fan-out envelope, so one rule covers a
  connection of this instance and of another; the rolling-upgrade switch and the local echo exclusion it
  guarded are gone, and the generated `cluster.exclude_remote_connections` setting key goes with it.
  Every release since v0.1.0 reads the envelope member, so a rolling deploy from any of them is unaffected.
  Consumer migration: delete the field from a `ClusterConfig` literal and regenerate the application's
  settings.
- Removed the one-time codemod `tools/accessmigrate` (every application already requires the access rule).
- Removed the frozen client-contract captures `datatable-baseline` and `native-cursor-contracts` from the
  consumer fixture.
- Deploy tools (generation 20, unchanged): removed three unused service templates, capability probes
  whose condition is constant in a shipped bundle and an unused network test fixture. The bundle's digest
  changes, so `ACTION=tools-plan` on an existing host shows a same-generation tools update listing the
  three removed templates; apply it with `ACTION=tools-apply` after reading the plan. A release manifest
  whose schema does not match the instance profile is refused with a message that says so.
- Deploy documents state the current generation (20) and current behaviour; examples use `production`.
- Dependencies: `aws-sdk-go-v2/config` 1.33.21, `credentials` 1.21.3, `service/s3` 1.116.0,
  `golang.org/x/net` 0.63.0; CI uses `actions/setup-go` 7.1.0; the type-check toolchain uses
  `@types/react` 19.3.3 and `vue` 3.5.46. `go-redis/v9` stays at 9.22.0: 9.23.0 makes every package
  that reaches the Redis client compile about 1,460 more functions, which the footprint budgets refuse.
- Removed the one-time Go-way comparison tools (`tools/goway_compare.py`, `goway_synthetic.py`,
  `goway_catalogue.py` and their tests), the compile-fail mapping sheet, six evidence TSV files and the
  retired consumer compile-fail originals (160 `invalid.go.txt` inputs and their list); the frozen
  captures stay as the golden corpus of the data layer.
- Documentation: removed the dated review, audit, acceptance and handoff reports (the `docs/evidence`
  records except the one certification result deploy code names, the September 2026 reports and
  `docs/guides/goway-final-measurements.md`, the three audits in `docs/`, the Go-way data-layer
  blueprint) and the dated release narratives from the master blueprint and `docs/compatibility.md`.
  The deploy seam documents under `tools/deploy/tests` stay. They remain in git history; tag `v0.59.1` is the last tree that carries them.

## v0.59.1 — 2026-12-01

- Breaking for clients generated with v0.59.0: the twelve realtime runtime types that v0.59.0 exported
  without a prefix carry the `Realtime` prefix: `FollowOptions` is `RealtimeFollowOptions`,
  `ResumableEventHandler` is `RealtimeResumableEventHandler`, `ResumableEventInfo` is
  `RealtimeResumableEventInfo`, `ResumableHandle` is `RealtimeResumableHandle`,
  `ResumableSubscribeOptions` is `RealtimeResumableSubscribeOptions`, `ResumableSubscribeResult` is
  `RealtimeResumableSubscribeResult`, `ResumePosition` is `RealtimeResumePosition`, `SettleOptions` is
  `RealtimeSettleOptions`, `SubscribeResult` is `RealtimeSubscribeResult`, `SubscriptionStatus` is
  `RealtimeSubscriptionStatus`, `SyncToken` is `RealtimeSyncToken` and `UnsyncedReason` is
  `RealtimeUnsyncedReason`. A reserved runtime name renames an application's own type of that name, so
  an enum `SubscriptionStatus` became `Enums_SubscriptionStatus` under v0.59.0. A test now requires every
  export of the realtime runtime to contain `Realtime`. Manifest version 14 and protocol 2 are unchanged.
  Consumer migration: regenerate the client; code that imported one of the twelve names uses the prefixed
  name; an application type that v0.59.0 renamed returns to its own name.

## v0.59.0 — 2026-12-01

- Breaking: realtime protocol 2 replaces protocol 1 for every application with realtime channels.
  `websocket.ProtocolVersion` is 2 and `websocket.Subprotocol` is `foundry.v2`; a frame with `v: 1` gets
  `unsupported_version` and an upgrade that does not offer `foundry.v2` gets 400. A browser tab holding a
  bundle generated for protocol 1 cannot connect until it reloads the regenerated bundle. The recorded
  conversation is `websocket/testdata/protocol-v2.json`; `protocol-v1.json` is removed.
- Resumable subscriptions, bounded by retention: a channel that declares `WithReplay` keeps history per scope
  (a room, or the whole channel), and `subscribe` may carry `resume`, the id of the last event of the scope
  the client processed. `subscribed` always carries `status` (`fresh`, `resumed` or `resync`) and, on a
  channel with history, `head`; a `resync` frame tells an established subscription that continuity cannot be
  proven. `resumed` is answered only when the id is retained, no broadcast followed it for a room, the replay
  fits the connection's budgets and the handoff to live frames verifies; every other case answers `resync`
  with one counted reason (`Snapshot` and `ChannelSnapshot` gain `Resumed`, `ResumeReplayed`, `Resyncs`,
  `HistoryEvictions` and `ScopeRepairs`). A scope that retains no event answers `resync`. Recovery ends at the
  retention bounds, at a local hub restart and when Redis history is lost or replaced.
- For a channel with history on Redis, appending to history and publishing the live envelope is one script
  call, so an unknown outcome did both or neither; a hub checks a per-scope chain and pushes `resync` on a lost
  frame, an incarnation change or, with `RetainConnectionsOnGap`, a stream loss (otherwise a stream loss closes
  the connections with 1013). A Redis restart, `SCRIPT FLUSH` and a release that changes
  the websocket script each make every resume answer `resync` once.
- Breaking: manifest version 14 carries realtime protocol 2 (`responses.resync`, `subscription_statuses`);
  version 13 and version 14 readers reject each other's manifests.
- Breaking: the generated TypeScript `subscribe()` resolves `{ status, members }` (a channel without history)
  or `{ status, head, members }` (a channel with history) instead of the members array. `SubscribeOptions` is
  `{ signal }`; `replay` and `resume` exist only on channels with history and are a compile error elsewhere.
  An event handler of a channel with history returns a promise. New: `followRealtime`, `ResumePosition`,
  `SyncToken`, `ResumableHandle`, `Realtime.closed`, and `position`, `isSynced`, `syncToken`, `settled`,
  `synced` and `onUnsynced` on a history handle.
- Breaking: `websocket.ClusterBackend.WebSocketPublish` replaces `WebSocketAppend`; `WebSocketHistory` takes a
  `HistoryRequest` and returns a `HistoryResult`; `websocket.NewClusterKey` takes a `history` flag;
  `websocket.NotApplied` marks an adapter refusal as definite. A replay that does not fit the connection's
  budgets answers `resync` instead of disconnecting the consumer, and room replay no longer filters one
  channel-wide bucket.
- Breaking: `websocket.Config` and `websocket.ClusterConfig` gain `MaxHistoryScopes` and `MaxHistoryBytes`, and
  zero is out of range: a configuration composed as a struct literal must set both, while one that starts from
  `DefaultConfig` or `DefaultClusterConfig` (and a configured application) is unaffected.
- New settings `MaxHistoryScopes` (default 1,024) and `MaxHistoryBytes` (default 256 MiB) on `websocket.Config`
  and `websocket.ClusterConfig`, with generated keys `realtime.config.max_history_*` and `cluster.max_history_*`.
  Construction refuses a registry whose history worst case exceeds `MaxHistoryBytes`, naming the channel and
  the ways out; this replaces the fixed 256 MiB check of the local hub.
- Redis: a namespace whose registry has a channel with history uses layout 2 (per-scope keys, an `epoch` key,
  a `layout` metadata field) and needs Redis 7 and `publish` on the fan-out channel; no new ACL command, tool
  generation or re-render is needed. Layout 2 and the previous layout refuse each other without writing (the new
  release reports `PolicyConflict` naming the layout; the previous release fails its calls with `fault.Invalid`, message `stored Redis WebSocket state is corrupt`, though nothing is corrupt: do not repair it). A namespace without such a channel keeps its Redis state and commands.
- Consumer migration: regenerate the client and reload open tabs; replace `Version: 1` frames in tests with
  `websocket.ProtocolVersion`; read `subscribe()` as a result object, remove `replay` on channels without
  history and make handlers of channels with history return an idempotent promise that covers their work;
  replace a hand-written reconnect loop with `followRealtime` (or `syncToken()` then `synced(token)` around the
  load, which must reflect at least `head`). An application without a channel with history needs nothing
  else. An application with one sets the history limits when the construction error asks for it, checks
  Redis 7 and the `publish` grant, and deploys under a new realtime namespace or after the old metadata expires;
  an application that adds its first such channel follows the same cutover. See
  [compatibility](docs/compatibility.md#resumable-realtime-subscriptions--protocol-2-manifest-14).

## v0.58.0 — 2026-11-30

- Breaking: guarded route registration refuses `http.Scopes(...)` on every method of a session guard
  (credentials that carry no scope grants): `http.AllOf(http.Scopes(...))` and any `http.AnyOf`
  alternative with scopes, because a session guard's credentials never carry access scopes and the
  requirement can never be met at run time. The refusal is located as
  `METHOD pattern (id): invalid: http.Scopes(...) is for a guard whose credentials carry scopes: this guard's sessions carry none, name http.Permissions(...) or use binding.AnyActor()`.
  Token guards, permission-only rules, and `binding.AnyActor()` are unchanged.
- Consumer migration: a route on a session guard drops `http.Scopes(...)` and names
  `http.Permissions(...)` or `binding.AnyActor()`.

## v0.57.0 — 2026-11-30

- Breaking: private realtime channel registration (`websocket.Private`, `websocket.OwnedRooms`, and
  `notifications.DefineRealtime`) now enforces token scope ceilings. Registration refuses: a private
  channel of a token guard that names no scope (`a private channel of a token guard is open to a
  token of any scope: name the scope with .WithAccessScopes(...)`); `.WithAccessScopes(...)` with an
  empty set; `.WithAccessScopes(...)` on a public channel; and `.WithAccessScopes(...)` on a session
  guard whose credentials carry no scopes. Scoped private channels enforce `auth.Guard.RequireScopes`
  on subscribe and every periodic authorization refresh, refusing tokens and handshake tickets lacking
  a required scope with `forbidden`.
- `websocket.ChannelInfo` and **manifest version 13** add sorted `required_scopes`
  (`json:"required_scopes,omitempty"`) on realtime channels, carried through `websocket.DescribeClient`,
  manifest normalization/bounds and generated TypeScript runtime types. Manifest version advances
  from 12 to 13; version 12 and version 13 readers reject each other's manifests.
- Consumer migration: a `websocket.Private`, `websocket.OwnedRooms` or
  `notifications.DefineRealtime` channel on a token guard adds `.WithAccessScopes(...)` with the guard's
  scope that its ticket route names, and regenerate the client with `contracts:export`.
- Added `openapi.JSONSchema(ctx, schema, catalog)` to render one `contract.Schema` as a standalone Draft 2020-12 JSON Schema document (`$schema`, root schema members at top level, and reachable referenced types under `$defs` with `#/$defs/<name>` references) using the shared OpenAPI schema renderer and `internal/contractname` naming, without building a full client manifest or embedding catalogue message definitions.
- Shared `label-untranslated` validation (`internal/contractlabel`) between `contract/manifest` and `openapi.JSONSchema` so declared DTO label and help keys produce identical findings while accepting a nil catalogue for label-free schemas.

## v0.56.1 — 2026-11-30

- The host report ran its `migrate:status` probe under the 1-second local-check timeout and its `maintenance:status` probe with no per-probe cap inside the 15-second report budget, so a slower console start failed `migration_status_unavailable` without naming the timeout or let `maintenance:status` consume the whole report budget.
- `tools/deploy/lib/release.py` defines `MIGRATION_REPORT_TIMEOUT = 5.0` seconds, and `tools/deploy/lib/report.py` passes `min(MIGRATION_REPORT_TIMEOUT, remaining report budget)` to both `migrate:status` and `maintenance:status` while keeping `CHECK_TIMEOUT` (1 second) and every other probe unchanged.
- When the report's migration probe exceeds its limit (`CommandTimeout`), `migration_status_unavailable` reports `The probe exceeded its 5-second limit. Run ACTION=migrate-status to see how long the command takes.`; other failures keep `Run ACTION=migrate-status to see why.`, and the report still carries no application text.
- `ACTION=migrate-status` includes rounded `seconds` on readable responses as well as failures, includes `report_limit_seconds` in both, and adds `"exceeds_report_limit": true` on readable responses whose duration exceeds the report limit while still exiting zero.
- Tool generation remains 20 (same-generation bundle update); update installed hosts with `ACTION=tools-plan` then `ACTION=tools-apply`.

## v0.56.0 — 2026-11-30

- Breaking: guarded route registration refuses a named rule that has a conjunction naming no scope
  on a POST, PUT, PATCH or DELETE route of a token guard (credentials that carry scope grants):
  `http.AllOf(http.Permissions(...))`, and an `http.AnyOf` with one permission-only alternative,
  because a token's scopes are its ceiling and a permission belongs to the actor, so a token issued
  with only a read scope could write. The refusal is located as
  `METHOD pattern (id): invalid: http.Permissions(...) without http.Scopes(...) opens a state-changing route to a token of any scope: name a scope in the rule, and in every http.AnyOf alternative`.
  GET and HEAD routes, session guards, the framework-owned datatable query, export ticket and
  download routes, `binding.AnyActor()` and `binding.AnyActorSigningOut()` are unchanged.
- Consumer migration: a POST, PUT, PATCH or DELETE route of a token guard whose rule names only
  permissions adds `http.Scopes(...)` with the guard's scope that fits, in every `http.AnyOf`
  alternative.
- Deployment tools add `ACTION=migrate-status` (server action `migrate-status`) to run the
  current release's `artisan migrate:status --database primary` as the instance user with a fixed
  90-second timeout and no `CONFIRM`. It does not change any release, state, journal attempt, lock,
  or service, and on feature instances writes only the same idempotent console binding descriptor
  as the report's probe. Readable status prints JSON with `available: true`,
  `pending`, and per-target `schema`, `applied` and `pending` counts, and `disabled_pending`; unavailable
  status prints `available: false` with a closed `reason`, the tool's `code` and `detail`, elapsed
  `seconds`, `exit_code` when the command ran, bounded 8 KiB tails of `stderr` and `stdout`
  (on non-zero exit or invalid output; decoded leniently with control characters other than newline
  and tab removed), and bounded per-target reconciliation `problems` and unexpected-state
  `migrations` (at most 64 entries total across both, each at most 1 KiB), and exits non-zero.
- Host reports keep omitting application output and logs, and their `migration_status_unavailable`
  problem carries the fixed `detail` `Run ACTION=migrate-status to see why.`.
- Deploy tool generation advances to 20 while `minimum_host_generation` and `minimum_client_generation`
  stay at 19. Upgrade generation-19 hosts once with `ACTION=tools-plan` and `ACTION=tools-apply`; when a
  generation-20 client invokes an action unknown to a generation-19 host, it reports
  `host_upgrade_required` naming those commands.

## v0.55.0 — 2026-11-30

- Breaking: guarded route registration refuses `AnyActor()` on POST, PUT, PATCH and DELETE of a
  token guard (credentials that carry scope grants), preserving token scope ceilings.
  A session guard carries no scope grants, keeps `AnyActor()` on every method and
  refuses `AnyActorSigningOut()`. Framework-owned datatable queries and export
  tickets retain open read access. `GuardBinding.AnyActorSigningOut()` admits every
  authenticated actor for a route that only ends the caller's own session; every
  method other than POST, PUT, PATCH and DELETE, and the datatable read and export
  routes, refuse that rule and use `AnyActor()` for open reads.
- Consumer migration: token-guard logout routes change `AnyActor()` to
  `AnyActorSigningOut()`; any other token-guard POST, PUT, PATCH or DELETE route
  declared with `AnyActor()` names a scope
  with `http.AllOf(http.Scopes(...))`.
- Application `docs check` and `docs render` refuse a `doc-example` source region that no document binds, with
  `doc-example-unbound` at the opening marker. The scan reads only the bindable source files of the
  application's binding roots, at most 4096 files and 8 MiB of each, and parses only a file whose text contains
  `doc-example:`. The framework's own documents keep their policy.
- Behaviour change: an application can no longer bind a source file below a `vendor`, `build` or `generated`
  directory or below a directory whose name starts with `.`, besides the `node_modules`, `dist`, `testdata`,
  `deploy` and `config` directories it already could not bind. The refusal says what the directory holds. The
  unbound-region scan skips the same directories.
- Contract export and `--check` refuse a label or help key that no enabled locale can render, with
  `label-untranslated` findings. A key counts as translated in a locale when the locale or a supported parent
  has a template; a fallback in another language does not count. A finding names at most three uses of the key
  and counts the rest, and says whether the key is undeclared, needs parameters or lacks a template in a
  locale. Label keys with no catalogue, or no enabled locale, in the contract sources are refused with one
  finding that counts the keys and names three of them.

## v0.54.0 — 2026-11-29

- Breaking (gate): `go tool foundry docs check` refuses prose that describes the moment of
  writing, with the new rule `doc-present-state`. In the prose of an application's active
  documents (`AGENTS.md` and `.claude/skills`; not fenced blocks, code spans, link
  destinations, HTML comments or front matter) each use of `today`, `currently`,
  `at present`, `right now`, `so far`, `for now`, `at the moment`, `as of now`, `newest`,
  `most recent` or `most recently` is a finding, matched without regard to case on word
  boundaries. Such a sentence ("the last entry today") became false when the code changed and
  the block beside it was re-rendered, and nothing noticed. There is no exemption syntax:
  rephrase the sentence to say what to do, or bind the fact to its source with a
  `compiled-source` block.
  `docs render` (without `--check`) writes nothing, and `docs bindings` fails, while such a
  finding exists, as for the neighbouring binding findings. A word joined by a hyphen to
  another word (`newest-first`) is a compound and does not match; a non-breaking space or
  `&nbsp;` inside a phrase counts as a space.
  The framework's own guides are not checked for it.
- `foundry models check` and the migrations guide now say how to clear "a SQL statement is
  built at run time": rewrite the statement as a literal constant byte-identical to what the
  code built; the migration's checksum does not change.

## v0.53.0 — 2026-11-26

- Breaking: a guarded route's access rule is a required argument, and a guarded
  declaration has one spelling: it starts from a `GuardBinding`. `http.Authenticated`,
  `http.RouteAuthenticated` (a raw route), `http.TicketAuthenticated` and
  `pagination.Authenticated` take an `http.AccessRule` (`http.AllOf(http.Scopes(...),
  http.Permissions(...))`, `http.AnyOf(...)` or the open case `binding.AnyActor()`), and
  `ConfigureAuthenticated`, `ConfigureAuthenticatedRoute` and `pagination.ConfigureAuthenticated`
  accept actor middleware only. The guard-taking constructors are removed:
  `http.RequireAuthentication` becomes `http.BindGuard` once and `http.Authenticated`,
  `http.RequireRouteAuthentication` becomes `http.RouteAuthenticated`,
  `http.OptionalAuthentication` becomes `http.OptionallyAuthenticated` and
  `http.OptionalRouteAuthentication` becomes `http.RouteOptionallyAuthenticated`.
  Forgetting the rule does not compile (`not enough arguments in call to http.Authenticated`),
  and the old flat spelling says `type RequirementOption[User] of http.Scopes(...) does not
  match inferred type AccessRule[User]`; the authentication guide quotes both in full and a
  test keeps the quotation equal to the compiler's output.
  `datatable.ReadAccess` and `ExportAccess` take the same rule, `datatable.Routes` requires
  `ReadAccess` (and `ExportAccess` for an exportable table, a refusal that names the table),
  and the webhook and outbound capture `Routes` take one rule. `http.GuardOption`,
  `datatable.RouteOption` and the four constructors above are retired
  (`datatable.ReadOption` and `ExportOption` replace the second). A nil or zero rule is
  refused when the route registers, naming the route's method, pattern and ID. Manifests,
  wire formats and stored data are unchanged.
  `http.TicketAuthenticated(e, b, redeemer, rule, options...)` and
  `pagination.Authenticated(p, b, rule, options...)` gain the rule argument after the
  binding and redeemer.
  Fix: run `go run github.com/weiloon1234/Foundry-Go/tools/accessmigrate@<release> --dir . ./...`
  while the application is still on the previous release, then repin; it also converts a variable or helper holding `[]http.GuardOption[M]`,
  and the compatibility policy lists what it
  rewrites and, for each shape it leaves for a decision, the recipe.
- Breaking (startup): a telemetry configuration whose `Alerts.Thresholds.AuthFailures` is
  above half of the collector's `MaxEvents` is refused at startup (and by `telemetry.New`)
  instead of building an authentication burst rule that can never fire: a capture holds at
  most `MaxEvents/2` security issues. The refusal applies whenever a threshold is supplied,
  including when the alert policy is disabled or its rules omit the burst rule. `MaxEvents` 1
  holds none, so a supplied `AuthFailures` (at least 1) needs `MaxEvents` of at least 2. `telemetry.Config.ValidateWith(collector)` is the one
  check. Fix: lower `features.telemetry.config.alerts.thresholds.auth_failures` or raise
  `features.telemetry.collector.max_events` (the error names `AuthFailures` and `MaxEvents`).
- Breaking (gate): an application whose constraint rejects a case of its enum fails
  `foundry models check` at the next pin. Fix: declare `values=` on the field and run
  `foundry generate` (no database change), or add a new migration that writes the
  constraint again. A migration function that no list
  registers is a `[migration-unregistered]` finding at the same pin; add it to the list. A constraint
  written in a form the rule does not read is a finding until a new migration writes it
  with tests that compare the column with literals. Nothing changes for constraints that
  reject no case.
- Breaking (gate): `foundry docs check` binds an application's own documents to the application's own
  code. In `AGENTS.md` and `.claude/skills` Markdown every `go`, `typescript` and `tsx`
  fence must carry a `<!-- compiled-source: path#region -->` directive and equal that
  region; the closed fence-tag list, the no-indented-code rule and the shape limits
  apply. Go sources are bindable under `internal/`, `cmd/` and `examples/`, TypeScript
  and TSX under `web/` and `client/tests/`; generated files, `*.d.ts`, `node_modules`,
  `dist`, `testdata`, `deploy`, `config`, nested modules, symlinks, `.env*` and
  TypeScript files with `@ts-nocheck` are refused (names compare without regard to case),
  and a test file (`_test.go`, `*.test.ts(x)`, `*.spec.ts(x)`, TypeScript below a `tests`
  directory) only from the `testing` skill. A Go source must belong to a
  package of the module (one offline `go list -find` per run, only when a document binds
  Go). A skill's app-owned `worked-example` region holds a bound block with a line of code,
  or exactly the explicit statement that the application has no such code with a `Foundry guides:` recipe
  reference; an empty or vague region is a `doc-worked-example` finding. TSX regions
  wrap whole declarations; a marker inside JSX is refused. New commands:
  `foundry docs render [--check] [--dir .]` writes the bound blocks and nothing else
  (all or nothing: any other binding finding, or a target that cannot be written, stops
  it before a file changes), and `foundry docs bindings --language go|typescript` lists
  the bound sources, one module-relative path per line, for the application's TypeScript
  convention test, and exits non-zero with the findings when a document has one. A finding
  raised for an application points at the application recipe of the tooling guide, and a
  failed `go list` prints the first line of its message.
  Fix: after repinning, run `go tool foundry docs render --check --dir .`, bind or retag
  each block it lists, then `go tool foundry docs render --dir .`; see
  [the compatibility policy](docs/compatibility.md#application-documents).
- Breaking (gate): `go tool foundry docs check` refuses the qualified spelling of
  every ledger name in an application's `AGENTS.md` and `.claude/skills` Markdown, so
  a document that still writes `orm.TextEq` or `datatable.DefineColumn` fails at the
  next pin. Fix: write the replacement the diagnostic prints (`orm.TextEq is retired; use
  orm.Eq.`). Application code that compiled is unaffected. In the framework's own
  strict documents a bare retired name is refused only when no current top-level
  export of any importable package has that name, even an unrelated package: a bare
  word cannot be attributed to a package (decided from the recorded inventory, one rule
  for every entry; a method or field of that name does not count).
- Breaking (gate): `go tool foundry docs check` refuses a `Foundry guides:` declaration
  that names `orm-migration`, because the migration page is removed. Fix: after
  repinning, retarget the declaration (in `foundry-model` and `foundry-upgrade` skills
  and any other) to a current task guide such as `model-declarations`.
- Breaking (gate): `go tool foundry docs check` now reads each active document (`AGENTS.md` files
  and `.claude/skills` Markdown) with the shared Goldmark v1.8.7 CommonMark reader
  (MIT licence). An application's `go.mod` gains `github.com/yuin/goldmark v1.8.7` as an
  indirect requirement through the `foundry` tool; run `go mod tidy` after repinning.
  Compared with v0.52.0 an application sees these changes; after repinning, run
  `go tool foundry docs check`, which prints every refusal with its line:
  - A document is refused, with its line number, when it is over 512 KiB, has a
    line over 16 KiB, has a line opening with more than 16 quote or list markers, or
    uses CR-only line endings. A path component starting with `.env` or a symlink is
    refused unread, and reads are confined to the application directory and to
    regular files.
  - An HTML comment with no closing `-->` is refused, with the line it opens on,
    instead of hiding the rest of the document.
  - Retired names inside HTML comments are no longer reported; text after a comment
    on the same line is still checked.
  - Fences inside quotes and list items are real fences, so a TypeScript or
    JavaScript fence there is skipped like a top-level one; indented blocks are
    checked as code, not prose; inline code spans pair as CommonMark pairs them.
  - `Foundry guides:` declarations are read from paragraph text, including list
    items and quotes, and no longer from indented or raw HTML blocks.
  - Diagnostics have new wording (`name is retired; use replacement.`) and report
    recorded replacements; replacement metadata adds no retirement-name, arity or
    chain rule. The retirement diagnostic's heading is now
    `documentation retirement check failed` (it was `operation failed`).
- Breaking (output): every finding of a compiler-independent check prints one finding shape,
  `path:line:col: [rule] subject: problem; fix. Foundry guide: <guide>#<anchor>`,
  and in an application also `(skill: name)` for each skill that declares that
  token in a `Foundry guides:` line. It covers `foundry routes check`,
  `models check`, `lint --no-raw` (which now names the symbol and column),
  `generate --check` (one line per stale file, then one `scope:` line) and `generate` declaration errors (including a name that collides with handwritten code),
  `docs check` and the framework's `make docs-check`. `:0` is never printed. Rule IDs
  are stable and listed in the developer tooling guide; the framework's docs check
  fails when a rule names a missing guide anchor. Fix: update any parser of the old
  per-check output (the exit codes are unchanged); see
  the compatibility policy.
- `foundry models check` evaluates each enum column's live `CHECK` constraints against
  its enum, without a database: for every case of the `//foundry:enum` behind a model
  field (or `value.Nullable`, `value.JSON`, slice or array of one) it evaluates each
  constraint that mentions the column with the column set to that case, in three-valued
  logic. It decides `=`, `<>`, `IN`, `NOT IN`, `= ANY (ARRAY[...])` and `<> ALL (ARRAY[...])`
  (hand-written and in the `pg_dump` form), `BETWEEN` and the ordering operators on
  integer enums, `IS NULL`, `IS TRUE`, `NOT`, `AND`, `OR`, `CASE` and, for a collection
  column, `<@ '[...]'::jsonb`, `jsonb_typeof`, `jsonb_array_length` and equality with a
  JSON array. A part of the expression that does not mention the column neither proves nor
  refutes, including a comparison with another plain column (the rule evaluates one column
  at a time and does not follow constraints across columns). The rule fails closed: a test of the column it does not evaluate (a regular
  expression, `LIKE`, `SIMILAR TO`, a function on the column, a domain or database enum type, a `DO` block that names it, `search_path`
  changes, `LIKE`/`INHERITS` table copies) is a finding that names the sub-expression and
  says it cannot be read, never silence. Tables are identified by schema and name and
  quoted names keep their case. A case a constraint rejects is a one-line `[enum-list]`
  finding at the case that names the table, column, constraint (an unnamed one is
  described by its file and line and dropped by PostgreSQL's default name, which the
  finding prints), the migration that last wrote it, and two alternatives: a new
  migration that re-declares the constraint with the printed list, or `values=` on the
  field plus `foundry generate`. A `DROP CONSTRAINT` removes an unnamed constraint only
  under that exact default name. SQL's three values are kept apart (a `CASE` with no
  `ELSE`, `NULL` and a comparison with it are NULL, which a CHECK passes), casts count only
  when they cannot change the value (`::text` on a text enum, an integer type on an integer
  enum, `::jsonb`), a collection is storable when some array holding the case passes, a
  `citext` column, and a `NOT ENFORCED` constraint are not read as lists, and
  `models check` says how many enum columns it compared. A literal the
  database admits that is not a case and a run-time-built migration that names a model
  table are findings too. A column that holds fewer cases declares them with the new tag
  option `values=Case|Case`, and the constraints must then reject every other case. A migration function
  that no list registers is a `[migration-unregistered]` finding; a function that builds
  its definition in a local and returns it counts as a migration, and a reference to a
  migration function as a value counts as registering it. The migrations guide teaches
  both; the consumer fixture's `enumlists` package is the positive case.
- Retired-names ledger completeness: `make generate` records the exported API of
  the importable packages (`internal/retirement/exported-surface.txt`; an alias lists
  the members of its target), and `make generate-check` refuses any identifier removed
  or changed in kind since the previous release (`internal/retirement/release/`) that
  has no ledger entry; ledger entries cannot disappear. Every entry states
  `replacement` or `noReplacement: true`. The ledger gains 354 removed names that
  earlier releases left unrecorded (it holds 758 with the 398 of v0.52.0 and the 6 of the
  access-rule change): 295 `database/orm` names (the
  per-kind operators, assignments, adapters and audit functions of v0.48.0: 262
  functions and 33 types by the v0.47.0 inventory, where the v0.48.0 note counted
  36 types), `database/query` and its public names, `datatable.DefineColumn`,
  `attachments.MaxUploadBytes` and the TypeScript `Options.React`/`Options.Vue`.
  A retired package import is refused from the ledger, and a compile-fail case that
  names a retired name is not a use of it.
- `go run ./internal/cmd/exportsurface --release vX.Y.Z` now validates the tag, runs
  the removal check against the existing baseline before replacing it, and its flags
  `--check`, `--out` and `--release` are mutually exclusive; `--root` reads that
  root's ledger. A test ties the baseline's version to the newest released heading of
  this file; the release commit renames the heading and runs `--release` together, so a
  heading without the baseline, or the baseline without the heading, fails.
- A finding is something wrong in a source file, a document or a recorded file that
  the developer fixes by editing it; a command error is a wrong invocation or an
  environment problem. Findings print the shape below and have a rule; command errors
  are plain text. The retired-names ledger checks are findings: `ledger-shape`,
  `removal-unledgered`, `ledger-entry-lost` and `surface-stale` (teaching reference
  `developer-tooling-and-testing#retired-names`), and print no `:0`.
- Compiled-source bindings, the closed fence-tag list, the restrictions on indented
  code and HTML `pre`/`code` elements, and the bare-name rule for code spans apply
  to the framework's own guides, instructions and skills. An application's
  `foundry docs check` applies the same rules to its own documents, bound to its own
  code, and does not require framework fixture sources.
- Framework documentation checks parse each document once per run. Dated records
  (`docs/evidence/`, `CHANGELOG.md`) may reach 1.5 MiB; every other document is
  limited to 512 KiB.
- Client guides use compiled, framework-neutral TypeScript examples. UI hooks
  remain application-owned, and the framework adds no React or TSX dependency.
- Framework checks: `make docs-check` refuses a link whose fragment names neither an
  explicit anchor nor a heading of its Markdown target, and prints one finding once even
  when several stages read the same bad document; the rule table in the tooling guide
  lists each rule's teaching reference only (the `Check` column is removed); the
  retired-names check reports an empty or malformed recorded release file as a
  `ledger-shape` finding; `apicomments` prints its success count without a rule tag.
- Declarations without a doc comment: 3538 are staged in `internal/apicomment/uncommented.txt`; the target is zero.

## v0.52.0 — 2026-11-25

- Telemetry kernel selection now controls shutdown persistence: ordinary console
  commands and provider-only boots leave no run; selected kernels still drain on
  fast exit, and explicitly selected console kernels still record.
- At the run cap, telemetry admission atomically reclaims only the needed oldest
  stopping runs silent for the quiet period (one hour by default), with no metric
  bucket, no alert and no unexpired receipt. Issues and events are not attached
  to a run and are never touched by this reclamation. Existing full hosts with
  eligible rows recover without a migration or configuration change. Missing
  writers re-enter admission. Tables far above a lowered cap make committed
  cleanup progress of at most 50 eligible runs per refused attempt, then admit
  once the remaining deficit fits. Refused engines retry with hourly warnings
  and one recovery notice only after confirmed batch persistence.

- Remove the migration-only `foundry models convert` command, its equivalence
  proof and ORM snapshot bridge, and source-replacement publication support.
- Consumers already using `//foundry:model` declarations need no changes. Model
  generation, stale-generation guards, `foundry models check` and scaffolding
  retain their behavior.
- If you still use handwritten models, convert on v0.51.1 first, the last release
  with the tool, then upgrade to v0.52.0. See [compatibility](docs/compatibility.md).

## v0.51.1 — 2026-11-24

- The ORM migration guide no longer says model generation is retired: its
  introduction now points at the `//foundry:model` directive, as the rest of the
  guide and the model declarations guide already did. Documentation only.

## v0.51.0 — 2026-11-24

- Declare each table-backed model once with `//foundry:model` and `foundry` tags.
  `foundry generate` emits the table type, binding and identity into
  `<file>_foundry.gen.go`, retaining typed query and write handles. For example,
  handwritten `UserTable` + `Users` binding + identity methods → a `User` struct
  headed by `//foundry:model table=users var=Users key=ID`. Managed timestamp
  fields use `role=created-at` and `role=updated-at`; mutators declare `input=Type`.
- Convert existing applications with `foundry models convert --dry-run ./...`,
  then `foundry models convert ./...`. The tool proves equivalence before
  publication and refuses unsupported packages without changing them. See the
  [conversion steps and refusal remedies](docs/compatibility.md#generated-model-declarations).
- Two stale-generation guards protect model declarations: structural field edits
  fail compilation; changed `foundry` tags fail declaration validation with
  `model changed since generation; run foundry generate`. Directive and field-comment
  changes are checked by `foundry generate --check`.
- Add `foundry models check` to the consumer gate. It forbids handwritten tables
  for concrete constant-name models in non-test files outside the ORM tree.
  Generic models and runtime-computed table names remain outside the directive.
  Documentation checks reject handwritten application declaration examples while
  preserving explicitly source-bound generated-code and test references.
- Model checks follow table-name parameters through one helper call across loaded
  packages, including generic receivers. Returned tables select the relevant name
  parameter; unresolved returns retain conservative reporting. Declaration diagnostics reject missing plain-column codecs
  early and distinguish misspelled directives from ordinary comments.
- `foundry make model` now writes a directive struct instead of a handwritten
  table binding. Like DTO scaffolds, it leaves generation as an explicit next step.
- Model field documentation now appears on generated table members, with links
  back to the handwritten fields. Conversion retains old member documentation
  on those fields and reports appended comments.
- The conversion command and its ORM snapshot bridge are migration-only and will
  be removed in the release after consumers have converted. No runtime feature
  may depend on them. Stored schema, external slot names and transport contracts
  remain under their existing owners.

## v0.50.4 — 2026-11-23

- Restore `http.CSPWasmUnsafeEval()` for WebAssembly compilation and instantiation in
  `ScriptSrc` or its `DefaultSrc` fallback, without enabling JavaScript eval.
  Other directives reject the keyword at assembly. CSP allowlist worker pinning
  omits this compilation-only source while preserving worker fetch restrictions.

## v0.50.3 — 2026-11-23

### Bind a model ID that the user enters as text

Previously, a form that let the user type or paste a `model.ID[T]` could not
bind that field through `fieldBinder` without a cast or manually naming the
schema handle (`contractValue(schemas.ReviewID, draft.review_id)` or
`newIdentity(owner, text)`), because text inputs edit plain `string` while the
request field expects a branded `Identity<…>`. Now `FieldBinding` exposes
`identity: boolean` from the generated Go descriptor (true for any field whose
generated TypeScript value is an `Identity<…>`: a `model.ID[T]` or any other
UUID-format scalar branded the same way such as `mfa.EnrollmentID[M]`,
including list rows and map entries, and false for non-UUID model keys, whole
collections and UUID-format enums), and client entries export
`fieldIdentity(binding, text)` returning
`Extract<V, Identity<string>> | undefined` for text `newIdentity` accepts
(canonical hyphenated UUID in any letter case, never the nil ID, which the JSON
wire contract accepts but `fieldIdentity` and the URL, form and multipart
codecs deliberately reject) — with no cast and no owner string. Additive
change: manifest version 12, reserved schema names, wire formats, stored data
and deployment do not change.

```ts
// before: unbound plain string draft + explicit schema handle on submit
type TakedownDraft = Omit<TakedownCreateRequest, "review_id"> & { review_id: string };
const body: TakedownCreateRequest = {
  ...draft,
  review_id: contractValue(schemas.ReviewID, draft.review_id),
};

// after: bound unset ID field; the control keeps raw text and writes the branded ID when valid
type TakedownDraft = Required<Omit<FormValues<TakedownCreateRequest>, "review_id">> & {
  readonly review_id?: TakedownCreateRequest["review_id"] | undefined;
};
const f = useFields(operation("adminReviewsTakedownCreate"), draft, setDraft, issues);
// inside the text control:
if (f.review_id.identity) f.review_id.onChange(fieldIdentity(f.review_id, nextText));
```

## v0.50.2 — 2026-11-23

### Form values may leave nested and row leaves unset

Previously, `fieldBinder` allowed unset (`undefined` or omitted) values only at
the top level of a form's values: `FormValue<T>` required every field of a
nested object and of a row object to be present and non-undefined, so a form
could not hold an unselected nested reference ID (such as
`provenance.evidence_attachment_id` or `rows[i].place_id`) without a cast or a
placeholder value. Now `fieldBinder` accepts unset leaves at any depth and any
absent or `undefined` nested object, binding any leaf whose value may be unset
as `FieldBinding<V | undefined>` while keeping `FieldBinding<V>` for leaves the
form's values type always holds; reading an unset leaf returns `undefined` and
writing through a leaf of an absent nested object immutably creates the missing
parent objects while leaving siblings untouched. Rows themselves keep their
existing non-undefined element types, and request building still rejects an
unset value flowing into a required request field. Types only widen; manifest
version 12, wire formats, stored data and deployment do not change. One
generated name can change: the runtime's helper types `DraftFields` and
`DraftValue` are newly reserved, so an application schema with either name is
generated under its package-qualified name.

```ts
type Body = Operations["agentCaptureFacts"]["request"]["body"];
type Provenance = NonNullable<Body["provenance"]>;
type Draft = Required<Omit<FormValues<Body>, "provenance">> & {
  readonly provenance: Required<Omit<FormValues<Provenance>, "evidence_attachment_id">> & Pick<FormValues<Provenance>, "evidence_attachment_id">;
};

// before (TS2769: Draft's optional provenance.evidence_attachment_id was not assignable to FormValue<Provenance>)
// after (compiles; f.provenance.evidence_attachment_id is FieldBinding<AttachmentID | undefined>,
// while f.provenance.source stays FieldBinding<ProvenanceSource>)
declare const draft: Draft;
const f = useFields(operation("agentCaptureFacts"), draft, setDraft, issues);
```

## v0.50.1 — 2026-11-23

### Form bindings publish codec-required wire types and decimal precision (manifest 12)

Previously, a non-optional field of a framework string type whose codec rejects
empty text (such as `model.ID`, `decimal.Decimal`, `temporal.Date` or
`password.Plaintext`) reported `required: false` without a separate rule, and
decimal fields published neither their maximum decimal places nor an exact
syntax check matching Go's decimal codec. Now the non-empty codec fact lives on
each Go type's contract (`contract.Type.NonEmpty`), is enforced by the
framework at every decoding boundary, and is carried as optional `non_empty` in
**manifest version 12** (v11 readers reject v12 documents and v12 readers reject
v11 documents; regenerate Go descriptors, manifest, OpenAPI and TypeScript
together with the matching framework pin). No wire format, stored data or
deployment protocol changes:

- **Contract-owned, framework-enforced non-empty wire codecs**: a field on a
  required presence path (not under `Optional`, `Nullable`, a pointer, an
  `omitzero` tag or an optional/nullable parent, unless an unconditional
  presence rule such as `Required`, `Present`, `NotNull` or `NotNil` makes it
  required) whose Go contract declares `NonEmpty: true` now reports
  `required: true` independently of validation rules, while transformed rules
  continue to publish no bounds. The framework enforces `NonEmpty: true` itself
  at JSON body, query, path, multipart text and request header decoding
  boundaries before calling the type's own codec (emitting the standard HTTP
  400 `bad_request` / `value` decode issue), so the published fact and Go's
  behavior cannot diverge. Every framework-owned scalar string codec exportable
  in generated client contracts that rejects `""` declares this fact:
  `model.ID`, `mfa.EnrollmentID`, `decimal.Decimal`, `temporal.Date`,
  `temporal.Time`, `temporal.DateTime` / `time.Time`, `temporal.LocalDateTime`,
  `temporal.Interval`, `password.Plaintext` (a non-optional `password.Plaintext`
  field is now required without any rule), `mfa.TOTPCode`, `mfa.RecoveryCode`,
  `challenge.Token` / `passwordreset.Token` / `emailverification.Token`,
  `email.Address`, `storage.ObjectKey`, `money.Currency`, `orm.Cursor` and the
  auth refresh/MFA credential wrappers (`[]byte` / `base64` accepts `""` and is
  excluded). Application types with custom codecs may declare `NonEmpty: true`
  through the same public `contract.DefineJSONValue` / `contract.DefineScalar`
  mechanism (which also enforces empty rejection at all framework decoding
  boundaries); without it they stay unchanged.
- **JSON decode issue enrichment for formatless framework types**: on JSON
  request bodies, an empty string `""` for the formatless framework types
  (`password.Plaintext`, `mfa.TOTPCode`, `mfa.RecoveryCode`, `challenge.Token`
  / `passwordreset.Token` / `emailverification.Token`, `email.Address`,
  `storage.ObjectKey`, `money.Currency`,
  `authtransport.MFAChallengeCredential`, and `authtransport.RefreshCredential`)
  still returns HTTP `400` with `error_code: "bad_request"` (no status or error
  code changes) and now also carries a field-level issue with code `"value"` at
  the field's path (for example `{"path": "/body/password", "code": "value"}`),
  where `issues` was previously omitted. Formatted JSON framework types and all
  URL/query/path/multipart types keep their exact previous status, error code,
  and `value` issue.
- **Decimal precision and exact syntax**: `FieldLimits` publishes `maxPlaces`
  from `DecimalMaxPlaces` and `DecimalMultipleOf` (keeping the ordinary
  pre-submit gating in `checks.limits.maxPlaces`: active only while the field is
  edited and never on a prepared operation); the client runtime exports
  `decimalPlaces(text)` reproducing Go's `decimal.Parse` / `Decimal.Scale`
  grammar (shared with `outOfRange`); and `FieldChecks` sets `malformed: true`
  always for non-empty malformed decimal text — including for an untouched field
  and on a prepared operation, because Go's codec rejects it before preparation
  runs — as an input-integrity state that blocks submit without ever reporting a
  required error.

## v0.50.0 — 2026-11-22

### Forms take their fields from the generated SDK

A form used to repeat every request field by hand: its `name`, label key,
`required` flag, length or byte limit and the path it read errors from. None of
them failed to compile when Go changed. Now a form binds its values once and
each control takes one generated field; the name, label, help text, required
state, limits and issues come from the Go declaration. A renamed or removed Go
field fails to compile at the form; a changed limit, label or required locale
changes the control without an edit. This is a frontend source change; wire
formats, stored data and the deployment protocol do not change.

```tsx
// before
<Input label={t("admins.fields.username")} name="username" required
  value={draft.username} onChange={(e) => setDraft({ ...draft, username: e.currentTarget.value })}
  error={feedback.paths["/body/username"] ?? feedback.fields.username} />

// after
const f = useFields(operation("adminAccountsCreate"), draft, setDraft, feedback.issues);
<Input field={f.username} />
```

- `fieldBinder(label, form)` returns the binder; `form` returns the binder state
  of the form instance (`formFieldState()`, kept while the form is mounted; in
  React a hook, so a portal exports `useFields`). A form binds once, directly in
  its component's body; a form that submits several operations passes them
  together,
  `const [created, updated] = useFields([create, update], draft, setDraft, issues)`,
  and gets one set of bindings per operation on its one state. The state keeps
  each binding's identity while its value, label and issues are unchanged,
  whatever update function is passed, and remembers the value each field held
  when the form first bound it: the field is edited while its value differs
  from that one, however it changed.
- Binding only computes. `commitFormFields(state)` publishes what the call
  learned (its update function, issues, list lengths, first-bound values) once
  its render is shown; a portal's hook calls it in a layout effect. A render
  React discards changes nothing the form committed, and a shown binding writes
  through the shown render's update function.
- Bindings follow the request's structure. A nested object binds as its
  fields (`f.account.bank_name`); a list binds whole and each row with
  `.at(i)`, a row of plain values like a field of the element type and a row
  of objects as its fields (`f.items.at(i).name`, lists inside rows too); a map
  binds each entry with `.at(key)`, typed by its key; a repeated multipart part
  binds each upload or value with `.at(i)`, and a JSON part binds its fields.
  A field a control shows needs a Go label; a nested object or a list of
  objects needs none of its own (a list without one binds by row only).
  `.at(i)` exists only where the form's values type always holds the list.
  The generated `OperationBodyLabels` describes each operation's bound fields
  as a tree (`true`, an object of fields, `[entry]` for a labelled list or map,
  `(entry)[]` for a list bound by row only).
- Rows are addressed by position, as the server reports issues, so a form
  adds, removes, moves and replaces rows through its own update with nothing
  else to do. Once a list's length has differed from its length when the
  issues arrived, the list (and every list below its rows) is stale until new
  issues arrive, even when its length is back: no row of it shows them (the
  list's binding and the form's summary still do), and its rows are bound anew.
  A reorder, or a removal and an insertion between two renders, can show a
  row's issue at the position the server reported until the next submit.
- Client entries export `FieldBinding` as a type only, and its private member
  makes it nominal: an object literal, a spread of a binding, a copy with one
  member replaced and the class value do not compile as a binding (a value
  typed `any` still does, as for every type). A binding's name is the dotted
  path below its request location (`username`, `title.en`, `items.2.name`).
  `temporal` tells which time Go reads from text, so a picker takes its kind
  from Go; `row` marks a row of a list, which a control never clears (a
  repeated upload's row is a `FieldBinding<Upload>`, a single upload a
  `FieldBinding<Upload | undefined>`).
- `FieldDescriptor.limits` publishes the bounds of built-in rules in Go's units
  (code points, UTF-8 bytes, exact numbers, a number step: `"any"` for a
  float). Rules on values with a wire transform (marked `transformed` in the
  rule metadata, also under `Required`, `RequiredNullable`, `Prohibited`, a
  locale requirement and a pair comparison, which take their value's
  transformation), conditional rules and Go regular expressions publish
  nothing.
- A binding is `required` exactly when Go rejects an empty value: present on
  every path, and a non-empty rule, a positive minimum length or item count,
  the password rule, a membership rule or enum without an empty case, or a
  required upload applies. Never under `Optional`, `Nullable` or a pointer. A
  boolean is required (must be checked) exactly when Go's `Accepted` applies on
  the required path, `Required(Accepted())` included; `OneOf(false)` does not
  make it required.
- `checks` is what a control enforces before submit: `required` always, and
  the bounds of a field only while its value differs from the one first bound.
  An operation with a preparation step enforces nothing in the browser; its
  facts and issues still show. `numeric` tells an integer, a float and an
  exact decimal apart; `outOfRange` compares a decimal's range exactly. A
  control never enforces anything stricter than Go and never changes a value
  the user did not change: integer and float fields are number inputs, the
  password kind hides its text, and decimal, email and URL kinds stay text
  inputs with keyboard and autofill hints.
- A translated map's required rule publishes its locale requirement (`none`,
  `default` or `all`). `FieldMessageKey` types the label and help keys that
  request fields declare. `fieldIssues` and `issueAt` address issues by
  descriptor. `MaxBytes` is checked by the generated validator.
- `createForm`, `FormController`, form tasks, the React and Vue adapters, their
  generator options and the `--react`/`--vue` flags are removed. Upload
  descriptors move `accept` and `maxBytes` under `limits`.
- A `password.Plaintext` field must declare `client:"kind=password"`; generation
  fails without it.
- Reserved TypeScript names follow one rule: the names the generated module
  declares at module scope, the global names its code refers to, and a fixed
  list of standard global types (fetch and DOM types such as `Request`,
  `Response`, `Event`, `File`, `Node`; TypeScript and ECMAScript types such as
  `Record`, `Partial`, `Promise`, `Date`, `Error`), which a generated type must
  never shadow where it is imported. Words that only comments, strings,
  property names or type parameters spell are no longer reserved, nor are
  `EnumLabel`, `NewIdentity` and `Schemas`, which the renderer no longer
  declares: `httpclient.Name` is now `Name` (was `Httpclient_Name`).
  `datatable.Request` stays `Datatable_Request`.
- A custom rule publishes bounds by composing built-in rules. A bound failure
  then reports the built-in code and message instead of the custom one, and the
  bound counts the text as sent, before the custom check trims it: a value
  padded with spaces near the limit is now rejected, and a too-short value
  reports the built-in minimum-length message.

Measured on the Starter admin portal (all forms converted, production build): the
bundle grows from 402,614 to 408,983 bytes gzip (+1.58%) and from 1,509,763 to
1,535,277 bytes raw. Type instantiations grow from 99,857 to 139,292 and types
from 42,614 to 45,662. The
compatibility notes
list what applications change.

## v0.49.0 — 2026-11-20

### A datatable is its columns and its source

A table used to be declared three times: a row DTO, a handwritten row-column
struct with a `rows.Define` schema, and a `rows.Select` list that mapped each
field again. Now each column selects its own field, and `Spec.Source` returns only
the base source. Mark the row DTO `//foundry:dto role=row`; the generator emits
typed bindings, `XRowColumns()`, in place of `XRowValidationFields()`. The nine
direct constructors keep their call-site text. A binding's name must equal the
JSON property of the field it addresses, and `datatable.Define` rejects a
mismatch. There are no compatibility aliases. This is a source compatibility
change; SQL text, persisted data, wire formats and the deployment protocol do not
change. Convert every table before updating the pin; the
[migration guide](https://github.com/weiloon1234/Foundry-Go/blob/7b364318/docs/guides/orm-migration.md#datatable-columns-and-sources)
lists each step.

```go
// before
//foundry:dto
type AdminRow struct { /* fields */ }

type adminRowColumns struct { /* one rows.Field per field */ }
var adminRows = rows.Define(/* bind every field */)

w := AdminRowValidationFields()
Columns: []datatable.ColumnRegistration[models.Admin, AdminRow]{
	datatable.Text(w.Username, "admins.fields.username", a.Username),
	// …
},
DefaultSort: []datatable.Sort{{Column: validation.FieldName(w.CreatedAt), Direction: datatable.Descending}},
Source: func(ctx context.Context, _ AdminAuthority) (rows.Query[models.Admin, AdminRow], error) {
	return rows.Select(rows.From(a.Query()), adminRows,
		rows.Map(adminRows.ID, expr.Value(a.Key())),
		rows.Map(adminRows.Username, expr.Value(a.Username)) /* … one per field */), nil
},

// after
//foundry:dto role=row
type AdminRow struct { /* fields */ }

w := AdminRowColumns()
Columns: []datatable.ColumnRegistration[models.Admin, AdminRow]{
	datatable.Hidden(w.ID, a.Key()),
	datatable.Text(w.Username, "admins.fields.username", a.Username),
	// …
},
DefaultSort: []datatable.Sort{{Column: validation.BindingName(w.CreatedAt), Direction: datatable.Descending}},
Source: func(ctx context.Context, _ AdminAuthority) (rows.SelectionSource[models.Admin], error) {
	return rows.From(a.Query()), nil
},
```

| Removed | Replacement |
| --- | --- |
| `datatable.DefineColumn[S](w.X, label, options...)` | `datatable.Column(w.X, label, selected, options...)` |
| `Spec.Source` returning `rows.Query[S, R]` | `Spec.Source` returning `rows.SelectionSource[S]`: `rows.From(query)`, a join, or one of the four source functions |
| `rows.Select`, `rows.Map` and `rows.Define` in a table's declaration | Delete; each column selects its field |
| `rows.GroupBy`, `rows.Having`, `rows.Distinct` and `.Where` on a table's selected source | `rows.GroupSource`, `rows.HavingSource`, `rows.DistinctSource`, `rows.WhereSource` on its base source |
| `XRowValidationFields()` for a table row | `XRowColumns()` on a `//foundry:dto role=row` DTO |
| `validation.FieldName(w.X)` on a row binding | `validation.BindingName(w.X)` |
| A row field no column displays | `datatable.Hidden(w.ID, column)` or `datatable.HiddenSelected(w.ID, selected)` |
| A request-dependent selection | `datatable.NewDynamicSlot`, `datatable.DynamicColumn` and `Spec.Dynamic` with `datatable.BindDynamic` |
| A custom scan codec in a row schema | `datatable.ScanWith` |

- `datatable.Compile(ctx, table, config, subject, request)` returns the row and
  count statements a `Query` request would run, through request validation,
  authorization, the source, dynamic columns, filters and sort, without a
  database. It replaces compiling `spec.Source(...)` in tests.
- A DTO field's doc comment appears on its generated binding.
- `foundry make dto X --role row` writes the `role=row` directive. `role=row`
  rejects `http=body`, `http=both`, generic structs and embedded fields.
- A dynamic column's `SortBy` is an explicit static expression, so a table can show
  a localized label and sort by a stable code.
- Measured against v0.48.0: SQL compile of a table query is 11.7% faster
  (23.1 to 20.4 µs, allocations 378 to 336), and CSV export of 1,000 rows is 5.5%
  faster.
- Measured on four applications: an incremental compile after editing one
  datatable file is 8.5% to 11.1% faster, and the cold build cache is 0.16% to
  0.41% smaller. Descriptors, client artifacts, SQL and arguments are
  byte-identical on 81 tables and 442 queries.

## v0.48.0 — 2026-11-20

### One ORM operator per operation, and direct datatable columns

Every operation on a model column now has one spelling. `orm.Eq`, `orm.Set`,
`orm.Asc` and the other operators take any column directly, and a type
constraint on the column's kind rejects a wrong pairing at compile time. The
per-kind operators (`orm.TextEq`, `orm.NumberSet`, `orm.NullableTextSetNull`, …)
and the `*Expr` adapters are removed: 262 functions and 36 adapter or interface
types leave `database/orm`. There are no compatibility aliases. This is a source
compatibility change; SQL text, persisted data, wire formats and the deployment
protocol do not change. Convert every call site before updating the pin; the
[migration guide](https://github.com/weiloon1234/Foundry-Go/blob/7b364318/docs/guides/orm-migration.md#unified-orm-column-handles-and-operators)
lists each family.

```go
// before
q.Where(orm.ColumnEq(w.Enabled, true), orm.TextILike(w.Name, pattern)).OrderBy(orm.KeyAsc(w.Key()))
expr.Value(orm.NumberExpr(w.Total))

// after
q.Where(orm.Eq(w.Enabled, true), orm.ILike(w.Name, pattern)).OrderBy(orm.Asc(w.Key()))
expr.Value(w.Total)
```

- Every column type (`orm.Text`, `orm.Number`, `orm.Key`, `orm.Encrypted`, the
  `Nullable*` and `Input*` families, …) is an alias of one 16-byte carrier,
  `orm.ColumnHandle[M, V, I, P, K, R]`. Expressions, row mappings, conflict
  targets, lookups, validation rules and model bindings accept it directly.
- Relations with more than one key pair, and polymorphic relations, wrap each
  pair in `orm.JoinKeys(a, b)`.
- Encrypted columns use the same audit and change functions as other columns
  (`orm.AuditField`, `orm.AuditRead`, `orm.AuditReadNullable`, `orm.ChangeOf`,
  `orm.NullableChangeOf`).
- `datatable` gains nine column constructors that take the model column
  directly: `Text`, `Number`, `Time`, `Enum`, `Bool`, `NullableText`,
  `NullableNumber`, `NullableTime`, `NullableEnum`. Sort, filter, export and
  (for text) search are on by default; `NoSort`, `NoFilter`, `NoSearch` and
  `NoExport` turn one off. `datatable.DefineColumn` remains for joined, computed
  and custom-codec columns. `expr.OrderedColumn`, `expr.NullableOrderedColumn`,
  `expr.CompareColumn` and `expr.NullableCompareColumn` build the row-filter
  source for a column.

| Family (removed) | Replacement |
| --- | --- |
| `orm.<Kind>Eq`, `<Kind>Ne`, `<Kind>In`, `<Kind>NotIn` | `orm.Eq`, `orm.Ne`, `orm.In`, `orm.NotIn` |
| `orm.<Kind>Gt`, `<Kind>Gte`, `<Kind>Lt`, `<Kind>Lte`, `<Kind>Between` | `orm.Gt`, `orm.Gte`, `orm.Lt`, `orm.Lte`, `orm.Between` |
| `orm.<Kind>Like`, `<Kind>ILike`, `<Kind>Contains`, `<Kind>IContains`, `<Kind>StartsWith`, `<Kind>IStartsWith`, `<Kind>EndsWith`, `<Kind>IEndsWith` | `orm.Like`, `orm.ILike`, `orm.Contains`, `orm.IContains`, `orm.StartsWith`, `orm.IStartsWith`, `orm.EndsWith`, `orm.IEndsWith` |
| `orm.<Kind>JSONContains`, `<Kind>JSONContainedBy`, `<Kind>JSONIsJSONNull` | `orm.ContainsDocument`, `orm.ContainedByDocument`, `orm.IsJSONNull` |
| `orm.<Kind>IsNull`, `<Kind>IsNotNull`, `<Kind>SetNull` | `orm.IsNull`, `orm.IsNotNull`, `orm.SetNull` |
| `orm.<Kind>Set` | `orm.Set`, `orm.SetIfPresent` |
| `orm.<Kind>Asc`, `<Kind>Desc` | `orm.Asc`, `orm.Desc` |
| `orm.NumberIncrement`, `NullableNumberIncrement`, `NumberDecrement`, `NullableNumberDecrement` | `orm.Increment`, `orm.Decrement` |
| `orm.<Kind>Expr(col)` and `*Adapter` / `KeyColumn` / `ExpressionColumn` / `InsertTarget` / `UpdateTarget` | Pass `col` directly (`ColumnHandle`); multi-pair/morph relations wrap pairs in `orm.JoinKeys(a, b)` |
| `orm.AuditEncryptedField`, `AuditNullableEncryptedField`, `AuditReadEncrypted`, `AuditReadNullableEncrypted`, `EncryptedChangeOf`, `NullableEncryptedChangeOf` | `orm.AuditField`, `orm.AuditRead`, `orm.AuditReadNullable`, `orm.ChangeOf`, `orm.NullableChangeOf` |
| Direct single-column `datatable.DefineColumn` wiring | `datatable.Text`, `Number`, `Time`, `Enum`, `Bool`, `NullableText`, `NullableNumber`, `NullableTime`, `NullableEnum` (+ `NoSort`, `NoFilter`, `NoSearch`, `NoExport`) |

- Measured against the previous framework: no extra allocation on 136 paired
  operator, expression, row and encrypted benchmarks, median latency −1.0% and no
  reading above +1.5%. Building a predicate is about 5% faster, expression and
  row entry points about 33% faster, and SQL compile is unchanged. Nine direct
  datatable columns construct about 5% faster than nine hand-written
  `DefineColumn` calls, with 545 allocations in place of 622. Cold build cache is
  0.5% to 0.8% smaller and cold build compiler CPU 1.0% to 3.9% lower on
  Starter, Boss Club, Semaklah and skin-analyzer; incremental compiles are
  within +0.5%.

### Build time

- JSON DTO encoding and decoding, `value.EncodeJSON` and `model.ID` parsing and
  formatting keep the work that does not depend on the type parameter in
  non-generic helpers, so it compiles once instead of once per DTO or model type.
  Five paired builds against v0.47.0: cold-build compiler CPU −3.5% (Starter),
  −4.4% (Boss Club), −5.5% (Semaklah); build cache −1.8% to −2.5%. Eighteen
  runtime benchmarks show no extra allocation and latency within 3%. No public
  API, wire format or persisted data changes.

## v0.47.0 — 2026-11-19

Remove 203 public functions and methods without a typed caller in the inspected
framework, fixtures, release tool, Starter, Boss Club, Semaklah, and skin-analyzer.
Keep `orm.KeyNotIn`, which skin-analyzer calls. These are source compatibility
changes. No persisted data or deployment protocol changes.

### Application options and audit IDs

- D6: `application.WithErrorReporter` → pass reporters to `observability.New`.
  `application.WithTraceExporter` → `observability.Config.TraceExporters`.
  `application.WithTraceBatchExporter` → `observability.Config.TraceBatchExporters`.
  Pass the resulting recorder to `application.WithObservability`. Supplied recorders
  own their reporter and maintenance policies; configured telemetry, error-log
  reporters and observability maintenance cannot also be assembled for them.
  Application observability limits and trace sampling settings are not copied
  into a supplied recorder. Set those explicitly in its `observability.Config`.
- D7: `application.WithLogHandler` → no same-behavior replacement at the
  application option level. Use `logging.WithHandler` in direct
  `logging.PrepareChannels` assembly with the channel declared, its minimum
  level set, and no borrowed default logger. This retains level filtering and
  delivery counters; the channel-set owner starts and closes it.
  `application.WithLogger(slog.New(handler))` borrows a default logger and bypasses
  the channel wrapper. It loses that channel's delivery counters and configured
  minimum level: a handler accepting INFO emits INFO even with WARN configured.
  It also does not declare the default channel. If the removed option supplied
  that declaration, preparation now fails with `default log channel is not configured`.
  See the [direct channel example](docs/guides/logging.md#custom-handlers).
- D8: `audit.ParseModelID[M](text)` → `model.ParseID[audit.ModelEntry[M]](text)`.

### ORM operator families

The names below use prefix + suffix notation. For example, `InputText` + `Desc`
means `orm.InputTextDesc`. These wrappers have no replacement; add them back when
an application needs them. Existing expression APIs and retained siblings remain.
The mutation-input types, constructors and write operations remain.

#### D9: mutation-input column operators (139)

- `InputColumn`: `NotIn`, `Desc`.
- `NullableInputColumn`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `IsNotNull`.
- `InputText`: `In`, `NotIn`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`, `IContains`, `StartsWith`, `EndsWith`, `ILike`, `IStartsWith`, `IEndsWith`.
- `NullableInputText`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`, `IContains`, `StartsWith`, `EndsWith`, `Like`, `ILike`, `IStartsWith`, `IEndsWith`, `IsNull`, `IsNotNull`.
- `InputNumber`: `Ne`, `In`, `NotIn`, `Desc`, `Gt`, `Lt`, `Lte`, `Between`.
- `NullableInputNumber`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`, `IsNull`, `IsNotNull`.
- `InputTime`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`.
- `NullableInputTime`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`, `IsNull`, `IsNotNull`.
- `InputEnum`: `Ne`, `In`, `NotIn`, `Asc`, `Desc`.
- `NullableInputEnum`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `IsNull`, `IsNotNull`.
- `InputJSON`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`.
- `NullableInputJSON`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `IsNull`, `IsNotNull`.
- `InputInterval`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`.
- `NullableInputInterval`: `Eq`, `Ne`, `In`, `NotIn`, `Asc`, `Desc`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`, `IsNull`, `IsNotNull`.

#### D10: stored-column operators (29)

- `KeyColumn`: `Eq`.
- `Text`: `Gte`, `Lt`, `Lte`, `Between`.
- `Time`: `Ne`, `NotIn`.
- `Enum`: `Desc`.
- `NullableNumber`: `Ne`, `In`, `NotIn`, `Lt`, `Lte`, `Between`.
- `NullableText`: `NotIn`, `Gt`, `Gte`, `Lt`, `Lte`, `Between`.
- `NullableTime`: `Eq`, `Ne`, `In`, `NotIn`, `Between`.
- `NullableEnum`: `In`, `NotIn`, `Asc`, `Desc`.

#### D11: input-key operators (5)

- `InputKey`: `Ne`, `In`, `NotIn`, `Asc`, `Desc`.

#### D12: numeric-key operators (4)

- `NumberKey`: `Ne`, `In`, `NotIn`, `Desc`.

The gaps are deliberate: `InputTextAsc` stays while `InputTextDesc` goes;
`InputNumberGte` stays while `InputNumberGt`, `InputNumberLt` and `InputNumberLte` go.
`TextGt` stays while `TextGte`, `TextLt`, `TextLte` and `TextBetween` go.
`KeyColumnNe` stays while `KeyColumnEq` goes. `InputKeyEq` stays while its
inequality, membership and sorting siblings go. `NumberKeyEq` and `NumberKeyAsc`
stay while `NumberKeyNe`, `NumberKeyIn`, `NumberKeyNotIn` and `NumberKeyDesc` go.

### Presentation, transports and runtime conveniences

- D13: `datatable.Cell.FormatWith` → put display text in a concrete DTO field
  before export and use `ScalarCell` or `NullableCell`. There is no custom cell
  formatter hook; add it back when an application needs it. This alternative
  changes the DTO's JSON and column metadata when a field is added or replaced.
  It does not preserve an export-only callback driven by context and `Presentation`.
- D14: `deployment.Bindings.DeploymentSHA256` → no replacement; add it back when
  an application needs it. `Bindings.Unit` remains. The wire deployment digest
  and its validation remain; only the accessor and duplicate retained value go.
- D15: `http.FloatCookie[float64]()` → `http.FloatPath[float64]()`. The cookie
  codec is an alias of the path codec; named float types work the same way.
- D16: `CSPUnsafeEval`, `CSPWasmUnsafeEval`, `CSPUnsafeHashes`, `CSPReportSample`,
  `CSPSHA384` and `CSPSHA512` → no replacement; add them back when an application
  needs them. SHA-256 (`http.CSPSHA256`), nonce, host, scheme, self, wildcard,
  unsafe-inline and strict-dynamic constructors remain.
- D17: `http.OriginPattern.Wildcard` → no inspection helper replacement; add it
  back when an application needs it. Pattern validation and matching remain.
- D18: `http.Events.WithConfig` → typed event streams use
  `http.DefaultEventStreamConfig()`. Use direct `http.ServeEvents` with an explicit
  `http.EventStreamConfig` when custom queue or heartbeat settings are required.
  That is a raw handler, not a replacement within a typed endpoint. Set
  `EventStreamConfig.Data` explicitly: it replaces the typed endpoint's
  `EndpointLimits.Response` bound. Raw routes do not supply the typed endpoint's
  generated stream metadata or TypeScript client contract.
- D19: `imaging.Format.CanDecode` → `engine.Capabilities().ForFormat(format)`
  and inspect the returned capability's `Read` flag when found. This describes
  the selected engine; the removed shortcut described only the portable engine.
- D20: `jobs.DefaultOverlapOptions()` →
  `jobs.OverlapOptions{TTL: 30 * time.Second, Delay: 10 * time.Second}`.
- D21: `data.AllScores()` →
  `data.ScoreRange{Min: math.Inf(-1), Max: math.Inf(1)}`.
- D22: `redis.JobKeys` → no exact queue-key enumeration replacement; add it back
  when an application needs it. Queue operations keep their internal key layout.
- D23: `raw.DecodeBytes()` → `raw.DecodeString()` and `[]byte(text)` after a
  successful decode when the caller can accept a string result first.
  `DecodeString` is not a drop-in `raw.Decoder[[]byte]`, including inside
  `DecodeArray`. To retain that decoder type, use `raw.DecodeWith` with a callback
  returning `([]byte, error)`: call `Reply.Text()`, return `nil, err` on failure,
  and `[]byte(text), nil` on success.
- D24: `schedule.Weekends()` in `Options.Days` →
  `options.Days = []time.Weekday{time.Saturday, time.Sunday}` on the existing
  options. Preserve the other options; `schedule.Weekdays()` remains.
- D25: `disk.DeletePrefix` → `disk.List` followed by `disk.DeleteMany` for a
  nonempty returned key slice. Preserve prefix authorization, a nonempty prefix,
  `storage.MaxBatchDelete`, pagination, per-key failures and uncertain outcomes.
  Carry `Page.Skipped` into the result even for an empty final page. It counts
  omitted entries, including oversized or foreign objects that were not deleted;
  a zero next cursor does not prove that the prefix is empty.
  The exclusive `DeletePrefixOptions` and `DeletePrefixResult` types also go.
  See the [bounded prefix-page example](docs/guides/storage.md).
- D26: `validation.BeforeOrEqualField`, `validation.AfterField` and
  `validation.AfterOrEqualNow` → no replacement with identical semantics; add
  them back when an application needs them. `BeforeField`, `AfterOrEqualField`,
  `AfterNow` and `BeforeOrEqualNow` remain. Do not substitute a stricter rule
  when equality or the diagnostic field matters.

Update the ORM operation pins, retirement ledger and active teaching with these
removals. Historical changelog entries and frozen evidence are unchanged.

## v0.46.0 — 2026-11-19

- `routes check` rejects a call returning a route stage as an argument of any
  call, including application helpers, generic helpers and method values.
  Stage types derive from the existing catalogue, including pointers and
  multi-result calls containing a stage. Descriptors, options, scopes, table
  declarations and registrations may stay inline; terminal `.Handle(...)` and `.URL(...)`
  receivers and statement, assignment and return stage calls remain allowed.
  Parentheses and conversions cannot hide nesting. For example:

  ```go
  // From
  loginEndpoint := http.DefineEndpoint(routehelpers.Route(credentials, http.POST, "/login", "login", http.Public), http.EmptyQuery(), requests.AdminLoginBody(), native)
  create := http.IdempotentAuthenticated(routeaccess.SecureCapture(http.DefineEndpoint(route, query, body, response), access), store, definition)

  // To
  loginRoute := routehelpers.Route(credentials, http.POST, "/login", "login", http.Public)
  loginEndpoint := http.DefineEndpoint(loginRoute, http.EmptyQuery(), requests.AdminLoginBody(), native)
  endpoint := http.DefineEndpoint(route, query, body, response)
  secured := routeaccess.SecureCapture(endpoint, access)
  create := http.IdempotentAuthenticated(secured, store, definition)
  ```

- Remove `attachments.MaxUploadBytes`; use `attachments.MaxBufferedBytes`.
  Its 64 MiB bound is unchanged and applies to buffering, not streaming uploads.
- Remove callerless `querycore.ReadMutationAssignments` and
  `querycore.ValidateJSONKind`. Remove production `MakeCursor`, `WithSensitivity`
  and `agent.InspectBatch` wrappers; behavior tests use test-local helpers or
  the existing `BuildCursor` and `SensitiveValue` contracts.
- Remove migration-only `generate.FrameworkHTTPDependencies`, the retired
  journal `FieldNotes` field, `RetiredJournalError` and their special-case tests.
  Ordinary strict journal decoding rejects unknown fields and unsupported versions
  without changing staging. Remove the retired generated-field-notice filter.
- Remove the redundant generation-12 deployment file gate; immutable bundle
  inventory and integrity validation remain authoritative.
- Migrate deploy-acceptance routes to named stages and generated response helpers;
  include that fixture in `make routes-check`.
- Remove the v0.2 migration guide, its links and its former-API teaching exception.
  Current validation functions are documented in the validation guide. Remove
  completed migration phases and reorder caveats from staged-route and DTO guides.
- Correct handwritten model, ORM, slot and audit ownership comments, the shared
  chunk-size description and generator behavior documentation. Route timeout
  guidance uses `http.Timeout(...)`. Application console examples use colon
  spelling, including `contracts:export`.

## v0.45.0 — 2026-11-19

- Route declarations use staged functions. A route-declaring call may no longer
  appear inside an argument of another route-declaring call. The public typed
  functions and request runtime remain unchanged. Terminal calls such as
  `http.Authenticated(endpoint, guard).Handle(handler)` remain valid.
- Generated concrete JSON request/resource and multipart declarations provide
  non-inlined HTTP pieces beside their existing contracts. Helpers reuse those
  contracts; there is no second schema. Helper-name collisions fail generation
  and identify both declarations, including declarations and import names in
  same-package tests across build constraints. External test-package collisions
  remain ordinary compiler errors.
- DTO directives accept `http=body`, `http=response`, and `http=both`,
  independently of `role=response`. Without `http=`, no helper is emitted.
  Multipart directives accept `http=body`. The migration tool infers keys from
  actual typed uses. Helpers belong to application and fixture modules; framework
  packages retain direct adapters and cannot emit HTTP helpers. HTTP scaffolds
  reject framework destinations before writing files.
- Generic DTO scaffolds accept `--http body|response|both` and independent
  `--role response`; omitted flags retain the existing plain DTO output. Invalid
  values, framework destinations and helper collisions fail before file creation.
- `go tool foundry routes check --dir .` checks resolved Go function identities,
  including import aliases and generic instantiations. It reports nested route
  declarations and direct wrappers of eligible generated DTO declarations, even
  without an `http=` key, and exits non-zero on findings. Eligibility follows the
  declaration’s directive and owning module, including dependency-only packages;
  messages and other modules are exempt. Function-type conversions retain nesting
  detection. Eligibility uses owning modules rather than import-path prefixes.
  The CLI stops waiting at its deadline with timeout status 124, even while an
  uncancellable Go parser or type checker is still running.

Before:

```go
admin := http.Authenticated(http.ValidateBody(
    http.DefineEndpoint(create, http.EmptyQuery(),
        http.JSONBody(requests.SavePageRequestJSON()),
        http.JSONResponse(200, resources.PageResourceJSON())),
    requests.SavePageRules(slots)), guard)
```

After:

```go
response := resources.PageResponse(200)
endpoint := http.DefineEndpoint(create, http.EmptyQuery(), requests.SavePageBody(), response)
endpoint = http.ValidateBody(endpoint, requests.SavePageRules(slots))
admin := http.Authenticated(endpoint, guard)
```

Applications: update the framework pin, run the external staged-route codemod
with `--annotate --write`, regenerate declarations, then run it with `--write`.
Review its annotation, unsupported-construct, numbered-name and `reordered-call`
reports, then run gofmt. Hoisting assumes declaration factories are order-independent;
review factories with side effects and prove route descriptors and the exported
client contract byte-identical before applying the migration. Add `go tool foundry routes check --dir .` to the application gate.
The temporary codemod is retained in the flat-routes proposal's `codemod/staged/`
directory and is not shipped in the framework. Pagination/datatable helper
adapters are follow-up work; their existing typed functions remain available.

## v0.44.1 — 2026-11-18

- The dev server now also compiles without debug information by default
  (`-gcflags=all=-dwarf=false`, beside the existing `-ldflags=-w`), preserving
  compiler flags supplied through `GOFLAGS`. Cached package
  files are about a quarter smaller and rebuilds use less memory. Stack traces and
  profiles are unaffected. To step through code with Delve, build with your own
  `-gcflags`.
- `go tool foundry docs check` (the retirement guard) no longer misses a retired
  selector that is reached through a type it had already checked under another name.
- Framework development: the Makefile adds the same no-debug-information flag to its
  canonical `GOFLAGS`; `make test-postgres` and `make race` skip race detection for
  three tool packages that start no goroutines. `make test-postgres` accepts a
  package shard. CI always runs the full `make verify`; only the deployment matrix,
  race tier and security scan are selected by path. Release branches, tags and the
  weekly schedule enable every gate. Generator and retirement tests reuse work
  instead of repeating it; the editor acceptance probes retry once when gopls dies
  before its first response and no longer wait out real 30-second shutdown timeouts.

## v0.44.0 — 2026-11-17

- `imaging.Backend` is now a string enum. Configuration files spell it `"auto"`,
  `"portable"` or `"libvips"`; numeric values are rejected. The zero value is no
  longer a valid backend: use `DefaultConfig()` or set it explicitly.

## v0.43.2 — 2026-11-17

- Dependency updates: `github.com/andybalholm/brotli` v1.3.0, `github.com/gen2brain/vpx`
  v0.2.2, `golang.org/x/crypto` v0.59.0, `github.com/aws/aws-sdk-go-v2/config` v1.33.18
  and `github.com/jackc/pgx/v5` v5.13.0, with `golang.org/x/text` v0.44.0,
  `golang.org/x/sys` v0.50.0 and `golang.org/x/sync` v0.25.0. The TypeScript tooling
  uses jsdom 31.0.1. Consumers pick these up as minimum versions when they update
  their Foundry-Go pin.
- WebP decoding now rejects a VP8 chunk that is not a key frame (`vpx` v0.2.2). The
  WebP format requires key frames, so only malformed files are affected.

## v0.43.1 — 2026-11-17

- Tool plans on hosts with any feature instance now list no bundle or upgrade
  journal prune candidates. These hosts continue to retain every bundle and journal.
- Tool plans, tool installation, bootstrap and deploy results on these hosts now
  carry the informational `retention` notice (code `helper_bundles_retained`). It
  replaces the `pruning_error` and `retention.error` fields, which are removed.

## v0.43.0 — 2026-11-17

- Deploy hosts and clients now require generation 19. A generation-18 host must
  first upgrade with v0.42.1 tools before using v0.43.0. Same-generation bundle
  updates remain supported.
- Manager-protocol actions refuse clients below generation 19 for reads as well as
  mutations. `hello` remains available for negotiation. `ACTION=report` uses the
  standalone report command, and `ACTION=logs FOLLOW=yes` runs `journalctl`
  directly; neither uses manager-protocol negotiation.
- Published tool-upgrade acceptance now starts from v0.42.1.
- Per-feature generation gates are gone: every feature needs only the generation-19
  floor. Stored instance generation floors remain readable.

## v0.42.1 — 2026-11-17

- Package installation no longer refuses with `package_service_changed` when a static,
  bus-activated system service starts or exits on its own during the install. Bus
  activation is recognized by the unit's `BusName`, not only `Type=dbus`: Ubuntu 26.04's
  `systemd-timedated` is `Type=notify` and blocked bootstrap `prepare` on a stock server.
  Static services without a bus name still refuse when they stop or restart.
- Real-VM operator and recovery acceptance now also run on Ubuntu 26.04 (official cloud
  image release 20261108, checksum-pinned), alongside 24.04.
  Guest SSH readiness now retries a probe that stalls in the handshake while the guest boots.

## v0.42.0 — 2026-11-17

- Backup and replacement-server recovery are now proven on real Ubuntu VMs on every
  push, one CI job per topology: the first deploy's initial full backup, an explicit
  `ACTION=backup-run`, local decryption of the recovery archive, a rehearsal on a
  fresh server while the source stays alive (archiving off, backup repository
  unchanged, deploys and backups refused), and takeover on another fresh server with
  the application data intact, a clean privileged report, a new full backup, backup
  timers enabled and the local profile updated.
- Fix `ACTION=report` marking numbered service copies after the first as
  `copy_readiness_unverified` (and the instance `degraded`) while they were running:
  copy admission receipts are now read under the copy's own identity.
- `ACTION=report` no longer flags the server's own verified DHCP client (UDP 68/546,
  owned by systemd-networkd, NetworkManager or dhclient and holding that exact socket)
  as an unexpected public listener. Unknown owners are still flagged.
  `unexpected_public_listener` now names the protocol, address, port and owning
  process, reports each socket once, and parses interface-scoped IPv6 addresses.
- The real-VM operator acceptance now also requires a clean privileged report after
  every healthy deploy, rollback and recovery.
- Recovery preflight on explicitly disposable acceptance hosts tolerates only the
  acceptance CA directory and its regular, singly linked certificate and key; container
  markers must be regular files. Production recovery preflight is unchanged.

## v0.41.0 — 2026-11-17

- Reviewed plans survive operator delay on stock Ubuntu cloud servers. Every host
  observation compared between review and confirmation was audited; background
  activity no longer stales a plan, while anything the plan depends on still refuses.
- Real-VM operator acceptance now covers, in both topology modes, a deploy confirmed
  after every SSH session has closed, and a failed deploy followed by reconcile and
  a rollback to a healthy release. Feature rollbacks are also confirmed after the pause.
- Bootstrap confirmation ignores unrelated listening ports but refuses changed
  occupancy on ports 80 and 443, the allocated HTTP port, declared public listener
  ports, and reserved wildcard ports before mutating the host. The HTTP allocation
  and database service checks remain bound to review.
- Bootstrap, release, rollback, and package-install reviews tolerate unrelated
  dpkg changes while retaining required package versions, executable evidence, and
  the exact approved installation. Downloads recheck that transaction before
  recording a fresh inventory. Changed requirements refuse even when no packages
  remain missing.
- Bootstrap, release, and rollback planning and confirmation wait for scheduled
  apt work within the existing bounded timeout. A busy host refuses with
  `package_locked` instead of publishing a token with incomplete package evidence.
- Activation reviews tolerate foreign daemon runtime changes, closed login
  sessions, transient units, and run-to-completion instances of existing foreign
  templates appearing or vanishing. Vanished sessions and transient units are not
  re-queried. Unit configuration, template state, and Foundry runtime identity,
  including transient Foundry units and scopes, remain checked.
- Package installation records its foreign-service preservation baseline immediately
  before mutation, allowing runtime churn during review and payload download.
  Service changes during the owned installation still refuse.
- Readiness checks retry missing live-process observations within the remaining
  timeout. A timed-out retry returns the last observation without extending the
  budget; initial inspection failures and operation deadlines still propagate.
  Changed process identities and persistently missing evidence still refuse readiness.

## v0.40.0 — 2026-11-16

- Includes the v0.39.3 and v0.39.4 fixes below.
- Breaking: removed `jobs.Module`. Register `jobs.ConnectionModule` and
  `jobs.WorkerModule` separately. Removed `cache.Namespace`, `cache.KeyCodec`,
  `cache.NewKeyCodec`, `cache.StringKeys`, `cache.SignedKeys`, `cache.UnsignedKeys`,
  and `cache.TextKeys`. Use the corresponding `keyspace` types and constructors
  (`keyspace.Codec` and `keyspace.NewCodec` for key codecs). Physical cache keys are unchanged.
- Breaking: deployment hosts and clients must be generation >=18. Removed the
  generation-16 runtime bridge and below-18 bundle inventories. CI upgrade
  acceptance now starts at v0.38.3 / generation 18. Bootstrap registration history
  no longer blocks current clients. The 18-to-19 path, same-generation updates,
  boot-coordinator re-pinning, and generation-19 gates remain supported.
- Removed unused private helpers and old unqualified Docker build-container name
  recovery. Moved test-only helpers out of production files or called shared
  implementations directly.
- Corrected deployment generation, floor, bridge and baseline guidance, job module
  and cache examples, and observability wording for jobs without trace context.

- Removed the generation-7 maintenance-state scrubber and generation-12 service
  enablement adoption, including the adoption response field.
- Removed local-storage staging migration markers, migration locking and old
  object-shard traversal. Startup accounting and pruning scan only the staging
  directory. Unreserved files emitted with staging limits disabled remain supported.
- Breaking: audit reads reject model version 1 and redaction policy 1; removed
  `record.RedactionV1` and read-time upgrades. Applied migrations and stored data
  remain unchanged. Redis job history now requires `retry`; other optional sparse
  counters remain supported.
- Removed the v0.30.0 empty upload-marker remediation. Empty markers use the
  existing unknown-format refusal and remain untouched.
- Installing package journals require supply and activation fields. Completed
  journals without historical evidence or cron defaults still load; removed the
  incomplete-intent compatibility branch.
- Rollback requires a persisted target declaration. Removed topology reconstruction
  and `ROLLBACK_TOPOLOGY_FILE` / supplied-topology request support. Missing
  declarations refuse with `rollback_declaration_missing` and direct the operator
  to deploy a current release. The `serve` maintenance alias remains supported
  because persisted topologies can contain it.
- Updated storage, audit, upload and rollback guidance. Clarified that rendered
  configuration formats re-serialize files and JSON output is compact.

## v0.39.4 — 2026-11-16

- Fixed: `ACTION=tools-plan` refused a feature host with `release_identity` when a retained
  release was built before a reviewed topology or profile change. Retained feature releases
  keep the reviewed declaration they were built with, so tool upgrades now validate them by
  release identity (project, instance, environment, architecture, provenance, inventory)
  instead of requiring the current registered topology. Deploy and rollback reviews are unchanged.
- Fixed: `local.Open` could reject a fresh store with `storage_invalid` when another process
  created the same store concurrently. The unlocked foreign-directory probe now rejects an
  unexpected entry only while the store marker is still absent.

## v0.39.3 — 2026-11-16

- Fixed: a feature role start could intermittently refuse with `feature_runtime_refused: running:
  feature_runtime_identity`, after which cleanup stopped the instance. `execve` switches
  `/proc/<pid>/exe` before it builds the new stack, so the workload's environment briefly
  reads empty and the `INVOCATION_ID` identity check failed on that transient observation.
  The running hook now keeps observing until the existing deadline; a workload that never
  proves its invocation identity still refuses. Install with `ACTION=tools-plan` and
  `ACTION=tools-apply`.

## v0.39.2 — 2026-11-16

- Fixed: a reviewed feature deploy or rollback confirmed minutes after review
  refused `stale_plan` (`Changed observation keys: packages`). Review stored the
  raw unit snapshot, and the root user manager (`user@0.service`) restarts with a
  new MainPID after each SSH session ends. Release review now compares the same
  stable projection as bootstrap plans: configuration of every unit and runtime of
  independently managed services. Foundry's own units, including another
  operation's transient unit, stay exact, so a concurrent operation still
  invalidates the review.
- Upgrade: run `ACTION=tools-plan`/`ACTION=tools-apply` (generation 19), then
  review and confirm the deploy or rollback again. On a feature host every bundle
  change also re-pins `foundry-edge-boot.service` to the new bundle; the plan lists
  it as its one migration step.

## v0.39.1 — 2026-11-16

- Fixed: a feature health failure could stop the entire instance and leave its
  cleanup owner `closed`. Starts rejected that owner, while feature reconciliation
  was unsupported, leaving no same-host rollback path. `ACTION=reconcile` now
  completes a matching full-instance health cleanup after checking its closure
  receipt, workload and operation exit, and current network closure. It leaves
  admission pending and status `stopped`; a reviewed rollback or deploy restores
  the intended running roles while preserving disabled roles and maintenance holds.
- Added: typed runtime helper refusals print the action and safe `DeployError.code`,
  without error details or private paths. The fixed `runtime_v1.py` bytes and tool
  generation 19 are unchanged. Install the bundle with `tools-plan`/`tools-apply`.
- Incident investigation: the original `running` refusal remains unproven. The
  deterministic two-unit hook interleaving retains the shared permit with pending
  selection and an armed cleanup owner, including on the pre-fix admission logic.
  No speculative retry or admission bypass was added. See
  [same-host recovery and incident evidence](docs/guides/host-capabilities-troubleshooting.md#recover-a-closed-health-failure).
- Fixed: the first successful deploy takes an initial full PostgreSQL backup and
  encrypted key/config archive when backups are configured and none has completed,
  for both standard and feature instances. The backup persists one operation UUID
  and requires explicit reconciliation for uncertain outcomes. Backup failure
  records a warning without failing or rolling back the deployment.
- Added: host reports flag `backup_missing` with the full-backup command when no
  completed backup is recorded. Hosts deployed before v0.39.1 should run
  `ACTION=backup-run BACKUP_KIND=full make deploy` now. Later deployments skip the
  initial backup once any backup completes; rollback and recovery are unchanged.

## v0.39.0 — 2026-11-16

- Added: executable-role config trees declare up to 32 files under one directory,
  with nested paths and a shared `HOME` or `XDG_CONFIG_HOME`. Each file reuses the
  existing modes, typed bindings, template rendering, secret handling, and limits.
  Numbered copies receive independent trees. Release review fingerprints every
  file; rollback and recovery prepare the selected release's tree.
- Deploy-tool generation 19 gates config trees on both client and host. Existing
  declarations keep their minimum generation. The tools upgrade advances the
  runtime helper and boot coordinator through the existing upgrade path; no new
  persisted-state migration is required.
- Added an OBS config-tree recipe with writable global and Advanced output profile
  settings, including a one-second x264 keyframe interval.
- Added: Ubuntu 24.04 amd64 KVM deployment acceptance in GitHub Actions, using a
  checksum-pinned official cloud image and the real operator CLI over SSH/sudo.
  Fresh feature and standard topology guests cover bootstrap inspect/prepare,
  two release builds/deployments, healthy placed units, status/logs/report and
  tool planning/application while retaining stock host services and apt hooks.
- Added: explicitly marked disposable acceptance VMs may use the shared acceptance
  helpers and synthetic certificates. The VM path requires an environment opt-in
  and a root-owned, mode-0600 regular marker; production profile restrictions remain.
- Fixed (found by the VM acceptance): a bootstrap plan was invalidated by harmless
  unit churn between review and apply, refusing with `plan_changed`. The plan token
  now binds a stable activation projection: configuration of every unit and runtime
  of independently managed services only. A socket-triggered helper exiting while
  idle after boot (`systemd-fsckd.service`) no longer refuses installation, and
  socket units ignore their listening/running `SubState` flip. A restart or failure
  of a socket-triggered daemon, or its socket stopping, still refuses.
- Changed: package plan and activation refusals now name the changed package part
  (transaction, origin, installed packages) or the first changed units and fields.
- Upgrade: hosts need `ACTION=tools-plan` then `ACTION=tools-apply` (generation 19)
  before using config trees; the plan-token and activation fixes reach a host the
  same way. Fresh bootstraps stage the new tools automatically.

## v0.38.6 — 2026-11-16

- Fixed: package installation on stock Ubuntu cloud hosts still refused finishing
  when stock helpers raced the final activation snapshot. Two cases on a
  DigitalOcean 24.04 droplet: Ubuntu Pro's apt hook starts the static oneshots
  `apt-news.service` and `esm-cache.service` during any `apt-get update`, and
  bus-activated `fwupd.service` pulls in `modprobe@sd_mod.service`. Static
  run-to-completion services (`Type=oneshot`, `RemainAfterExit=no`) now ignore
  runtime state, like static D-Bus services. Other static services, including
  state-holding oneshots with `RemainAfterExit=yes`, may change freely while they
  were inactive, but stopping, failing or restarting an active one still
  refuses. A new instance of a template that existed before installation is not
  unowned activation when it is not running or is a run-to-completion oneshot; a
  running new daemon instance still refuses.
- Recovery for a host whose v0.38.5 prepare stopped on these: pin v0.38.6, run
  `ACTION=tools-plan make deploy` and apply it with `ACTION=tools-apply`, then
  rerun `ACTION=prepare`. The pending package journal resumes unchanged.

## v0.38.5 — 2026-11-16

- Fixed: `make bootstrap ACTION=prepare` no longer refuses package installation
  because stock Ubuntu activates static D-Bus services such as fwupd and
  PackageKit, timer-triggered services run, or SSH sessions cycle the root user
  manager. Plan approval, payload acquisition and installation completion use
  the same activation comparison. Configuration changes and independent service
  runtime changes still refuse installation. Socket- or path-triggered daemons
  such as `ssh.service` and `dbus.service` may start from inactive, but stopping,
  failing or restarting them still refuses installation. Session (`user@N`, `user-runtime-dir@N`)
  and transient units that appear or disappear no longer count as activation
  changes or unowned activation.
- Fixed: pending v0.38.4 package journals retain their snapshot format and supply
  digest and can finish through `make bootstrap ACTION=prepare` after all
  packages are installed; tool generation remains 18. An interrupted prepare has
  already registered its tool bundle, so the resumed plan stops with
  `host_upgrade_required` until the host tools are upgraded. Run
  `ACTION=tools-plan make deploy` and apply that plan with `ACTION=tools-apply`
  first, then rerun `ACTION=prepare`. The upgrade may report an informational
  `pruning_error` for feature hosts; the old bundle is retained.

## v0.38.4 — 2026-11-16

- Fixed: feature projects (topology schema 2/profile schema 3) could not start
  the operator path. `make bootstrap` with `ACTION=inspect` or `ACTION=prepare`
  was refused with `capability_unavailable` before any planning, so a fresh
  production host could not be prepared. Host inspection is now allowed on fresh
  and prepared hosts. Bootstrap stages the candidate tools, so no tools upgrade is
  needed first; tool generation remains 18.
- Clarified: unsupported feature operations now explain their current limitation
  and available next step instead of referring to a future B24 release. The host
  capabilities guide records the complete operator action matrix.
- Added: CLI-to-server regressions and a separate fresh-container operator phase
  in feature acceptance cover inspect/prepare, reviewed deployment, status, logs
  and report while retaining the direct-request scenarios. CI now runs the
  feature acceptance (`feature` mode, Ubuntu 24.04) on every push.
- Fixed (tests): the managed-DNS rollback readiness test failed intermittently on
  freshly booted CI machines. Public opening took its readiness deadline from the
  real clock while the test observed readiness on a simulated clock, so a short
  machine uptime made the deadline look already expired. The test clock now also
  governs public opening. Production readiness was unaffected.
- Added: `DEPLOY_BUILDER_ARCHITECTURE=native|target|amd64|arm64` selects release
  builder userland explicitly. The default follows the Docker server;
  `DOCKER_DEFAULT_PLATFORM` no longer decides it. Non-native builders must pass
  a pinned Ubuntu architecture preflight. The local build record retains the
  selected builder architecture without changing the host release manifest.
  Emulated builders are supported for release builds, for example an amd64
  builder on an Apple-silicon Mac when a release-built artifact needs amd64
  packages. Expect roughly five times the native build time (measured on the
  deploy-acceptance fixture: 511 s emulated amd64 against 111 s native arm64).
- Fixed: builder fingerprints, image tags, BuildKit/container names and cache
  volumes are isolated per architecture. Caches now use
  `foundry-cache-<project-id>-<architecture>`. Existing unsuffixed volumes are
  never removed automatically; after confirming no old builder uses one, remove
  it explicitly with `docker volume rm foundry-cache-<project-id>`.
  Builder images tagged before this release (no architecture prefix) are pruned
  after the next successful build.
- Fixed: rehearsal and acceptance host containers no longer remove the Docker
  engine's amd64/arm64 emulators. Their systemd ran `systemd-binfmt`, which
  unregisters every binary format in the shared engine kernel when a container
  stops. Afterwards an emulated builder failed with `exec format error` until
  the Docker engine restarted. The host image now masks `systemd-binfmt`. If an
  older rehearsal already removed Rosetta, restart Docker Desktop once.

## v0.38.3 — 2026-11-16

- Fixed: units for roles with release-carried artifact views rendered
  `BindReadOnlyPaths="SOURCE:DESTINATION"` as one quoted word, which systemd
  reads as a single missing source path. Such roles failed at namespace setup
  (status 226/NAMESPACE, reported as a skipped exec condition) and never
  started. Views now render as `"SOURCE":"DESTINATION"`. A real-systemd contract
  test starts a unit with an artifact view and checks the service sees the
  bound content. Apply the tools with `ACTION=tools-plan` and `tools-apply`;
  they rewrite existing units, and affected roles start correctly on their next
  start. Tool generation stays 18.

## v0.38.2 — 2026-11-16

- Fixed: a rehearsal storage grant applies only to disks the current runtime
  configures. Reduced CLI runtimes that build from defaults plus one database
  pool, such as `db:seed` and admin recovery commands, no longer fail with
  `storage_invalid: open` when the instance's grant names a disk they do not
  open. A configured granted disk must still be `s3_compatible` with a cap equal
  to `PartBytes`, single-request conditions and conditional create or replace.
  Production, which has no grant, is unaffected.

## v0.38.1 — 2026-11-16

- Fixed: a plain `ACTION=restart` of a stopped feature (schema 2) instance now
  re-enables and starts every declared role and placed copy in dependency order,
  verifies readiness and records `healthy`, as a plain restart already does for
  schema 1. Previously the instance stayed `stopped`. Maintenance holds still keep
  held copies down until `up`; named `ROLE`/`COPY` restarts keep their scope.
- Fixed: `deploy rehearse` provisions upload pools for profiles that declare
  `uploads`. Each pool is a sparse loop-mounted ext4 image sized to its declared
  quota, created before `bootstrap-plan` so production mount, isolation and
  capacity checks run unchanged, and unmounted and removed after the run, including
  on failure or interrupt, unless `--keep-failed` retains a failed run for
  debugging. Evidence records the stand-in as reduced fidelity. Container upload
  acceptance shares the same stand-in.
- Fixed: `deploy rehearse` runs the client's release review before activating a
  schema-3 or feature release, supplying required service and copy secrets from
  the rehearsal bindings' `configuration`. Missing secrets fail with
  `rehearsal_service_secrets_missing` and their names only. The client and
  rehearsal share one review flow; client prompts and output are unchanged.
- Changed: offline `ACTION=validate` and bootstrap planning reject a maintenance
  graph in which a continuing role requires or binds a role declared
  `maintenance: "stop"` (`maintenance_graph`), instead of failing at the first
  release plan. Resuming an existing registration with its unchanged recorded
  topology is not blocked; release planning still refuses that graph.
- Changed: a readiness check with no selected units fails with `readiness_failed`
  instead of `service_selection`.

## v0.38.0 — 2026-11-16

- Added: `http.ExcludeFromCapture()` declares a webhook capture prefix that is
  never recorded. The kernel skips the snapshot, capacity reservation and body
  preread, so the handler runs exactly as without capture and no loss is counted.
  The most specific declaration decides, so a deeper prefix can capture again.
  A request is also skipped when the most specific declaration for its cleaned
  path is an exclusion, covering non-canonical paths that the router redirects or
  rejects. Build rejects an exclusion without a capturing ancestor, an exclusion
  combined with `FullCaptureBody`, and a set with no capturing declaration. Use it
  for callbacks that carry credentials, such as media-server authentication hooks.
- Added: `features.webhook_capture.config.mask_names` adds exact,
  case-insensitive credential names for request headers, query values and
  redacted JSON, form and multipart fields under every prefix, matching outbound
  capture's setting (at most 64 names, each 1 to 128 bytes without control
  characters). Full-mode bodies stay exact; headers and query values use the
  names in both modes. Both capture directions now share one name validator.

## v0.37.0 — 2026-11-15

- Added: numbered custom service copies through profile `placement` counts of
  0–128 per role, with at most 256 units per instance. Each copy has its own unit,
  private TCP ports, Unix sockets, config views, seed files, and state paths.
  `copy_number` resolves its ordinal. Copy 1 keeps existing paths and singleton
  records. Public listeners accept one explicit port per copy, with separate
  nginx routes and firewall claims, exposed through `deployment.PublicListener.Ports`.
- Added: `ROLE` selects all placed copies; `COPY` selects one for stop, restart,
  and logs. Reports, backup coverage, maintenance holds, and recovery selections
  identify each copy. Rollback preserves surviving copies' enablement and restores
  removed copies from recorded enablement evidence. Missing evidence leaves the
  copy disabled. Recovery restores copies in dependency order and preserves holds.
- Changed: copy count changes go through reviewed release plans. Unchanged copies
  keep running. Shrinking proves process exit and network closure before removing
  units and runtime views, and retains persistent state, seed files, and secrets
  for regrowth and rollback. Removed units' failed states are recorded and cleared
  only after proven exit. Concurrent readiness gives each unit its own deadline
  and stability proof from its process-start time, within the group budget.
  Slow probes do not block peers; failure cancels and drains owned probes and commands.
  Journal waits honour deadlines and cancellation; unrecorded failures are reported.
- Added: copy-scoped secrets with `scope: "copy"`, and ordered `copies` bindings
  exposed by Go `deployment.Bindings.Copies`. Bindings return owned snapshots of
  ordinals, endpoints, and optional secret-file paths. Like role secrets, each
  copy's value is readable by all roles of the instance through their shared
  account. Console bindings retain copy endpoints but omit secret-file paths.
  Upgrade consuming binaries before declaring copy bindings.
- Added: opt-in PROXY protocol v1 for public TCP stream listeners through
  `"proxy_protocol": "v1"`. Nginx sends the client address and port to each
  copy's backend for plaintext and edge TLS. Readiness requires a separate
  non-PROXY listener per copy. Private and Unix listeners cannot opt in; inbound
  PROXY and outbound v2 are unsupported. HTTP sites keep forwarded headers.
- Added: managed Cloudflare A and AAAA records for public listener hostnames.
  The profile listener's `dns` object declares `mode: "managed"`, `hostname`,
  `public_addresses`, `proxied: false`, `zone_id`, and `records` containing stable
  `ownership_id` UUIDs, explicit `address` values, and `ttl` values. Records cover
  the declared addresses exactly once. Credentials reuse the certificate owner's
  custody and rotation, with Zone DNS Edit and Zone Read restricted to one zone.
  Reviewed plans bind provider state and recheck it before applying changes.
  Activation and rollback change only owned record IDs after listener closure and
  private health. Listener removal deletes only owned records. Count and port
  changes never write DNS. Recovery retains ownership evidence, restores copies
  before DNS cutover, and starts a fresh public-readiness budget after reconciliation.
- Added: durable DNS mutation intents and read-back reconciliation for uncertain
  create, update, or delete outcomes, without automatic write retries. Unresolved
  outcomes keep public admission closed; reports expose drift and pending admission.
  Definite rejection requires HTTP 4xx, excluding 408, 409, and 429, with
  `success: false` and validation codes drawn only from the 9005/9313 allow-list.
  Other outcomes require read-back. Rejected batches retain applied ownership and
  require proven cleanup before a new reviewed operation. Provider diagnostics
  retain codes and fixed descriptions, never provider free text. Create, update,
  verification, and owned-only deletion passed
  live certification.
- Fixed: disabling framework persistence features retains their migration history
  and checksums. Unrun disabled definitions appear in `disabled_pending` with
  state `pending_feature_disabled`, preserving older deploy parsers. Applied
  disabled history stays `applied`. Re-enablement makes pending definitions runnable.
  Rollback refuses selections containing disabled features before any reversal. Keep disabled
  features' database and schema settings. PostgreSQL cache history also survives
  driver changes. The standard `App.Migrations()` and
  `migrate.New(target.Definitions...)` loop keeps working; new
  `App.MigrationHistory()` includes disabled-only targets for inspection and the
  application testkit. `WithDatabaseScopes` is unchanged, including archive schemas.
- Changed: reduced-fidelity rehearsal accepts attachment policies above the
  stand-in's conditional-write cap at startup, replacing v0.36.0's startup refusal.
  Oversized or unknown-size conditional writes fail before storage I/O with
  `storage.RehearsalLimitExceeded`; application policy maxima remain unchanged.
  The mode requires a validated, root-owned deploy descriptor `rehearsal` block
  and a matching process rehearsal identity. Without an identity, loading is
  dormant; absent or mismatched grants retain strict capabilities. Environment
  variables alone cannot grant the mode. Reports include caps, exceeding policy
  maxima, and runtime refusals without object data. Production storage is unchanged.
- Fixed: artifact downloads follow signed HTTPS redirect targets with queries,
  including GitHub release assets, while preserving address checks, redirect limits,
  and SHA-256 verification. Queries are never logged or persisted. Declared artifact
  pins still refuse queries, credentials, and fragments.
- Added: `ACTION=validate make deploy` checks declarations offline, with optional
  `ENVIRONMENT` selection and `FORMAT=json` diagnostics. It checks project and
  profile identities, topology, placement, listeners, upload routes, shared
  directories, artifact declarations, service templates with synthetic values,
  and rehearsal bindings, and reports the minimum deploy-tool generation.
  It uses no SSH, containers, downloads, private settings, or host state; payloads
  and live readiness still require deployment checks. Example Makefile recipes
  are now silent so recipe echo does not contaminate JSON output.
- Changed: update the application's Foundry-Go pin to v0.37.0. The new deployment
  capabilities require generation 18 on client and host, retained through rollback
  and recovery. From a generation 9–17 host, run `ACTION=tools-plan make deploy`,
  then `ACTION=tools-apply PLAN_TOKEN='<token>' OPERATION='<stable-uuid-v4>' make deploy`.
  After interruption, use `ACTION=upgrade-resume` with the same token and operation
  UUID. Tools upgrades automatically advance and verify the boot coordinator pin
  and install the runtime helper bridge when required. Fresh bootstrap installs
  generation 18. Existing declarations need no changes.

## v0.36.0 — 2026-11-15

- Added: parameterized large-upload routes. Upload ingress `routes` accept the
  HTTP router's own `{name}` syntax, for example
  `/api/admin/v1/profiles/{profile}/media`, so resource-scoped REST upload routes
  receive the large-body limits instead of nginx's default. Each template renders
  an escaped, anchored nginx regex location. A parameter matches exactly one
  non-empty segment and never `.` or `..`. Only allow-listed origin-form request
  targets are admitted: raw fragments, encoded slashes, dot segments, empty
  segments, backslashes, spaces, control bytes and absolute-form targets are
  refused, and sibling paths keep the default limits. Overlapping literal and
  template declarations are rejected. Routes are bounded to 32, with at most eight
  parameters and 2048 bytes each. The router rejects invalid UTF-8 parameters after
  ingress admission, within the same connection-slot and body limits.
- Changed: upload templates require deploy tool generation 17 on client and host,
  kept as the instance floor through rollback and recovery. Literal-only upload
  profiles keep their exact locations and work on generation 16. Release archives
  carry no complete route manifest, so operators still confirm that profile routes
  match the application's registered upload routes.
- Added: a single-server recipe for the five dedicated upload filesystems in the
  deployment guide. One extra block volume is carved into five thick LVM logical
  volumes; thin provisioning is not compliant because overcommit breaks the
  per-pool capacity guarantee.
- Fixed: rehearsal preserves each external disk's certified capabilities. R2 disks
  keep conditional create and replace, and S3-compatible disks keep their declared
  capabilities. Multipart conditions in rehearsal require certification of the
  pinned stand-in image. The pinned VersityGW v1.10.0 is uncertified because its
  multipart listing omits `EncodingType=url`, so rehearsal of R2 policies above
  `PartBytes` needs `"allow_single_request_conditions": ["<disk>"]` in the rehearsal
  bindings and reports reduced fidelity. Without it, rehearsal refuses and names
  the disk and the opt-in. Production is unaffected.
- Added: `run_acceptance.sh --s3-certification-only` runs the conditional multipart
  matrix against the pinned stand-in and keeps digest-bound evidence with a
  bounded first-failure message per case. Ordinary acceptance runs no longer
  depend on it.
- Changed: update the application's Foundry-Go pin to v0.36.0. From a generation
  9–16 host, run `ACTION=tools-plan make deploy`, then
  `ACTION=tools-apply PLAN_TOKEN='<token>' OPERATION='<stable-uuid-v4>' make deploy`.
  Fresh bootstrap installs generation 17. Existing declarations need no changes.

## v0.35.0 — 2026-11-15

- Added: loopback network confinement for roles, declared with
  `"network": {"confinement": "loopback"}`. The role's unit renders
  `IPAddressDeny=any` and `IPAddressAllow=localhost`, so it can reach loopback
  services and Unix sockets but no remote address. Every admitted start and
  readiness check verifies the loaded IPv4 and IPv6 policy and the attached cgroup
  ingress and egress BPF programs; missing support, an unobservable attachment or a
  policy override refuses the start. Recovery rehearsal isolation uses the same
  verifier. The public built-in HTTP role cannot be confined, and confined roles
  cannot declare public listeners.
- Added: wildcard private TCP listeners with `"wildcard": true`, for daemons that
  cannot be told which address to bind. They are accepted only on confined roles.
  Readiness accepts `0.0.0.0`, `[::]` or `*` on the allocated port while keeping
  process identity and ownership checks. The port stays reserved across all host
  addresses and both IP families, including historical allocations, and creates
  no firewall opening or nginx route. Reports list these listeners with their
  confinement and show the live confinement proof separately. Private port
  allocation also skips the shared Redis port.
- Added: disposable shared file directories between roles, declared at the
  topology level under `shared_directories` with `state: "disposable"`,
  `max_bytes`, `writers` and `readers`. Each directory is a size-limited tmpfs
  mount at `/run/foundry/services/<instance UUID>/shared/<name>` with a bounded
  inode count. Writers get read-write access, readers a read-only bind, and roles
  without a grant see an empty view. Granted roles run in private user namespaces
  and the host parent is root-only, so procfs traversal through other processes of
  the instance account cannot reach a cache. Deploy operations and boot prepare the
  mounts in the host namespace before units start; each start verifies the unit's
  own view, and a missing cache fails the unit closed with `226/NAMESPACE`.
  Release or declaration changes discard caches after every old role has stopped,
  and reboot clears them. Reports and backup coverage mark them disposable; their
  contents are never backed up or restored.
- Added: `shared_directory_path` references for argv and environment entries, and
  `deployment.Bindings.SharedDirectory(name)` returning the path, access mode and
  byte limit. Processes without a grant, including console calls made by the deploy
  tool, get `fault.Missing`; one application binary should treat that as "no grant".
  Console calls otherwise keep the HTTP role's bindings. Commands typed in
  `ACTION=shell` still receive no deployment bindings.
- Changed: R2 conditional create and replace now use multipart completion for
  objects above `PartBytes`, up to `MaxObjectBytes`. Live certification passed on
  2026-11-15 for the full create and replace matrix and for ranged and seekable
  reads of a 96 MiB object through the attachments seek reader. Large attachment
  policies on R2 no longer fail validation. The live command and recorded results
  are in the provider evidence.
- Changed: confinement, wildcard listeners and shared directories require deploy
  tool generation 16 on both the client and host, and the instance keeps that floor
  through rollback and recovery. Update the application's Foundry-Go pin to
  v0.35.0. From a generation 9–15 host, run `ACTION=tools-plan make deploy`, then
  `ACTION=tools-apply PLAN_TOKEN='<token>' OPERATION='<stable-uuid-v4>' make deploy`.
  Use `ACTION=upgrade-resume` with the same operation UUID after interruption.
  Fresh bootstrap installs generation 16.
- Changed: existing applications and declarations require no changes. Listeners,
  bindings and descriptors keep their behavior and shapes when the new
  declarations are omitted.
- Fixed: the host-capabilities guide now documents release-carried bundle
  activation through the verified release inventory digest, matching the tool.

## v0.34.0 — 2026-11-15

- Added: private Unix-socket listeners for custom roles, declared with
  `"transport": "unix"` and a socket file name. Providers and consumers share
  `/run/foundry/services/<instance UUID>/sockets`, owned by the instance account
  with mode `0700`. Every admitted start creates or verifies the directory.
  Before a provider starts, preparation removes only its declared socket files
  that refuse connections; live sockets, uncertain liveness, symlinks and other
  file types refuse the start and remain for inspection. Other names are
  untouched. Participating roles receive directory access through `ReadWritePaths`
  with existing sandbox restrictions intact. Unix listeners have no public
  exposure, firewall rules or nginx routes. Sockets are runtime-only and excluded
  from backups; recovery restores their declarations and recreates the directory.
- Added: bounded `unix` readiness for declared listeners. Connection probes run
  as the instance account, refuse symlink substitutions, and verify the connected
  peer's UID and membership in the provider unit's cgroup before reporting ready.
  Peer exit or PID reuse during verification cannot establish readiness.
  Readiness and stale-socket checks work even when the instance account cannot
  read the tool bundle directory. Consumers wait for their providers in dependency
  order, including during recovery.
- Added: explicit socket references in argv and nonsecret environment entries.
  Providers use `listener_socket_directory`, `listener_socket_name` and
  `listener_socket_path`; consumers use `binding_socket_directory`,
  `binding_socket_name` and `binding_socket_path`. These supply the shared
  directory, socket file name and full path without application-side path assembly.
- Added: the `unix` endpoint binding scheme and Unix endpoints through
  `deployment.Bindings.Endpoint`. `deployment.Endpoint` exposes
  `Scheme == deployment.Unix`, `Network() == "unix"`, `Path`, `Directory` and
  `Name`; `URL()` returns a `unix:///...` URL. Unix endpoint bindings require
  provider ordering and count as maintenance prerequisites.
- Changed: Unix declarations require deploy tool generation 15 on both the
  client and host. Update the application's Foundry-Go pin to v0.34.0. From a
  generation 9–14 host, run `ACTION=tools-plan make deploy`, then
  `ACTION=tools-apply PLAN_TOKEN='<token>' OPERATION='<stable-uuid-v4>' make deploy`
  using its existing profile. Older hosts must first reach generation 9.
  Use `ACTION=upgrade-resume` with the same operation UUID after interruption.
  Fresh bootstrap installs generation 15. Selecting Unix capabilities retains
  a generation-15 client requirement across rollback and recovery.
- Changed: existing applications and declarations require no changes. TCP and
  HTTP listeners, bindings and endpoint APIs retain their behavior when Unix
  capabilities are omitted. Hosts keep working with their installed tools until
  upgraded. See the [host capabilities guide](docs/guides/host-capabilities.md)
  for a Wayland compositor and consumer example.

## v0.33.0 — 2026-11-14

- Added: secret configuration templates from release files for daemons that read
  credentials from their own configuration. `rendered-template` produces a
  root-owned mode-0640 file readable by the instance group. `recreate` with a
  declared `format` makes an instance-owned mode-0600 working copy for daemons
  that rewrite their configuration. Every admitted start renders current secrets
  again and replaces the working copy, discarding its edits. `seed-once` refuses
  secret templates so rotation cannot leave an old secret in a persistent copy.
  Relative `path` destinations stay within the prepared config view.
  `directory_environment` sets `HOME` or `XDG_CONFIG_HOME` to the configuration's
  directory; conflicting or duplicate declarations refuse.
- Added: value-only placeholders for declared service secrets and resolved
  bindings: `{{secret.TOKEN_FILE}}`, `{{binding.api.address}}`,
  `{{binding.api.port}}`, `{{binding.api.url}}`, and `{{binding.tool.path}}`.
  Unknown placeholders, undeclared secrets, mismatched binding kinds, and
  unresolved bindings refuse before the workload starts. Templates have no
  expressions, loops, conditions, or application hooks. JSON uses string escaping
  and refuses placeholders in keys. YAML uses double-quoted scalars with escaped
  backslashes, controls, and line separators; multiline scalars, multiline quotes,
  tags, anchors, aliases, directives, and complex keys refuse. INI substitutes raw
  assignment values and refuses controls, Unicode line separators, surrounding
  whitespace, backslashes, quotes, `#`, and `;`, preventing continuation into the
  next assignment. Text treats the entire file as one value and refuses controls
  and Unicode line separators, including a final newline. Secret rotation restarts
  affected enabled, running consumers. Rendered secrets never enter framework
  argv, environment values, unit files, release configuration, logs, reports, or
  public state.
- Added: public listener bindings through `public_listener` role/listener
  declarations and `deployment.Bindings.PublicListener`. Applications receive the
  profile-owned hostname, public port, and addresses with the topology-owned TLS
  mode and transport. Bindings reject private or unplaced listeners, retain
  immutable startup snapshots, and restart consumers when changed.
- Changed: configuration templates and public listener bindings require deploy
  tool generation 14 on both the client and host. Update the application's
  Foundry-Go pin to v0.33.0. From a generation 9–13 host, run
  `ACTION=tools-plan make deploy`, then
  `ACTION=tools-apply PLAN_TOKEN='<token>' OPERATION='<stable-uuid-v4>' make deploy`
  using its existing profile. Older hosts must first reach generation 9.
  Use `ACTION=upgrade-resume` with the same operation UUID after interruption.
  Fresh bootstrap installs generation 14. Selecting either capability retains a
  generation-14 client requirement that application rollback cannot lower.
  Bootstrap planning, release planning, and activation accept registered topology
  projections and verify their checksums.
- Changed: existing applications and declarations require no changes. Existing
  configuration modes, bindings, and descriptors retain their behavior when the
  new capabilities are omitted. Hosts keep working with their installed tools
  until upgraded. See the [host capabilities guide](docs/guides/host-capabilities.md)
  for declarations and worked configuration examples.

## v0.32.0 — 2026-11-14

- Added: B24 release 1 completes the v0.31.0 host capabilities preview while
  retaining topology schema 2, profile schema 3 and the application binding API.
  Feature instances now support service-secret intake and delivery, configuration
  revisions and holds, rollback to feature or legacy releases, reactivation of
  previously selected releases, maintenance down/up, backup configuration/run,
  restore drills and replacement-host recovery. These operations no longer refuse
  solely because the instance declares custom services.
- Added: service secrets through hidden bootstrap/configuration prompts,
  `FOUNDRY_SECRET_CONFIG_FILE` for automation and SSH stdin. Declared `_FILE`
  variables, explicit file-path arguments and per-start configuration references
  receive root-owned mode-0640 snapshots readable by the instance group. Required
  values are collected during release planning before services stop. Unknown names
  and namespace collisions refuse; secret values never enter argv, unit files,
  release configuration, logs or public state. `ACTION=config` rotates secrets
  through configuration revisions, restarting only affected enabled, running
  services and preserving stopped services, unchanged processes and exposure.
- Added: target-owned, credential-preserving rollback and release reactivation.
  Every activated legacy or feature release retains its validated topology and
  profile, keyed by archive and topology digests. Older targets can supply
  `ROLLBACK_TOPOLOGY_FILE`; its hash must match the target's `topology_sha256`.
  Missing or mismatched declarations refuse before stopping services, and the
  current topology is never a substitute. Rollback keeps current credentials and
  the complete keyring, never restores old secret snapshots, and neither reverses
  migrations nor runs seeders. It preserves surviving enablement and restores
  removed roles only with recorded enablement evidence; worker configuration comes
  from the target release. Targets without a recorded archive digest retain their
  imported declaration under the retained manifest digest instead.
- Added: application configuration revisions with private file aliases,
  `config:inspect`/`config:check`, storage validation and Redis grant reconciliation.
  A published configuration whose startup fails is `failed_applied`; affected
  workloads remain held until cleanup proves closure and corrective configuration
  or compatible rollback passes readiness. Rollback uses the hold's recorded
  running set, and failed recovery of that set keeps the hold. Unknown publication
  or cleanup outcomes remain unresolved rather than implying restored credentials.
- Added: maintenance `down`/`up` with persistent per-copy holds that survive deploy,
  restart and reboot without changing systemd enablement. Down closes and stops
  only `maintenance: "stop"` roles; HTTP and continuing roles retain their processes
  and exposure. Up restores previously running copies that remain declared and
  enabled. Every `requires` prerequisite and endpoint-binding provider of HTTP or
  another continuing role must also continue; executable bindings name installed
  files and create no maintenance prerequisite. `continue` is accepted alongside
  `serve`. Shared `artisan down`/`up` changes reconcile on subsequent operations;
  unavailable shared state never clears holds. Restore drills and other no-start
  operations reconcile only downward or do nothing. Changing a held role to
  continue requires successful restoration or retention of its hold.
- Added: release-carried platform artifacts beneath `deploy/artifacts/`, optionally
  produced by an explicit build argument vector. The builder records payload
  SHA-256 in the release inventory without requiring a download URL. Immutable
  publication, bundle exports, platform verification and package-version ABI
  checks still apply. Missing, linked, overlapping or stale build outputs refuse;
  existing HTTPS artifact declarations are unchanged.
- Added: `ENVIRONMENT=acceptance-local go tool foundry deploy rehearse` exercises
  any application's own acceptance profile and archive through bootstrap,
  activation, readiness, reports, stop and restart in disposable Ubuntu 24.04 or
  26.04 containers. Supply `--archive /absolute/path/to/app.tar.gz` or let the normal
  builder create it. Native amd64/arm64 execution uses isolated runtime networking,
  synthetic credentials and certificates, and separate TCP/TLS/source-denial peers.
  Evidence records outcomes and cleanup; `--keep-failed` retains failed runs for
  inspection. External storage requires explicit stand-in bindings, and other
  production dependencies are not reachable during runtime.
- Added: feature backups include encrypted deployment declarations and current
  service-secret snapshots, with live systemd enablement and maintenance holds.
  Receipts distinguish successful supported components from complete instance
  coverage. Disposable state is excluded; local-unprotected state blocks complete
  coverage and takeover. External state can declare `recovery_owner`, naming the
  party responsible without claiming Foundry copied or restored it. Omitted owners
  retain incomplete-coverage findings. Database restore drills use an isolated
  PostgreSQL Unix socket, start no custom services and expose no network listeners;
  they do not claim application or external-state recovery.
- Added: replacement-host takeover of the exact archived release, with explicit
  public-address bindings, confirmed old-server stop and private readiness before
  public opening. It preserves actual enablement and holds, including an empty
  enabled set, and validates restored schema and credentials without migration or
  seeding. Successful takeover persists the effective replacement profile while
  retaining the original declaration as source evidence, including in later
  backups. External DNS instructions follow private health; host readiness and
  traffic cutover remain separate. Interrupted activation retains cleanup
  obligations and refuses blind replay.
- Added: custom HTTP prerequisites may declare `recovery_rehearsal_safe: true`
  for backup-recovery rehearsal; the default is false. Only HTTP and its safe
  prerequisite closure run. Custom roles receive `IPAddressDeny=any` and
  `IPAddressAllow=localhost`, with effective policy and attached cgroup BPF filters
  verified before execution. Unproven isolation or an unsafe prerequisite refuses;
  other roles stay stopped and public listeners remain closed. HTTP and legacy
  rehearsal behavior is unchanged. Both new topology fields preserve existing
  declaration digests when omitted.
- Changed: systemd enablement is the authority for feature startup, restart and
  reporting. Units stay enabled after deployment and start at boot with declared
  `After=` ordering; public traffic opens only after the enabled, unheld set passes
  readiness. `requires` does not create `Wants=`/`Requires=` links that start disabled
  units. After upgrading a committed v0.31.0 instance, the next privileged instance
  action enables only its currently running units without starting anything or
  enabling stopped units. `ACTION=status` reports this migration. Deliberate stop
  and disable choices remain honored.
- Changed: release 1 operations require deploy tool generation 13. Generation-12
  hosts keep working with their installed tools until upgraded. Update the
  application's Foundry-Go pin to v0.32.0. From a generation 9–12 host, run
  `ACTION=tools-plan make deploy`, then
  `ACTION=tools-apply PLAN_TOKEN='<token>' OPERATION='<stable-uuid-v4>' make deploy`
  using its existing profile; generation-12 feature instances keep schema 3.
  Older hosts must first reach generation 9. Use `ACTION=upgrade-resume` with the
  same operation UUID after interruption. Fresh bootstrap installs generation 13;
  enablement adoption or a release-1 transition sets a generation-13 client floor
  that application rollback cannot lower.
- Changed: multiple service copies and wrappers, managed application DNS,
  PROXY protocol and UDP listeners remain outside release 1 and are planned for
  B24 release 2. Encryption/backup credential rotation, named lifecycle operations,
  changed reprovisioning, newly required packages at activation, feature pruning,
  host capacity changes involving features and automatic interrupted-operation
  reconciliation remain unsupported. Bundle consumers still require matching
  package-version ABI evidence; artifact formats remain `file` and `tar.gz`.
  See the [host capabilities guide](docs/guides/host-capabilities.md) for declarations,
  prerequisites, upgrade commands and recovery limits.
- Fixed: feature backups archive the selected runtime environment instead of the
  bootstrap environment. Recovery checks the HTTP allocation against the archived
  resolution and preserves feature ports through replacement-host setup; legacy
  allocation bounds are unchanged.
- Fixed: feature and legacy HTTP readiness accept maintenance rejection only while
  the shared record is confirmed down. Continuing custom services retain their
  declared probes, held services are excluded, and up clears the shared pause
  before normal readiness. Reports distinguish maintenance rejection from other
  HTTP failures.
- Fixed: feature runtime environments derive scheduler enablement from placed
  roles, overriding release defaults when no scheduler is placed. Legacy
  environment rendering is unchanged. Acceptance maintenance commands reuse the
  application's schedule declarations when the scheduler is enabled.
- Fixed: deployment and independent cleanup stop active services even when their
  unit files have been removed. A missing unit skips stop only after complete exit
  proof; every attempted stop still requires verified process and cgroup exit.
- Fixed: first feature activation and cleanup handle units that have not yet been
  installed by proving empty runtime state before skipping their stop. Initial
  validation failures permit a fresh review only after cleanup proves closure and
  confirms publication never began. Private operation command journals record
  command names, systemctl subcommands, units and exit status without arguments,
  stdout or stderr content.
- Fixed: reviewed feature activation excludes only its verified operation executor
  from the systemd activation comparison, so starting the executor does not
  invalidate its own release plan. Concurrent host changes still refuse with
  `stale_plan`; the error and private operation journal list changed observation
  key names without values.
- Fixed: missing or slow external DNS no longer aborts feature release planning.
  Plans and reports show required A/AAAA records with `resolved`, `unresolved` or
  `unavailable` observations. Lookups have a two-second deadline and timed-out
  resolver processes are reaped. DNS answers do not determine readiness or exposure,
  and changed answers do not invalidate a release plan. Selective configuration
  transitions also retain valid boot identities and require fresh admission for
  replacement processes; whole-instance restart remains supported afterward.

## v0.31.0 — 2026-11-14

- Added: generation-12 host capabilities preview with topology schema 2 and
  environment profile schema 3. Applications declare distribution packages,
  SHA-256-pinned platform artifacts and bundles, single-instance custom services,
  typed argv, resource limits, state policy and readiness dependencies. Package
  defaults stay masked until explicitly handed to a framework service owner;
  declaring an executable dependency does not start a daemon. Service-local bundle
  views remain protected, and configuration is prepared per start with immutable,
  rendered JSON, recreate and seed-once modes.
- Added: `deployment.LoadBindings` supplies immutable, typed endpoint, executable
  and bundle bindings from the invocation's role descriptor. Missing names and
  invalid explicit descriptors return errors. Journaled effective environments
  keep the application's private HTTP allocation aligned with its bindings.
  Persistent boot admission, dependency-ordered startup and whole-set readiness
  checks precede public opening. Incomplete operations close exposure and stop
  workloads through independently pinned cleanup; unresolved cleanup blocks
  subsequent starts. Whole-instance restart and stop, role logs and per-instance
  listener reports are supported.
- Added: public TCP through nginx stream with `tls: edge` termination or explicit
  unencrypted `tls: none`. Both require `authentication: true`: the service must
  authenticate and authorize clients itself. Profile bindings select public ports,
  source CIDRs and external DNS-only hostnames. Active default-deny UFW enforces
  closure before activation and after stop on supported nft and legacy backends,
  for IPv4 and IPv6. Bootstrap does not enable/reset UFW or adopt foreign allows.
  Docker DNS and outbound masquerade NAT rules can coexist; inbound DNAT/REDIRECT
  that can match a claimed port, ambiguous rules and unknown hooks refuse.
  Proven-disjoint NAT rules are accepted. Foundry does not publish Docker ports
  or configure upstream NAT; declared addresses must belong to the host namespace.
- Changed: feature operations outside the preview fail with explicit capability
  errors naming the post-preview B24 lifecycle release. Refusals cover rollback
  to previous feature or legacy releases (including reactivation of a previously
  selected noncurrent release), configuration changes/holds, key rotation, both
  maintenance `down` and `up`, named lifecycle operations, interrupted-operation
  reconciliation/recovery, custom-service secret intake, and bundles without
  matching package-version ABI evidence. Changed reprovisioning of selected
  profiles, package requirements or owned network/boot files also refuses, as do
  missing package requirements at activation, feature release/artifact pruning,
  host capacity changes involving features, and feature backup configuration/run
  and restore drills. Helper pruning retains every feature helper bundle and
  upgrade journal with a capability diagnostic; invocation/view bounds still
  apply. Neither direction of maintenance mutates a feature instance.
- Changed: wrappers, counts above one, ordinals other than one, PROXY protocol and
  managed application DNS remain B24 release-2 capabilities. UDP listeners and
  artifact formats other than `file` and `tar.gz` are unsupported, with no numbered
  release promise. Existing applications and generation 9–11 hosts retain their
  behavior, including upload provisioning. On an existing bound host, run
  `ACTION=tools-plan make deploy`, then `ACTION=tools-apply make deploy` with the
  reviewed `PLAN_TOKEN` and stable `OPERATION` UUID using its legacy profile before
  adopting schema 3. Fresh bootstrap installs the pinned generation-12 tools.
  See the [host capabilities consumer guide](docs/guides/host-capabilities.md)
  for declarations, authentication responsibilities, prerequisites and commands.
- Fixed: unchanged public TCP re-bootstrap validates owned runtime exposure;
  shared boot coordinators retain verified bundle pins across tool upgrades.
  Bootstrap checks ownership before network mutation and safely hands off the
  framework Redis template while retaining masks on stock defaults. Custom units
  use valid absolute working directories, and privileged preparation assigns
  explicit traversal modes and ownership under restrictive umasks. The feature
  acceptance scenario uses the package-owned `/usr/bin/jq` executable, avoiding
  Ubuntu 26.04's changed ownership of `sha256sum`.
- Fixed (v0.30.0 regression): constructing an HTTP upload pool no longer claims its directory or leaves
  an ownership marker after inspection commands such as `route:list` and
  `config:check`. The HTTP server claims each referenced pool before serving with
  an exclusive kernel lock and a versioned ownership marker. It reconciles
  captures only with a free lock and a current-format marker, or no marker, and
  releases ownership after drain. A live lock holder or another server using the
  same pool object refuses startup; servers close only pools they acquired.
  Framework-hosted applications need no wiring changes, and existing
  `pool.Close()` shutdown hooks remain valid. Public `pool.Claim()` stays
  idempotent for native hosting; a manual claim and a framework server must not
  share a pool.
- Upgrade: empty v0.30.0 ownership markers refuse startup without changing the
  marker or captures because those owners held no kernel lock. Stop every
  v0.30.0 server using the directory, then remove its `.foundry-upload-owner`
  marker once. The next startup writes the current format and reconciles the
  captures. Current-format stale markers recover automatically.
- Fixed: artifact publication renames an unpacked tree while it is still
  owner-writable and seals it read-only afterwards. Some macOS releases refused
  renaming a read-only directory. An interrupted publication completes its seal on
  the next attempt; the tree contents stay immutable and are reverified.

## v0.30.0 — 2026-11-14

- Added: application-declared large opaque attachments through `Policy.MaxBytes`
  and `MaxStoredBytes`, including 512 MiB collections. Large-policy preparation,
  slot acceptance and URL imports share a one-pass spool that counts bytes,
  computes SHA-256 and captures the media-detection prefix. Configure
  `attachments.Config.TempDirectory` through
  `features.attachments.config.temp_directory` and provision a private writable
  volume with enough capacity. Empty retains the OS temporary-directory default.
  Small policies keep their bounded in-memory path; image/variant processing and
  byte-returning APIs retain the 64 MiB `MaxBufferedBytes` ceiling.
  `MaxUploadBytes` remains its compatibility alias. Above 64 MiB, detection uses
  the bounded prefix: JSON/text hints do not specialize content and ZIP stays
  generic ZIP. Declare matching generic media rules for large files.
- Added: typed `Collection.OpenSeek` for pinned, lazy ranged reads and HTTP
  downloads. Full `Open` reads stream and verify persisted size and SHA-256 at
  EOF; early close and partial ranges do not establish whole-object integrity.
  Checksum-fallback reconciliation and explicit settlement stream historical
  originals even after an upload policy is lowered. Cancellation or incomplete
  verification leaves intents unresolved. Variant generation rejects oversized
  historical originals before opening storage; streaming reads and retirement
  remain available.
- Added: `attachments.Config.MaxLargeActive` limits large policies before shared
  mutation admission, reserving capacity for small policies when set below
  `MaxActive`. Zero retains shared admission. Reservations cover source open,
  capture, publication, source close and cleanup; shutdown drains admitted work.
  Large policies validate disk object-size and conditional-create capabilities
  during manager construction. Align policy, disk, request and timeout limits
  before enabling them.
- Changed: attachment migration `000003_expand_original_size` permits nonnegative
  original sizes without rewriting historical migrations or variant limits.
  Behaviour change: apply this migration to every attachment store and deploy
  capable readers and reconcilers everywhere before enabling large policies.
  Old runtimes cannot read large rows, including cleaned tombstones; retiring
  attachments does not make a runtime downgrade safe.
- Added: multipart upload pools and typed `application.Settings.HTTP.Uploads`
  settings. Admission reserves a slot and the declared encoded-body bytes before
  middleware, authentication or capture, with separate large-request handler
  capacity. Exhaustion returns 503 with `Retry-After: 1`, without an admission
  queue. Reservations last through actual cleanup; failed cleanup stays charged.
  Configure independent request, attachment, staging and small-request capacity;
  configured application assembly forwards attachment and local-staging sublimits
  to their existing owners. Existing routes without upload admission retain
  their limits and behavior.
- Fixed: admitted multipart uploads enforce the total route deadline while
  reading progressing or trickling bodies. Idle deadlines limit inactivity;
  progress does not restart the total budget. Behaviour change: a body still
  arriving at that deadline is rejected with 408 before publication, and capacity
  is released after cleanup. Compression and ETags preserve the terminal timeout
  response. The framework server also retains timeout evidence across chunked
  trailer parsing; native servers, including direct TLS hosting, retain ordinary
  body-read timeout detection. Genuine client disconnects still abort delivery.
- Added: `local.Config.Staging` and `infrastructure.LocalDiskSettings.Staging`
  enforce one managed-root slot and byte budget across processes. Reservations
  live under `.foundry-staging`, with short cross-process admission locking;
  unknown-length writes reserve `MaxObjectBytes`. Exhaustion rejects promptly,
  while known small writes retain separate admission. Failed cleanup and crashed
  writers remain charged until pruning. Publication remains an atomic rename;
  published-object listing and `MaxScan` exclude the staging directory.
  Behaviour change: first startup migrates abandoned legacy staging files before
  admitting writes and durably records completion. Drain all writers using the
  old layout before upgrading a shared root. Later starts scan only staging.
  Use identical staging limits across processes, keep disk `MaxActive` above the
  staging slot cap, and reserve space for published objects and metadata as well
  as staging. Zero staging limits preserve unrestricted staging admission.
- Added: deploy tool generation 11 upload locations with aggregate nginx
  admission, request buffering disabled, HTTP/1.1 upstream proxying, no proxy
  replay, and explicit total and idle budgets. Upload locations set
  `lingering_time` to the smaller of five seconds and the declared request total;
  `lingering_timeout` is also capped by client-body idle time. This bounds
  post-response body draining even after the application releases its slot.
  Ordinary locations are unchanged. Upgrade hosts with
  `ACTION=tools-plan make deploy`, then apply the reviewed plan with
  `ACTION=tools-apply` and its `PLAN_TOKEN` and `OPERATION` before using upload
  settings. Deploying the application alone does not upgrade installed tools.
- Changed: large conditional publication uses bounded multipart transfer on AWS
  and explicitly capable compatible backends. R2 retains its shared
  `ConditionalWriteMaxBytes` restriction, equal to configured `PartBytes`, until
  live conditional create and replace certification both pass. No production
  bypass is provided; policies exceeding that capability are rejected.
  Local and container acceptance do not certify R2. See the
  resource and provider acceptance record.

## v0.29.0 — 2026-11-13

- Fixed: multipart upload detection shares the framework media detector's ISO
  base media brands with attachment publication, recognizing QuickTime/MOV,
  additional MP4 brands, AVIF, HEIC/HEIF, M4A and 3GPP. Matching file-kind rules
  can now accept these types instead of generic binary (or MP4 for overlapping
  brands). Detection still requires a complete leading `ftyp` box within the
  existing 512-byte sniff prefix. Client MIME hints remain untrusted and do not
  select upload types. Non-ISO detection, including generic ZIP/Office and
  text/XML types with charset parameters, and exact extension/type matching are
  unchanged; attachment-only container/text specialization remains separate.
  Behaviour change: broad rules such as `image/*` now accept AVIF and HEIC/HEIF
  uploads that were rejected as generic binary before, matching attachments;
  narrow a rule if its image pipeline cannot decode them.

## v0.28.1 — 2026-11-13

- Docs: the migration guide states the origin convention. Framework packages use
  `foundry.*`, plugins receive `plugin.<id>`, and applications use `app` or
  `app.<area>`. Origins are permanent and live in one application's database, so
  product names stay out of them. No code changes.

## v0.28.0 — 2026-11-13

- Added: typed per-expression text collation with `expr.Collation`, `CollationC`,
  `CollationUnicode`, `ICUCollation`, and the four `Collate` variants, preserving
  named string types and codecs in ordering, comparisons and text filters.
  Names are validated at query build and rendered as quoted identifiers.
- Added: `features.reports.config.text_collation` applies one collation to every
  collatable text sort, default sort and export of an application's data tables.
  Empty keeps database ordering; explicit expression collations win; stable
  tie-breakers and DISTINCT report sources are unchanged. The datatable module
  verifies the collation at boot (`Manager.CheckCollation`), so a missing one
  fails startup instead of every sorted request.
- Added: `codec.WithoutCollation` marks text codecs for native PostgreSQL enums
  and other non-collatable types. Projections keep the mark, and any composed
  result with a marked input is non-collatable, so the framework never emits
  `COLLATE` that PostgreSQL rejects.
- Added: typed endpoint request headers through `HeaderParam` and
  `OptionalHeaderParam` in the existing parameter type, and `header:"Name"` tags
  on `//foundry:query` DTOs. Binding preserves presence and source separation,
  validates ASCII single values with bounded `/headers/...` diagnostics, and adds
  declared names to `Vary`. Framework-owned names are reserved. `ValidateHeaders`
  adds semantic rules; `EncodeRequestHeaders` creates owned outbound headers.
  Header inputs use idempotency fingerprint v2; header-free operations keep v1.
  CORS stays explicitly configured.
- Changed: manifest version 11 adds a `headers` collection per operation,
  exported as OpenAPI `in: header` parameters and a typed `headers` member on
  generated TypeScript requests. The runtime validates header values, rejects raw
  headers that collide with declared ones, and session helpers refuse required
  headers. Regenerate clients with the matching framework; TypeScript now
  reserves `Headers`, `Fields`, `Values` and `RequestHeaderLimits` as module names.
- Fixed: test-owned PostgreSQL namespaces and Redis keys are released when a test
  skips; previously a skip after setup leaked them.

## v0.27.0 — 2026-11-13

- Added: typed `http.CSPAllowlist`, `CSPPresetCloudflareWebAnalytics`, and
  `ApplyCSPAllowlist`, configured through `application.HTTPSettings.CSPAllowlist`.
  Defaults remain empty. Exact HTTPS origins extend explicit script, connect,
  image, and frame directives without mutating callers or repeating hosts.
  Script additions pin an inherited worker policy to the original script sources.
  Invalid settings fail before resources open; maintenance pages keep their strict CSP.

## v0.26.0 — 2026-11-13

- Fixed: generated portal sessions cancel timed-out Web Lock and in-tab renewal
  waits, allowing the next call to renew without sending a refresh or marking an
  unsent rotation uncertain. Granted refresh aborts still invalidate the session.
- Added: generated Fetch requests with absent/string bodies default to a 30-second
  response-header deadline. `ClientOptions.requestTimeoutMs` changes it; 0 disables
  it. Blob/stream uploads and response body streaming are exempt. Native
  `TimeoutError` failures identify unknown mutation outcomes and never trigger
  automatic retries.

## v0.25.0 — 2026-11-12

- Added: `testkit/redis.Cleanup` and `CleanupNamespace` remove only a passing test's
  exact Redis key prefixes after shutdown. Failed or panicking tests retain keys,
  as does `FOUNDRY_TEST_KEEP_REDIS_KEYS=1`. Cleanup uses bounded SCAN/UNLINK batches
  and reports failures. Framework and consumer Redis tests register scoped cleanup.

## v0.24.0 — 2026-11-12

- Removed: `--field-docs` from generation and scaffold commands, the managed-note
  retirement bridge and its recovery paths. Retired source-edit journals now fail
  with a typed error and retain staging for reconciliation.
- Removed: per-release client contract cohorts and their historical integrity sweeps.
  Current-output drift checks and `make publish-client-contracts` remain.
- Removed: the one-off cursor contract publisher and its baseline fallback, plus
  unreachable generator, adapter and test helpers.
- Changed: deploy acceptance packages the candidate checkout through a private module
  proxy and tests a published generation-9 baseline, including equal-bundle no-ops.
  Tool generation is 10, preventing older generation-9 tools from bypassing retired
  bundle history. The host upgrade floor is 9; the client floor remains 1, and
  generation-9 clients remain supported for ordinary deployments.
- Changed: tool pruning removes completed journals for retired bundles after atomically
  recording retirement history in a validated ledger. Active journals retain replay
  idempotence; retired bundles remain forbidden after cleanup. Obsolete journals
  move atomically into a private deletion area before removal, so retries recover
  after rename or partial deletion, including a removed intent file.
- Changed: corrected current generation, lifecycle, deployment, jobs, storage,
  manifest, dependency and milestone documentation; dated evidence is retained.

## v0.23.2 — 2026-11-12

- Dependencies: aws-sdk-go-v2 1.48.0, S3 1.114.10 and credentials 1.21.0. The SDK's
  standard retryer now uses AWS Retry Behavior 2.1 (50 ms backoff base, 1 s for
  throttling, honors `x-amz-retry-after`). S3 mutations remain single-attempt; replayable
  S3 reads keep their configured attempt count with the new backoff. No API changes.

## v0.23.1 — 2026-11-12

- Dependencies: `github.com/jackc/pgx/v5` 5.12.0, which fixes GHSA-j38q-h3ph-jjpq
  (SQL injection in simple-protocol batches) and GHSA-95fj-3fxw-g62g
  (`require_auth`/`channel_binding` bypass without full TLS verification). Foundry-Go
  sends no batches and deployments use `verify-full`, so neither was reachable here;
  the update still removes the vulnerable versions from consumers' module graphs.
- Dependencies: aws-sdk-go-v2 credentials 1.20.15 and S3 1.114.8, phonenumbers 2.0.16,
  brotli 1.2.8; TypeScript tooling jsdom 31.0.0 and vue 3.5.45. No API changes.

## v0.23.0 — 2026-11-12

- Changed: every job envelope writes format 3 with optional trace. Readers reject
  omitted versions and formats 1/2. `jobs.ExtendedEnvelope` is renamed to
  `jobs.CurrentEnvelopeVersion`; `EnvelopeV1` and `TracedEnvelope` are removed.
- Removed: Redis embedded-envelope reads, terminal workflow-member detachment
  from independent finished indexes, and missing catch/finally normalization.
  Layout-3 enforcement, quarantine and current sparse-field defaults remain.
- Removed: old `foundry-attachment-variants/<scope>/<id>` key support.
- Removed: deploy `result` metadata normalization, backup receipt freshness
  fallback and missing journal configuration-revision fallback. Deploy tool
  generation increases from 8 to 9; protocol, upgrade floors and release archive
  format stay unchanged. `outcome: failed_applied` remains a current outcome.
- Operator action: v0.22.x and earlier still wrote envelope formats 1/2. Before
  activating this release, convert retained envelopes in queues, workflows, outbox
  rows and failed-job archives to format 3 while publishers and workers are
  stopped. Format 3 is a superset, so conversion only sets `envelope_version` to 3.
  No migration command is provided. Rolling back to v0.17.0 or later stays safe:
  those readers accept format 3.

## v0.22.1 — 2026-11-11

- Fixed: deploy-tool `ACTION=logs FOLLOW=yes` no longer allocates a remote terminal,
  so Ctrl-C ends the local session quietly instead of reporting a dropped SSH
  connection. Local CLI only; servers stay on tool generation 8.

## v0.22.0 — 2026-11-11

**Server shell and server-side artisan.** `ACTION=shell` opens an SSH shell in the
current release, where a bare `./artisan down`, `./artisan up` or
`./artisan maintenance:status` works like the deploy tool's own invocation.

- Added: `maintenance:status [--format text|json]`, the third declaration from
  `application.MaintenanceCommands()`. It reads the shared store and prints
  `{"down":true,"since":"..."}` or `{"down":false}`.
- Added: package `deployment`. `Detect` reads the release's
  `config/deploy-runtime.json` beside the executable; `Runtime.Enter` re-executes
  through `runuser` as the application user when started as root, otherwise enters
  the work directory and defaults `WEB__PUBLIC_DIR`. Applications call it only when
  neither `--config` nor `--env-file` is given.
- Added: deploy-tool `ACTION=shell`, an interactive SSH session with the saved
  connection settings and strict host-key checking, landing in the current release.
- Added: deploy-tool `ACTION=logs LINES=1..2000` with a default of 100 and a 4 MiB
  snapshot response limit; `FOLLOW=yes` streams over the saved SSH connection
  until Ctrl-C. Included in generation 8.
- Added: the server tool writes `config/deploy-runtime.json` (instance, user, env
  file, work directory) into each release it unpacks or activates; the archive
  format is unchanged.
- Changed: deploy-tool readiness, `status` and root reports read maintenance from the
  release's `maintenance:status`, so a `down` issued from a server shell keeps deploys
  and restarts working. `down` and `up` no longer read or write host state; a
  generation-7 maintenance record is dropped on load. Non-root reports name an
  unavailable probe only when readiness is false.
- Upgrade: install deploy-tool generation 8 with `tools-plan` and `tools-apply`.
  Applications register the third maintenance declaration and call
  `deployment.Detect` before loading configuration; Starter shows the wiring. Deploy
  a release built by this version with the updated server tool to get the descriptor
  and the status probe.

## v0.21.0 — 2026-11-11

**Browser maintenance page.** Browsers receive a built-in, brand-less HTML page
while HTTP maintenance is paused. API clients keep the standard JSON error envelope.

- Added: 503 HTML maintenance responses for GET/HEAD requests to an extensionless
  path whose bounded `Accept` explicitly lists `text/html` with `q>0`. The page
  escapes the operator message and uses a default notice when it is empty.
- Added: `Vary: Accept` on both paused representations and a Content Security Policy
  on HTML allowing only the built-in style by its SHA-256 hash. Both preserve
  configured `Retry-After`; HEAD sends headers only.
- Upgrade: no code change. Repin applications and redeploy; browsers now see HTML
  instead of JSON while down. Bypass exchange, exemptions and draining are unchanged.

## v0.20.0 — 2026-11-11

**Maintenance mode through the deploy tool.** Repin applications, register
`application.MaintenanceCommands()` with a shared `maintenance.store`, upgrade each
server with `tools-plan`/`tools-apply`, then redeploy.

- Added: deploy-tool `ACTION=down` and `ACTION=up` maintenance actions with confirmed,
  validated parameters and a bypass path returned only once. Deploy, restart,
  configuration restart, reconciliation and rollback use liveness while maintenance
  is recorded; `up` verifies readiness without rolling back on failure.
- Added: `--format text|json` for `application.MaintenanceCommands()`. Text remains
  the default; JSON reports `down` and includes `bypass_path` only for a generated secret.
- Upgrade: deploy tool generation 7. Run `ACTION=tools-plan`, then `ACTION=tools-apply`
  with the reviewed plan before the next deploy. Apps must register
  `application.MaintenanceCommands()` with a shared `maintenance.store` and be built
  on Foundry-Go v0.20.0 or later for these actions. The host upgrade floor stays at
  generation 6; minimum client generation remains 1.

## v0.19.0 — 2026-11-11

**Outbound HTTP capture.** Repin applications, regenerate settings and client contracts, apply
the new framework migration before serving, and redeploy; mount the viewer and register the
prune command where developers need them.

- Security: the framework toolchain is Go 1.27.4 for GO-2026-6859 (`net/http`), and deploy builds gain a
  reviewed `golang:1.27.4` image pin. Applications set `go 1.27.4` in `go.mod` so production builds use it;
  the deploy builder selects its Go image from that line.

- Added: outbound capture. Inside an application with a database, every attempt of a client
  built by `httpclient.Module` (settings-named clients, application modules and the framework
  features that borrow them) is stored in `foundry_outbound_captures` with no call-site code:
  time, client, call line, final request headers, response status and headers, both bodies,
  connection facts, one closed `result` and the inbound request that caused the call. Rows are
  per wire attempt and grouped by `operation_id`; calls that never reached the wire are attempt
  `0`. Capture never adds a read, changes bytes or retries, and never fails a call.
- Added: `httpclient/capture` with `capture.Routes(group, store, guard, access...)` for a
  guarded, `no-store` list and detail viewer, `Services.OutboundCaptures()`, the
  `outbound-captures prune` command through `application.OutboundCaptureCommand()`, retention
  by age and per-client row cap, and `features.outbound_capture` settings (`enabled`,
  `database`, `schema`, `config.*` with a deny-list in `config.exclude` and extra masked names
  in `config.mask_names`). Settings only reduce capture. Apply the framework migration
  `foundry.outbound_capture/000001_create_outbound_captures`.
- Added: `Builder.FullOutboundCapture(clients...)` stores exact bodies for named clients
  (`config.force_redacted` overrides it), and `httpclient.Request.WithoutBodyCapture()` keeps a
  call's row but stores neither body.
- Changed: webhook capture masks request headers, query values and body fields with the
  credential-name rule it now shares with outbound capture, which adds the word `auth`, a final
  word `key` (not `Idempotency-Key`) and joined names such as `subscriptionkey`. Credential
  query and fragment values inside URL-valued request headers (`Location`, `Content-Location`,
  `Referer`, `Link`, `Refresh`) and multipart value parts without a form name are masked too.
  Response headers stay unmasked.
- Changed: both capture writers retry a batch that still fails one row at a time, so a row the
  table rejects is the only capture lost.
- Removed: `webhook/capture.Command`, `ParsePrune` and `PruneCommand`;
  `application.WebhookCaptureCommand()` declares the same command. `capture.NewRecorder` and
  `http.WithWebhookCapture` take the shared generic recorder type.

## v0.18.0 — 2026-11-11

**Webhook capture stores response headers.** Repin applications, regenerate client contracts,
apply the new framework migration before serving and redeploy; hosts keep the v0.17.0 tool bundle.

- Added: `capture.CapturedRequestDetail.ResponseHeaders`. Each capture stores the header map the
  application had set when the response was committed, including headers of an implicit `200`
  from a handler that wrote nothing. Values are not masked; `Set-Cookie` and returned tokens are
  stored as sent. Headers net/http adds afterwards (`Date`, `Content-Length`, a sniffed
  `Content-Type`) are not included. A cut header list marks `response_metadata_truncated`.
- Added: framework migration `foundry.webhook_capture/000002_add_response_headers`, an
  empty-array default column, so a rollback to v0.17.x keeps writing rows.

## v0.17.1 — 2026-11-11

**Webhook capture fix; no API, tool or migration change.** Repin applications and redeploy;
hosts keep the v0.17.0 tool bundle.

- Fixed: webhook capture dropped every request without a body (for example a `GET` ping) and every
  response without a body (for example `204`), counting them as write losses. Absent bodies and
  response heads are now stored as zero bytes.

## v0.17.0 — 2026-11-11

**Webhook capture and compatibility cleanup.** Repin applications, remove any `Locales.Fallback`
assignment, regenerate settings and client contracts, apply the new framework migration before
serving, then upgrade hosts with `tools-plan`/`tools-apply` and redeploy. Protocol 2.0 and
generation 6 are unchanged; the first `tools-apply` deletes every superseded tool bundle.

- Added: webhook capture. `application.Builder.CaptureWebhooks(http.CapturePrefix(prefix))`
  records requests under declared prefixes, including router misses, kernel rejections and
  handler failures, without changing the bytes handlers read or the response. Bodies are
  redacted by default; `http.FullCaptureBody()` opts a prefix into exact bodies. A bounded
  in-memory recorder hands captures to one background writer; loss is counted, carried into the
  next row's `dropped_before` and logged with counts only.
- Added: `webhook/capture` with `capture.Routes(group, store, guard, access...)` for a guarded,
  `no-store` list and detail viewer, `Services.WebhookCaptures()`, the `webhook-captures prune`
  command through `application.WebhookCaptureCommand()`, store-owned retention by age and row
  cap, and `features.webhook_capture` settings (`enabled`, `database`, `schema`, `config.*`).
  Apply the new framework migration `foundry.webhook_capture/000001_create_webhook_captures`.
- Added: `http.ValidateCaptureDeclarations`, `http.MaxCapturePrefixes` and
  `http.CredentialQueryName`.
- Removed: redundant application locale `Fallback`; configured catalogs use `Default`.
  Remove consumer assignments and the old configuration key, then regenerate configuration output.
- Removed: obsolete ORM migration-link requirements and current-guide adoption instructions,
  WAL sudo-bridge cleanup, local encryption action aliases, the old readiness body, and
  dictionary-shaped attempt error projection. Historical release records remain unchanged.
- Removed: version-1 Redis rate-limit bucket reading and generator journal v1/v3 recovery.
  Cache pruning no longer recognizes unsharded `.pending-*` files: leftovers are unpublished,
  inert garbage that remains on disk, never readable cache data.
- Changed: job envelope readers accept format 3 without extended policy fields, so a later
  release can write format 3 for every job while this release stays a safe rollback target.
  Captures still write the smallest format they need.
- Documented: bcrypt/Argon2i password import remains a permanent feature.

- Removed: the unused Redis job-layout inspection API, its result types and Lua operation,
  plus the completed deploy-unit refresh guard. The generation-6 host upgrade floor remains.
- Changed: deploy tools prune superseded bundles after selection, registry publication and
  upgrade completion. Plans list digests to remove; apply, bootstrap and ordinary deploy
  report removed digests. Unchanged installs and deploys finish interrupted pruning.
  Pending upgrade journals block pruning, and unsafe bundle entries require administrator review.
- Added: native amd64 deploy container acceptance in framework CI for Ubuntu 24.04 and 26.04,
  covering fresh hosts and foreign-host upgrades on pushes and manual dispatches. The lead's Mac covers arm64.
- Changed: a refused package plan (`package_plan_refused`) now names each installed package apt would
  change, with its current and planned versions.
- Documented: update a new or replacement server's installed packages before `make bootstrap` or
  `ACTION=recover`; container acceptance hosts now do the same before the tool runs.

## v0.16.1 — 2026-11-10

**Deploy-tool internals only; no public Go API change.** Repin applications and upgrade hosts with
`tools-plan`/`tools-apply`; protocol 2.0 and generation 6 remain unchanged and no redeploy is needed.

- Removed: the four temporary generation-5 upgrade bridge files and the finished-state cleanup shim.
- Added: a generation-6 installed-host floor for tool upgrades (`tools_upgrade_floor`), checked before
  staging and again by the candidate. Older hosts must upgrade to v0.16.x tools first, then run one ordinary
  deploy; use v0.16.0 as the intermediate release.
- Added: `tools_unit_refresh_required` refuses plans and installation while any registered role unit file
  or loaded unit retains a pre-start command, including incompletely provisioned instances.
  It accepts systemd 255 (Ubuntu 24.04), which omits an empty `ExecStartPre` property.
- Changed: container upgrade acceptance now tests the previous published release through ordinary
  `tools-plan`/`tools-apply` and deploy. The fixture pins v0.16.0; one archive serves both tool bundles.

## v0.16.0 — 2026-11-10

**Removes the finished Redis queue layout migration (breaking).** Repin applications and remove their
`deploy:jobs-inspect` and `jobs migrate-layout` wiring, upgrade generation-5 hosts with
`tools-plan`/`tools-apply` to deploy-tool generation 6, then run an ordinary deploy, which clears finished
cutover state. A later release removes the generation-5 upgrade bridges.

- Removed: Redis layout-1/2 migration APIs, `jobs migrate-layout`, legacy layout detection,
  `deploy:jobs-inspect` with its admission inventory APIs, and the restricted provider-free jobs path
  (`application.DeployJobCommands`, `JobCommand`, `RunJobCommand`, `infrastructure.ConfigureJobs`). The normal
  `jobs/command` application path, layout 3, quarantine, and lazy legacy record handling remain. See
  [compatibility](docs/compatibility.md).
- Removed: the deploy tool's queue cutover actions, persistent startup admission, containment, and Redis
  snapshot/restore. Role units no longer use `ExecStartPre`; ordinary deploys no longer call
  `deploy:jobs-inspect`. Removed actions have no aliases. The minimum client generation remains 1, so
  existing instance registrations stay upgradeable.
- Added: temporary upgrade bridges and retryable cleanup of finished instance cutover state, private
  migration records, and exact executor units: reset failed units and stop finished `active/exited`
  units with no live PIDs or queued job. Off-host snapshots remain untouched; old
  releases follow ordinary retention. A later release removes the bridges.
- Container acceptance now upgrades a published v0.15.3 host through generation 6, replacing the
  historical incident replay and recovery matrix.
- Documented: bring a replacement server's installed packages up to date before `ACTION=recover`; the tool
  only installs new packages and refuses plans that upgrade installed ones (`package_plan_refused`).
  Container acceptance images now model an updated server.

## v0.15.3 — 2026-11-10

**Deploy-tool fix only; no application runtime change.** Repin applications so `go tool foundry deploy`
stages the new tool bundle, then upgrade hosts with `tools-plan`/`tools-apply` (the generation is
unchanged). No redeploy is needed.

- Fixed: a successful backup bundle now records its attempt as `complete` in the instance
  backup state instead of leaving it at `running`. Host reports were unaffected.

## v0.15.2 — 2026-11-10

**Fixes found by the first real-systemd deploy acceptance.** Repin applications before any disaster
recovery; upgrade hosts with `tools-plan`/`tools-apply` (the generation is unchanged) and redeploy to pick up
the shutdown fix.

- Fixed: disaster recovery to a new host refused to start the application since v0.15.0.
  Recovery now persists release admission before starting roles, including the
  normal queue compatibility gate for applications with Redis queues.
  First deploy and recovery admission require absent or layout-3 queues;
  existing layout-2 data requires a reviewed cutover.

- Fixed: PostgreSQL pool and Redis TLS shutdown accept connections already closed
  by the server after a restart, while preserving genuine cleanup failures.

- Fixed: deploy readiness accepts the framework's built-in readiness probe body.

- Added: opt-in real-systemd contract tests in framework CI and a dedicated deploy
  acceptance fixture with a container recovery slice covering queue drain, tool
  upgrade and forward recovery, Redis snapshot restore, and containment.

## v0.15.1 — 2026-11-09

**Deploy-tool fix for the first production queue cutover.** Upgrade generation-5 hosts with
`tools-plan`/`tools-apply`; the generation is unchanged.

- Fixed: cutover stop proof derives systemd's implicit slice and cgroup for stopped template
  instances (`foundry-http@<instance>.service` lives in `system-foundry\x2dhttp.slice`).
  v0.15.0 expected `system.slice`, so on a real host every cutover stopped with
  `cutover_stop_unproven` before its snapshot, leaving the instance down with startup fenced.
- Fixed: `tools-apply` may replace a defective bundle while a cutover is in
  `needs_reconciliation` and its executor has exited. Resume still refuses changed tools;
  continue through a reviewed `cutover-abort-plan` (before dispatch) or `cutover-forward-plan`.

## v0.15.0 — 2026-11-09

**New deployment operations for the v0.14.0 Redis queue layout cutover.** Generation-5 host tools are required;
upgrade hosts through `tools-plan`/`tools-apply` before using them.

- Fixed: unresolved candidate startup admission is bound to its recorded boot and
  executor invocation. Admission requires `ActiveState=active`, `SubState=running`,
  a positive `MainPID` and the recorded `InvocationID`; activating, deactivating or
  reloading units cannot admit candidates. Reboot, missing or invalid evidence, or
  failure of this liveness check fences enabled roles and requires audited drain
  resolution plus explicit resume. Only a successfully healthy startup attempt
  retains ordinary admission across reboot, subject to the compatibility gate.

- Fixed: Redis restore reconciles selected release identity after hard executor
  death and preserves it through completion. Completed cutover records remain
  history; a later ordinary deployment can be selected for restore.
- Changed: every failed or interrupted candidate startup attempt requires confirmed,
  audited drain resolution before cutover resume or forward recovery. From migration
  dispatch onward, missing or malformed startup history is unknown and also requires
  review, even after a clean stop. Containment records the requirement directly so
  `stop` can be followed by `cutover-drain-resolve` without a failed resume first.
  Later guard refusals cannot erase the durable attempt. Zero-main-process `exit-code` and
  `start-limit-hit` refusals are exempt only after reboot following a completed
  drain, when no candidate attempt has started.
- Added: confirmed `cutover-drain-resolve` records a reviewer and reason against
  stopped invocation evidence. `cutover-abort-plan` and `cutover-abort-apply`
  supersede an undispatched cutover with a corrected inventory while retaining the
  startup fence and all queue data.

- Fixed: cutover progress requires its persistent startup gate; migration dispatch
  requires the layout-3 floor. Candidate worker selection is checked before downtime,
  and worker runtime configuration is prepared before startup admission. Selected
  artifacts are recorded independently of health, so restore and forward activation
  do not rely on stale release state.
- Added: `cutover-forward-plan` and explicitly confirmed `cutover-forward-apply`
  bind a replacement artifact to an unresolved layout-3 operation while retaining
  prior progress and snapshot evidence. Boot identity, role invocation identity,
  and per-role clean drain completion prevent reboot from erasing uncertain drain.
- Fixed: pre-migration recovery restores the original running role set while
  preserving enablement. No-Redis cutovers retain ordinary rollback. Blocked plans
  show safe inventory and blockers without an applicable token; containment reports
  stopped or degraded status and directs terminal compatible deployments to restart.
- Fixed: Redis restore intake uses an operation-owned private UUID directory.
  Restore scope comes from the immutable validated inventory and snapshot binding,
  so damaged live values need not pass forward-migration eligibility.
- Added: generation-5 deployment actions `cutover-plan`, `cutover-apply`, and
  `cutover-resume` coordinate one instance's full-downtime Redis job-layout
  transition. Immutable plan tokens, stable operation IDs, verified role drain,
  supervised execution, and durable per-queue progress prevent old/new overlap.
  Queue migration precedes database migrations, seeders, and new-release health checks.
- Added: instance-owned Redis job snapshots use exact-key DUMP values and absolute
  expiration, encrypted with existing age recipients and uploaded through the
  existing backup pipeline. Download-verified evidence is required before queue
  migration. The actions `redis-restore-plan`, `redis-restore-apply`, and
  `redis-restore-resume` support reviewed exact-key recovery with a fresh safety
  snapshot and retained startup protection. Apply and resume require confirmation. See the
  [restore procedure](docs/guides/deployment.md).
- Added: the schema-1 `deploy:jobs-inspect --format json` command reports configured
  Redis job connections, queues, layout states, eligibility, and safe blockers from
  the release. Queued listeners resolve their connection and queue exactly as the
  runtime does, and unknown explicit connections block inspection. Restricted
  deployment job commands start no logging sinks, so stdout is only the command JSON.
  The deploy tool refuses incomplete inspection and unknown stored keys.
- Changed: a persistent queue compatibility gate checks the selected release's
  version and artisan checksum before every managed role starts. Restart and
  rollback refuse incompatible code after migration; confirmed containment stop
  remains available. Migration uncertainty prevents automatic old-release recovery.
  Cutover requires generation-5 host tools, and hosts with persisted queue gates
  require generation-5 mutation clients. See the
  [deployment guide](docs/guides/deployment.md).

## v0.14.0 — 2026-11-09

**Breaking (operations):** Redis job queues move to storage layout 3. Every queue needs a coordinated
cutover: stop all publishers and workers, drain, run `jobs migrate-layout --confirm` per queue, then start
only v0.14.0 clients. There is no old/new client overlap. See the jobs operations guide.

- Fixed: Redis reserve validates a candidate's workflow membership and position
  before leasing it, without scanning other member records. Shared integer
  validation rejects signed zero before cjson can emit an unsigned value that
  Go rejects. Regression coverage includes staged-detachment rollback, admission
  against a staged quarantine marker, and full legacy windows from v0.13.0.
- Fixed: Redis record/history validation rejects unknown and case-variant fields
  before mutation; Lua and Go cap wire integers at 99,999,999,999,999 for exact
  cjson round trips. Individual deletion now requires the same bounded membership
  proof as quarantine, including records with erased ownership fields.
- Fixed: recreated workflow identities no longer inherit superseded terminal
  index entries during capacity eviction. Layout 3 keeps terminal members out of
  the independent `:finished` index; bounded scans detach validated legacy entries
  without accounting changes or an additional index.
- Fixed: memory quarantine inspection no longer runs lease, retention, accounting
  or workflow maintenance in any queue sharing the backend.
- Added: Redis quarantine for corrupt records proven independent by a complete
  group-reference check bounded to 128 groups and 1 MiB. Quarantine preserves
  raw data, identity, and accounting, while detaching scheduling indexes.
  `Dispatcher.Quarantined`, optional `jobs.QuarantineBackend`, and
  `jobs quarantined` expose safe paginated metadata; queue stats add `quarantined`.
  Workflow members and unknown membership remain fail-closed. No quarantine
  deletion, refund, repair, or replay operation is provided.
- Changed: Redis queues use layout 3 behind an explicit coordinated cutover with
  no old/new client overlap. Layout-2 migration changes only the metadata marker;
  layout 1 must first migrate through v0.13.0. Existing membership needs no backfill.
  See [queue operations](docs/guides/jobs-operations.md#redis-queue-storage-layout).
- Fixed: shared Redis record loading validates history entries and envelope
  presence before direct mutations. Workflow members retire only with their
  owning group; missing or corrupt members preserve that owner and fail closed.
  Exhausting a ready scan without proving the earliest candidate commits safe
  quarantine progress and reserves nothing, including when leases were reclaimed.

## v0.13.0 — 2026-11-08

- Added: typed unmatched-request fallback declarations through `http.DefineFallback`,
  `AssetMount.Fallback`, `Router.WithFallbacks` and `application.Builder.Fallback`.
  Segment-boundary exclusions and exact methods are validated before serving;
  root assets and scoped development proxies no longer need native catch-alls.
  Native 404/405 and `Allow` retain ordinary routing semantics. Fallbacks preserve
  trailing slashes without changing typed-tail decoding, and asset fallbacks
  retain B30/SPA composition, middleware and confined file transfers.
- Changed: removed the former two-argument router fallback method. Use the typed
  declaration API; see B10 migration.
  Fallback metadata is inspection-only and exports no client operations.

- Fixed: directory-backed HTTP assets observe replaced build directories without
  restarting the application. Root identity checks run on demand at most once
  per second, retain `os.Root` confinement, and let existing downloads finish
  before closing retired roots. Failed refreshes keep serving from the current
  root and retry at the next interval. Configured cache headers are unchanged.
- Changed: a job worker paused after backend failures resumes as soon as work is
  enqueued locally, after at least `PollInterval`, instead of waiting out the rest
  of its backoff (up to `FailureBackoff`, 30 s by default). A wake never resets the
  failure count, so a still-failing backend keeps its growing backoff.
- Fixed: the attachments remote-download timeout test waits for the timed-out
  download to release capacity before its follow-up import.

## v0.12.0 — 2026-11-08

- Fixed: `go tool foundry docs check` accepts application identifiers that share bare names
  with retired framework APIs while still rejecting qualified and owner-inferred retired
  teaching. Framework documentation keeps strict bare-name checks. Both checks exclude
  JSX elements and JavaScript or TypeScript fences from Go reference checks, preserve
  generic placeholders such as `Mutate<Field>`, and no longer flag the application helper
  `nullableJoinedText` as a retired framework API.
- Added: `sanitize.Config.AdditionalURLSchemes` supports the typed `sanitize.URLSchemeTel`
  opt-in, and `AllowRelativeURLs` permits local CMS links while rejecting protocol-relative
  URLs. Default URL handling, link protections and byte budgets are unchanged.
- Added: typed `http.AnyOf` / `http.AllOf` route guards admit an authenticated
  actor when one complete scope-and-permission alternative succeeds. Scope
  mismatches and normal denials try the next branch; authority errors stop
  admission. Empty, duplicate, mixed and excessive declarations fail before
  registration. Resource authorization still runs. `auth.Guard.AllowsScopes`
  exposes structured scope decisions without interpreting errors as mismatches.
- Changed: `http.Scopes` and `http.Permissions` return the narrower
  `RequirementOption[M]`. Ordinary route calls remain valid; exact function-value
  assignments may need a wrapper. Manifest 10, OpenAPI security alternatives and
  readonly TypeScript metadata preserve branch pairings. Regenerate contracts
  together; version 9 manifests are rejected. See the
  compatibility note.
- Fixed: policy, permission and hook inspection no longer turns joined,
  classified, projected or incompletely inspected denials into normal negative
  decisions. These remain errors, preventing an authority failure from enabling
  any-of fallback. Pure typed denials and transparent unary wrappers retain their
  existing behavior.

## v0.11.0 — 2026-11-08

- Added: the guides are the single source of API teaching for applications and agents.
  Executable Go and TypeScript examples are rendered from marked regions of compiled consumer
  fixtures (`<!-- compiled-source: path#region -->` with `// doc-example:begin/end`), and
  `make generate`, `generate-check` and `docs-check` reject stale, duplicate or unbound recipe
  fences. Guides used by application skills carry a navigation-only `Agent entry` and stable
  `recipe-<task>` anchors covering models, migrations, extensions, endpoints, authentication,
  middleware, configuration, validation and localization, files and storage, jobs, events, mail,
  webhooks, realtime, caching, leases, encryption, telemetry, operations, datatables and the
  generated client. `make verify` now requires the native TypeScript proof. See
  [developer tooling](docs/guides/developer-tooling-and-testing.md).
- Added: `go tool foundry docs check --dir .` checks an application's active `AGENTS.md` and skill
  files against its pinned framework module, offline and without writing. `Foundry guides:` lines
  accept `guide` or `guide#anchor`; missing guides or anchors and owner-aware retired HTTP,
  validation, translation and data-layer APIs fail with file/line diagnostics. The command
  requires the running tool to match the selected module path and version. See
  [pinned documentation checks](docs/guides/developer-tooling-and-testing.md#pinned-documentation-checks).
- Fixed: database transactions and scoped operations report `DeadlineExceeded` when an expired
  caller deadline caused a cancellation failure, keeping the original cause. Explicit
  cancellation and server-side `QueryCanceled` keep their classifications.
- Fixed: when the migration lock deadline expires during the advisory lock query,
  `migrate.Postgres` reports the lock timeout instead of the driver's closed-connection error.

## v0.10.0 — 2026-11-07

- Added: opt-in persisted operations telemetry. The `telemetry` package collects bounded
  HTTP, security, backend-failure, runtime and browser observations into immutable batches
  and stores them in framework-owned `foundry_telemetry_*` PostgreSQL tables
  (`telemetry.Migrations()`, origin `foundry.telemetry`). Flush receipts make retries after
  an unknown commit safe without making collection durable; loss stays visible as counters.
  It adds six typed incident rules with episodes, `Engine.AcknowledgeIn` for an
  application-owned attribution in the caller's transaction, bounded retention-aware reads
  (`Reader.Overview`, `Traffic`, `Issue`, `Issues`, `Events`, `Alerts`),
  `Engine.RecordBrowser`, `Engine.RunID`, and configured assembly through
  `application.FeatureSettings.Telemetry`. The optional `telemetry/sourcemap` package reads
  and prunes private release source maps. `testkit/telemetry.Flush` captures and persists
  telemetry synchronously in tests without starting a kernel loop. Nothing changes when
  the feature is off. See the [persisted telemetry guide](docs/guides/persisted-telemetry.md).

## v0.9.0 — 2026-11-06

- Added: `http.DefineSPARuntime` injects typed, contract-encoded runtime data into SPA
  documents, for built documents and, through `SPARuntime.WrapProxy`, an application's
  existing development reverse proxy. The framework owns HTML-safe escaping, HEAD,
  conditional and range handling, request-specific `no-store`, HTML and JSON bounds,
  safe loader failures and the CSP nonce, with an optional nonce-carrying style element.
  Applications can delete their response-rewriting middleware.

## v0.8.0 — 2026-11-06

- Added: Generated TypeScript clients export `fetchTransport`, a standard streaming
  Fetch transport. It forwards abort signals, credentials and each request's declared
  redirect mode, sets `duplex: "half"` only for streamed bodies, and releases streamed
  responses on close or cancel. Replacing a copied adapter that forced
  `redirect: "error"` changes redirect handling: ordinary operations follow redirects,
  and browser manual redirects stay opaque (`opaque_redirect`). Keep a custom transport
  if every API redirect must be rejected.
- Changed: the standard validation catalog gains `validation.file_kinds` and
  `validation.image_kinds`, so locale-enabled applications regenerate their catalog
  types on upgrade even without using the new rules.
- Added: `config.Inputs.EnvFile` loads one bounded dotenv file (regular file, at most
  1 MiB, UTF-8 without NUL, literal quoting, no interpolation or `export`, duplicate keys
  rejected). The process environment wins per variable, `NAME`/`NAME_FILE` conflicts are
  checked across both layers, and provenance names the file and line, never the value.
- Added: `validation.FileKinds` checks that an upload's extension and detected content
  match one allowed typed kind (PDF, text, CSV, ZIP container; ZIP detection is not
  Office validation). `imagingvalidation.Kinds` and `KindsWithEngine` check image format
  and dimensions from one bounded inspection, keeping translated messages and browser
  extension metadata.
- Added: `phone.Parse` normalises a number for a typed country code to canonical E.164
  with a 100-byte input limit and an explicit extension policy; `validation/phone`
  provides translated rules on the same parser. New dependency
  `github.com/nyaruka/phonenumbers/v2`, compiled only by importers of `phone`.
- Added: `storage/http.ResponseError` maps storage read failures for applications that
  read bytes themselves inside a deferred `http.StreamFrom` or `http.DownloadFrom` source.
- Added: `testkit/attachments.RemoveBackingObject` deletes only a file's stored original
  object, so tests can cover a missing object without raw SQL or exposing storage pins.
- Added: `testkit/redis.Config` reads the optional `FOUNDRY_TEST_REDIS_USER` and
  `FOUNDRY_TEST_REDIS_PASSWORD`, each independently, into the Redis configuration.
- Added: `decimal.Decimal.Int64` returns the exact int64 value and fails for a non-zero
  fraction or an out-of-range value.
- Fixed: PostgreSQL test helpers no longer log "Retained PostgreSQL namespace" when they
  create a schema that cleanup drops after a passing test.
- Added: Job workers log once when maintenance holds reservations and once when
  reservations resume, independently of failure logging.
- Documented: Worker failure backoff, delays across subscribed queues and Redis
  queue state validation failures.

## v0.7.1 — 2026-11-05

- Fixed: PostgreSQL test helpers drop one generated schema at a time per database,
  so parallel cleanup of large schemas can't exhaust PostgreSQL's shared lock table
  and fail unrelated tests.

## v0.7.0 — 2026-11-04

- Fixed: PostgreSQL test helpers remove only their own generated schemas after
  passing tests. Failed or panicking tests retain schemas for inspection, as does
  `FOUNDRY_TEST_KEEP_SCHEMAS=1`. Cleanup has bounded lock waits and logs failures
  without failing tests. Standalone consumer fixtures share this ownership path;
  the public-fallback fixture cleans up only its own public table.

- Fixed: TypeScript clients count union payload keys once, matching Go response work budgets.

- Fixed: Wrapped-client forms copy decoded issues and drop unknown fields on
  declared operation errors. Non-member errors retain strict envelope validation.

- Added: Typed PostgreSQL trigram matching and similarity expressions in
  `orm/expr`, including nullable scores, joined projections and a transaction-only
  threshold helper. The match predicate uses the schema-qualified `public.%`
  operator for GIN trigram index support. Applications install `pg_trgm` in
  `public`; see [trigram search](docs/guides/trigram-search.md).
- Added: Typed application error details declared once in Go, with generated DTO
  descriptors, fail-closed HTTP responses, manifest v9, OpenAPI alternatives and
  correlated TypeScript operation guards, including portal clients and forms.
- Changed: `http.Errors` accepts mixed `ErrorDeclarationOption` values. Manifest
  projections retain only referenced application errors, so portal `ErrorCode`
  sets can shrink even without details. Operation error variants share one keyed
  interface; guards validate received payloads without freezing API errors.
  Regenerate all contracts together; see [compatibility](docs/compatibility.md).
- Fixed: Details declarations and manifest readers require a non-nullable object
  root; detailed OpenAPI alternatives do not inherit the base envelope identity.
  Idempotent rejections roll back claims and writes and are not stored for replay.

- Fixed: Compression and automatic ETag middleware no longer log a transfer
  failure or abort when a client closes after the complete declared-length
  response has been written and no encoding or trailers remain, including during
  a copied file's final read. Incomplete transfers still abort.
- Fixed: Successful single-kernel completion logs shutdown reason `completed`
  instead of `failure`. Pending kernels retain the conservative `failure` reason;
  exit results and immediate shutdown are unchanged.
- Fixed: Request observations retain transport cancellation after a route with a
  declared timeout exits, instead of recording a stale successful route result.
- Fixed: Closing a rotating log file completes a cleanup already queued, so a log
  directory no longer stays over `max_files` until the next start.
- Added: Deploy tool generation 4 takes `ROLE=http|worker|scheduler` on `ACTION=restart`
  and `ACTION=stop`, acting on that role alone. An instance with only some roles running
  reports `degraded`; naming a topology's only role acts as the plain action, and a
  deliberately stopped instance raises no `role_inactive`. Upgrade hosts with
  `ACTION=tools-plan` and `ACTION=tools-apply`.
- Changed: A stop now disables the unit, so it survives a reboot, and enablement decides
  which roles run. Configuration, key rotation, rollback and reconciliation restart only
  enabled roles, and start nothing on a stopped instance. Plain `ACTION=restart` and a
  deploy that reaches its target are the ways to start every role. A failed deploy keeps
  the prior role set. Reports flag a stopped role that would start on reboot, and an
  unexpected systemd enablement state refuses the change.
- Changed: A Let's Encrypt staging outage no longer fails a bootstrap. When a separate
  probe finds staging unreachable, the renewal check is deferred and reported as a
  problem until a later deploy's retry succeeds. Every other dry-run failure stays fatal.
- Fixed: Upgrade plans list a PostgreSQL reload when the archive settings or `pg_hba.conf`
  require one, instead of always showing no service effects.

- Added: `application.PruneService` joins module-owned services to housekeeping
  through typed service keys resolved during schedule construction at Build.
  `PruneWith` remains available for stores already in hand.
- Added: `record.Ignore` omits a field and opts out of automatic audit rows for
  updates touching only ignored fields and the managed `updated_at`. Creates,
  deletes and restores still record; other hooks and observers still run.
  `Exclude` retains change evidence as before, and `created_at` is not exempt.
- Changed: SQL update reads use `FOR NO KEY UPDATE` for hooked or observed
  before-images (including soft deletes and restores), batch candidates,
  `UpdateOrCreate` and bound-rejected adjustments. Candidate and adjustment
  reads follow this rule even without hooks or observers; physical and force
  deletes retain `FOR UPDATE`. UNIQUE-column updates can upgrade and deadlock
  with child inserters (`40P01`), including unhooked `UpdateEach` and
  `UpdateOrCreate` writes; acquire explicit
  `FOR UPDATE` first with `orm.Lock` in the same transaction for those writes.

- Fixed: `PoolConfig.StartupTimeout` now bounds connection attempts. An attempt could
  run for its full `ConnectTimeout` past the deadline, so the default 15 seconds could
  reach about 20. Each attempt's context now ends at the deadline. A zero budget still
  makes one attempt with its full `ConnectTimeout`.

## v0.6.0 — 2026-11-04

- Changed: PostgreSQL archives WAL about once a minute while active. Tool upgrades
  apply the timeout to existing clusters with a reload, without a restart.
- Fixed: Healthy recovery rehearsals no longer report missing background roles or
  certificates as instance problems. HTTP and other health checks remain active.
- Added: Deployment and storage configuration edits probe write, read and delete
  access on every configured disk before publication. Applications with cloud disks
  must register `deploy:storage-probe`. Rollback and recovery do not run the probe.
- Added: `go tool foundry deploy` runs the deploy tool from the application's pinned
  framework and refuses a known version mismatch. Doctor's optional `deploy-tool`
  check uses `--python` to check that Python can run the pinned tool.
- Added: `ENVIRONMENT=<env> ACTION=recover make bootstrap` rebuilds an instance on
  an empty Ubuntu server from a locally decrypted recovery archive. Explicit
  rehearsal mode keeps archiving, repository writes and background roles off.
  Takeover preserves instance and repository identities, creates new host ownership,
  restores managed services, completes a full backup and key archive after readiness,
  and enables backup timers. DNS cutover remains manual.
- Changed: Deploy tool generation is now 3. New key archives include nonsecret
  recovery metadata; existing archives use application topology and the archived
  HTTP allocation. Recovery phases and package-first repository refusals are journaled.
- Recovery runs no migrations or seeds. The release's own migration status must
  exactly match restored history; refusals name the archived running commit when
  available. Schema upgrades follow through normal deployment after takeover.
- Added: Recovery refusal and interruption tests, three-host recovery acceptance,
  and restore-drill assertions for mixed shutdown signaling, failed-unit cleanup,
  and absence of abnormal PostgreSQL shutdowns.
- Fixed: Restore drills on PostgreSQL 18 shut down cleanly and leave no failed
  systemd record.
- Added: New PostgreSQL and Redis allocations and recoveries size from the server's
  RAM instead of fixed values. Existing servers keep their recorded values until
  `ACTION=capacity make deploy`, which shows the change, restarts both services
  through a resumable journal, and verifies settings and healthy instances.
- Added: The host report lists failed systemd units and off-loopback listeners, shows
  SSH login settings and firewall state to root, and flags low memory or disk and
  invalid or soon-expiring certificates. A server that reported no problems may now
  report some.
- Changed: The release builder pins Ubuntu, Go and Node images by digest in
  `tools/deploy/docker/build-inputs.json` and refuses a version without a pin. Releases
  record their build inputs, and packaging the same stage gives identical archive
  bytes. Apt packages are recorded, not pinned, and byte-identical compiler output
  is not claimed.

## v0.5.3 — 2026-11-03

- Fixed: Deployment SSH works from the private key path saved for a host, with no SSH
  config entry, agent or profile. It offers only that key and, on macOS, unlocks it
  from Keychain. A refused login is now reported as a refused login instead of a
  failed or dropped connection.
- Changed: `make bootstrap` of a profile not yet bound to a server records an unknown
  SSH host key on first contact, so a new server needs no manual connection. A changed
  key is always refused, and every other operation still requires the recorded key.

## v0.5.2 — 2026-11-02

- Fixed: Bootstrap accepts corrected private inputs until their consuming step
  completes, while preserving encryption keys and shared working credentials.
  Backup corrections require unused-repository evidence and retain the cipher
  passphrase; completed steps direct operators to configuration or rotation commands.

- Fixed: Deployment SSH reuses a private session master and tolerates lossy links.
  Dropped connections report unknown mutation outcomes and direct operators to
  status; remote mutations are never automatically retried.
- Added: Confirmed backup R2 key, age recipient and Cloudflare DNS token replacement
  commands, with verification, rollback on verification failure, bootstrap record
  updates and fresh backup recovery archives. Deployment tool generation is now 2;
  protocol 2.0 and generation-1 client support remain unchanged.
- Added: Attachment `ClearIn`/`DetachIn` retire membership in a caller transaction,
  hold its owner lock, and clean storage only after commit; both slot handles
  expose `ClearIn`. `Collection.FirstIn`/`ListIn` read that transaction's own changes.
- Fixed: Enabled application locale settings reject a nonempty `Fallback` that
  differs from `Default`, keeping message and content fallback aligned. Empty
  fallback remains valid, and unconfigured fallbacks are still rejected.

- Fixed: Deployment wall-clock budgets can no longer end the process or leave a
  stale timeout behind when the alarm lands at the edge of the block. On macOS an
  alarm in flight could reach the restored default handler and kill the process;
  the same stress ran without failure on Ubuntu 24.04 before the fix.

## v0.5.1 — 2026-11-02

- Fixed: Certificate provisioning checks the `renew_hook` key Certbot actually
  writes. It looked for `deploy_hook`, which only the synthetic acceptance
  certificate wrote, so bootstrap failed on every real host after issuance.
- Fixed: Bootstrap validates storage and backup endpoints before saving them, so
  a refused value can be corrected on retry instead of `provision_conflict`.
- Fixed: Key archive uploads work on real R2 with object-scoped credentials. Rclone
  skips its bucket check and its post-upload `HEAD ?versionId=`, which R2 answers
  with 501 after accepting the object. The existing download check still verifies
  the uploaded bytes.
- Fixed: Package installation waits up to 10 minutes for apt/dpkg locks, such as
  Ubuntu's daily unattended upgrades, before reporting `package_locked`.
- Fixed: Bootstrap's renewal dry-run skips Certbot's random delay of up to 8 minutes,
  which it applied without a terminal while holding the host lock. The renewal timer
  keeps it.
- Fixed: Restore drills accept `TARGET_TIME` with `T` and `Z`, which PostgreSQL refused
  at startup, and report an exited drill at once instead of a slow replay after
  3 minutes. Replay may now run for an hour.
- Fixed: The local CLI explains an unsupported Python instead of raising `TypeError`.
- Changed: Bootstrap intake adds a missing `https://` and removes a path equal to
  the bucket name; refusals name the disk or backup repository, never the value.

## v0.5.0 — 2026-11-02

- Added: `make deploy-tools-check` runs the deployment tooling's unit tests and
  is part of `make verify`, so CI covers them.
- Fixed: Deployment operations queue up to 10 minutes on the host and instance
  locks instead of 30 seconds, so a scheduled backup, renewal or second deploy
  no longer fails while a multi-minute deploy runs on a small host.
- Fixed: Deployment config changes and bootstrap persist runtime storage
  reservations before publication and select bindings from the proven
  configuration, including interrupted-operation recovery.
- Fixed: Deployment acceptance uses a digest-pinned VersityGW S3 stand-in with
  HTTPS and authenticated readiness instead of the unavailable MinIO image.
- Fixed: Attachment sweeps delete only database-owned tombstoned keys; unknown
  keys remain intact and appear in inspection counts and samples. Configurable
  `cleanup_grace` delays retired/replaced and stale-writer object deletion
  (default zero; deploy bootstrap uses 72h to protect recent database restores).
- Fixed: Deployment PostgreSQL uses a dedicated `foundry-postgres` account and
  journal-proven recovery of interrupted, never-started cluster initialization.
  Certbot uses isolated Foundry directories and renewal units, and accepted nginx
  binaries always undergo effective-configuration collision inspection.
- Fixed: Deployment lifecycle journals revision-bound key archival, final Redis
  ACL narrowing and prior background-role recovery before their interruption
  boundaries. Reconcile cleans terminal configuration candidates by recorded hash,
  and encryption rotation replays a private candidate/result using a stable UUID.
- Fixed: Runtime storage bucket namespaces are exclusive across instances.
  Backup bundles persist component progress, failed schedules allow later
  backups, and restore drills retain
  stable identities and prove process exit before cleanup.
- Changed: Cluster backup retention uses 35 days of full backups. Pre-migration
  recovery reuses a recent backup or takes a differential before its named WAL
  point. Backups cover PostgreSQL data and the encrypted key/config archive;
  attachments remain in application storage and are not copied. Backup freshness
  uses the database point within the daily interval, timer jitter and the
  backup deadline.
- Fixed: Tool upgrades rebind backup timers, service commands, and live WAL
  archival before completion. pgBackRest uses the dedicated PostgreSQL owner
  and mode-0600 configuration. Repository credentials stay out of process
  arguments and environments; the obsolete WAL sudo bridge is removed.

- Fixed: Deployment source snapshots preserve relative symlinks that stay inside
  the snapshot root, including starter skill links. Absolute and escaping links,
  unsafe link chains, hardlinks, and special files remain refused.
- Added: Framework-owned deployment tooling under `tools/deploy`, with explicit
  app roots, layout and registry v2, digest-bound host upgrades, declared HTTP,
  scheduler and worker roles, atomic configuration/keyring changes, and explicit
  rollback/reconciliation. Dedicated PostgreSQL and TLS Redis services preserve
  foreign services; Cloudflare DNS-01 and per-site edge policy accompany
  pgBackRest WAL recovery and age key/config archives. The packaged
  bundle includes operator documentation and isolated HTTPS S3 stand-in and
  certificate acceptance fixtures. Live container and provider acceptance remain required
  before production use.
- Added: R2 attachment cleanup through write-once keys, durable tombstones,
  stale-writer fencing, and a bounded scope-prefix orphan sweep in
  `ReconcilePending`. Conditional create and read remain required; AWS cleanup
  keeps its ETag or immutable version pin.
- Changed: New variant generations use
  `foundry-attachments/<scope>/variants/<variant ID>`. Existing variant keys
  remain readable and use journal cleanup.

## v0.4.0 — 2026-11-01

- Added: `http.TicketAuthenticated` and typed ticket URLs for guarded GET routes,
  with single-use redemption, current actor/scope checks and enforced no-store
  and no-referrer response headers.
- Added: `expr.TextRowValue` and `expr.TextNullableRowValue` expose text predicates
  on computed row values, including correlated scalars, while preserving types,
  codecs, scope and SQL NULL semantics.
- Added: `testkit/application.RunKernel` and `RunHTTP` run application kernels with
  test-owned cleanup, bounded drain waits and lifecycle failure reporting.
- Changed: HTTP and WebSocket share isolated ticket redemption through
  `auth.TicketRedeemer`. Datatable downloads enforce `ExportAccess` and retain
  their guard scope through deferred loading and streaming.
- Breaking: Manifest 8 adds the ticket credential kind. Replace
  `websocket.TicketRedeemer` with `auth.TicketRedeemer` and datatable ticket
  callbacks with `datatable.TokenTickets(tokens)`. Remove `datatable.IssuedTicket`
  and `DownloadQuery.Ticket`; standard downloads reject HEAD without consumption.

## v0.3.3 — 2026-11-01

- Docs: Every exported declaration now has a Go doc comment written from its
  implementation (3,716 previously undocumented), so `go doc`,
  editor hover and coding agents describe the actual behaviour. The documentation
  backlog file is removed; `TestConsumerAPIDocumentation` now rejects any
  undocumented exported declaration. Code is unchanged.

## v0.3.2 — 2026-11-01

- Added: `datatable.Routes` registers explicitly bound query, ticket-export and
  download routes with framework-owned DTOs. Typed application callbacks retain
  credential issuance, redemption and current authority. Guard access options,
  issuance quota, bounded URL validation, locale propagation and manager-owned
  download deadlines preserve the shared table workflow.

## v0.3.1 — 2026-11-01

- Fixed: Browser portal and token sessions construct safely when localStorage is
  denied. Credential coordination fails closed with `SessionCoordinationError`
  on getter, read or write denial, clearing bearer tokens without exposing storage
  values or falling back to independent tab state.
- Added: Public configuration `kind=format_locale` accepts Intl formatting locales
  independently of the message catalog. Canonical BCP 47 fallbacks are validated
  in Go; supplied values use `Intl.getCanonicalLocales`. Optional settings emit
  `string | undefined`. Catalog `kind=locale` keeps exact membership validation.

## v0.3.0 — 2026-11-01

**Highlights:** Go declarations now generate the remaining client contract
surfaces (enum cases and labels, the typed datatable registry, portal sign-in
sessions, public configuration, schemas, error codes, frontend message keys and
upload constraints), with deterministic readable TypeScript names. Datatable
query, export and download routes declare their table explicitly in Go (manifest
7), so generated `tableQueries`, `tableExports` and `tableDownloads` work under any
route scope without casts, and public settings can be `optional`. Expression and
datatable column operations become typed `expr`/`datatable` package functions with
pointer-shaped source scopes, and every public operation is listed by `go doc`.
With Go 1.27.1 on darwin/arm64, peak compiler RSS for real application datatable
packages fell 19.6% (ooo) and 12.9% (Boss Club, whose code also grew); on identical
Boss Club datatable code the prototype measured −28% compiled functions and −23%
peak RSS. The framework-owned `devserver` supervises the development build loop.
This release is breaking; see the entries below, the
API migration table and the
readable-name migration (in the client contracts guide of that release).
The first immutable client contract cohort is `contracts-v0.3.0`.

- Fixed: Generated table page families preserve concrete pagination metadata even
  when a table uses that metadata as its row. Invalid datatable endpoint constructors
  retain their original declaration causes and identify the failing constructor.
- Added: Public browser configuration accepts the bare `optional` client tag flag
  for every kind. Missing or blank values decode to `undefined`, and generated
  TypeScript properties include `| undefined`. Optional settings reject non-empty fallbacks.
- Fixed: Public numeric configuration fallbacks and generated validators share
  JavaScript-compatible finite-number spellings, accepting hexadecimal, octal and
  binary integers while rejecting Go hex floats and numeric separators.
- Fixed: Browser login/logout invalidates the previous identity and records shared
  uncertainty before changing server credentials. Metadata publication failures
  clear local bearer tokens and reject superseded restoration profiles with
  `SessionChangedError`, while other tabs remain unable to retry uncertain cookies.
- Fixed: Cross-tab account changes notify subscribers even when a newer refresh
  supersedes the sign-in message; same-identity renewals remain silent.

- Fixed: `expr.CompareFilter` and `expr.NullableCompareFilter` accept any typed row
  value, including computed booleans and scalars, while preserving exact scope and
  value types. Datatable equality and membership filters no longer need local adapters.

- Fixed: Readable schema naming qualifies map keys as well as values and exhausts
  structural name candidates before using identity digests, preventing contract,
  OpenAPI and SDK export hangs on colliding map declarations or reserved names.
- Fixed: PostgreSQL test application concurrency slots remain held after a shutdown
  timeout until owned tasks and dependencies finish. Custom test applications must
  expose a `Done()` signal that closes only after cleanup completes.
- Fixed: Concurrent PostgreSQL test application starts in the same top-level test
  share a pending capacity acquisition, avoiding self-deadlock when the limit is full.
- Fixed: On Unix, devserver terminates remaining process-group descendants when a
  child leader exits successfully or fails, preventing orphaned helpers and servers.
- Fixed: Frontend plural discovery rejects ambiguous numeric arguments across
  forms and locales with an actionable diagnostic instead of guessing from
  placeholder names or encounter order. Plural forms must use one distinct
  placeholder; messages with additional arguments need an explicit shared-catalog
  plural declaration.
- Fixed: Editor acceptance batches capture consumer source before inspection and
  report source mutations independently of editor results.
- Fixed: Released client contract cohorts accept recorded artifact deletions and
  reject deleted artifacts that remain on disk.
- Fixed: Browser auth sessions record uncertain refresh-cookie rotations under the shared credential lock, preventing queued or newly opened tabs from retrying until a new login.
- Fixed: Cross-tab auth messages carry credential transition revisions so delayed sign-in, sign-out, or token messages cannot overwrite a newer login.
- Fixed: Session restoration rejects profiles superseded by sign-in, sign-out, or disposal with `SessionChangedError`.
- Fixed: Authenticated requests can cancel their own refresh waits; shared refreshes have a configurable deadline and disposal cancellation while retaining the credential lock until the operation exits.
- Fixed: TypeScript auth helpers reject endpoints with required inputs they cannot supply and emit requests without type assertions.
- Changed (breaking): Manifest 7 declares table operation bindings in Go through
  `datatable.QueryEndpoint`, `BindTicketExport`, `BindFileExport`, and
  `DownloadEndpoint`, or `http.TableOperation`. Validation rejects duplicate slots
  and incompatible schemas. Route-name and shared-schema inference are removed.
- Changed (breaking): `contract.TableID` replaces `datatable.TableID` without an alias.
  Projected clients retain tables only through selected operation bindings.
- Changed (breaking): TypeScript tables use indexed row maps and a mapped `Tables`
  metadata registry, plus separate mapped `tableQueries`, `tableExports`, and
  `tableDownloads` registries. These preserve generic ID correlation, omit absent
  keys, and expose canonical `TablePageReceived` and literal `tableExportKinds`.
  `createTableDescriptor` and `TableDescriptor` are removed.
- Fixed: Public enum configuration uses authoritative descriptor cases for local and imported enums, honoring alias and ignored-constant rules while preserving escaped strings and wide integers.
- Fixed: Public configuration validates catalog locale membership and declared fallbacks before emission; invalid supplied values raise an error instead of escaping the declared TypeScript union.
- Fixed: Extension-only upload constraints preserve the browser file picker's `accept` hint.

- Changed (breaking): HTTP pagination endpoint `Handle` and `URL` methods move to
  documented package functions: `pagination.Handle`, `pagination.URL`,
  `pagination.HandleAuthenticated`, and `pagination.AuthenticatedURL`. Pass the
  endpoint first; the former methods are removed. See the
  [migration table](docs/guides/http-pagination.md#operations-are-package-functions).
- Changed (breaking): `audit.metadata` → `audit.Metadata` and
  `redis/data.handle[K]` → `data.Handle[K]` are exported defined types, making
  their 14 methods discoverable in `go doc`. Audit records and Redis containers
  retain embedding and promoted method calls. The embedded field names are now
  `Metadata` and `Handle`; framework literals use the new names.
- Changed (breaking): Attachment, metadata, and translation slot implementation
  methods and email buffer `Reset` and `Bytes` are now private. Public typed
  handles and protocol methods retain their existing API.

- Changed (breaking): Row, selected, and aggregate expression operations move to
  typed `expr` package functions, including `AsSelected`, `ParamOf`, `Key`, `Filter`,
  and the `Value` comparison and ordering functions. Public expression aliases
  retain pointer-shaped source scopes. `Order` and `SelectedOrder` are exported
  non-alias types retaining `NullsFirst` and `NullsLast` methods. Datatable filters
  use explicit typed adapters in both phases. `DefineColumn` accepts
  `ColumnOption[S, V]` and returns `ColumnRegistration[S, R]` directly;
  `Searchable(row)` and `ExportAs(selected, cell)` infer both types.
  Public DSL operations are visible in `go doc`; see the
  [v0.3 migration table](https://github.com/weiloon1234/Foundry-Go/blob/7b364318/docs/guides/orm-migration.md#v030-expression-and-datatable-migration).
- Fixed: TypeScript datatable enum columns reference the S1 enum value object for cases and labels instead of duplicating cases as strings. Numeric enum columns now compile with number cases up to 32 bits and decimal strings for wider integers, including enums without registered label metadata.

- Changed (breaking): `Codec.CloneOptional` → `codec.CloneOptional`. Pass the codec as the first argument; the method is removed.
- Changed (internal compile footprint): HTTP request execution now carries only path, query and body types; typed response completion and endpoint metadata retain the response type. Generated non-generic validation field sets cache pointers with `sync.OnceValue` and return value copies. Generic DTO construction is unchanged.

- Changed (breaking): Deterministic readable type names (S4) and typed datatable descriptors (S2) in TypeScript contract generation:
  - S4 Type Renaming: Replaced nondeterministic hashed names (`Go_<hash>`, `String_<hash>`, etc.) with deterministic readable identifiers:
    - `model.ID[T]` generates as `<Model>ID` (e.g., `OrderID`, `UserID`), qualified by package prefix upon collision (e.g., `Reporting_MemberID`, `Models_UserID`).
    - Anonymous struct fields generate as `<Owner><Field>` (e.g., `ReportItem` for array item fields).
    - Collections generate as `List_<T>`, `Array_<N>_<T>`, `Map_<K>_<V>`, `LocaleMap_<V>`, and `Nullable_<T>`.
    - Primitives generate as `GoString` and `GoError` when reserved identifier clashes occur.
    - Hashing is retained only as a last resort in code comments.
  - S2 Datatable Descriptors:
    - Generated SDK entry modules export a frozen `tables` registry for surfaces registering datatables, along with `TableId`, `TableRow<Id>`, and `TableReceivedRow<Id>` helper types.
    - Table columns are typed against the row model (`name: keyof Row & string`), carrying `kind: TableColumnKind` (derived from Go `datatable.ColumnKind`), declared operators, and for enum columns, direct linkage to the S1 enum value object (`enum: typeof Enum`) with literal cases.
    - Descriptors provide strongly-typed `query(client, input)` and `export(client, input)` methods calling the existing typed operation paths with zero `any` or casts.
    - Surfaces without registered tables emit no `tables` descriptor.
- Added: portal sign-in sessions (S3) through `typescript.Surface.Auth`, generated typed credentials and auth descriptors, and an optional auth runtime with `createPortalSession`. Access tokens stay in memory; refresh-cookie exchanges coordinate through Web Locks and BroadcastChannel, and authenticated requests retry once after a 401 with credential-version checks.

- Added: `devserver` package providing a framework-owned development supervision loop (file watching, debouncing, zero-downtime rebuild with `-ldflags=-w`, graceful child restart, process group isolation, SIGHUP termination, and auxiliary helper supervision).
- Added: parallel-safe test application boot concurrency in `testkit/postgres/application`. `Environment.Start` bounds concurrently booted applications to `DefaultConcurrency` (8 by default, overridable via `FOUNDRY_TEST_APP_CONCURRENCY`). Multiple applications within the same top-level test or its subtests share that test's slot, eliminating self-deadlock, and the slot is released only after the application completely shuts down and drains its database connections.
- Added: TypeScript client generator gap additions S1, S5, S7, and S8:
  - Enums (S1): declaration merging on enum types emitting `const <Enum>` with `cases` and `labels` mapping (typed with `Record<E, CatalogMessageKey>` or `Partial<Record<E, CatalogMessageKey>>`, omitted when no labels), wide integers stringified, and generic `enumLabel` runtime helper.
  - Upload constraints (S5): `manifest.Part` captures structured `content_types`, `extensions`, and `max_bytes` from validation rules and multipart limits; TypeScript runtime composes `FieldDescriptor.accept` and `FieldDescriptor.maxBytes`.
  - Schema constants & identity (S7): each entry module exports surface-filtered `schemas` mapping type names to Go `TypeID` strings; shared runtime exports generic `newIdentity(owner, id?)` helper.
  - Error codes (S8): application-wide `ErrorCode` const object and union type derived from manifest errors, with deterministic collision detection on PascalCase keys.
- Added: TypeScript client generator gap additions S6 and S9:
  - Frontend i18n keys (S9): framework-owned message discovery via `i18n.DiscoverDefinitions` from `lang/frontend`, populating `manifest.Locales.FrontendMessages`; TypeScript emits `FrontendMessageArguments`, `FrontendMessageKey`, and `formatFrontendMessage` mirroring backend `CatalogMessage*` rendering and plural patterns.
  - Public configuration (S6): `//foundry:config` supports `,public` tags on scalar and declared enum fields with `client:"env=...,fallback=...,kind=...,max=..."` metadata, rejecting secrets; Go generator emits `<Config>PublicConfig() []config.PublicSetting` for manifests; TypeScript client emits typed `PublicEnv`, `publicEnvSchema`, `decodePublicEnv`, `findPublicEnvProblems(env, prefix)`, and shared format validators (`isLocale`, `isCurrency`, `isTimeZone`).
- Removed: the v0.1 → v0.2 codemod (use `go run …@v0.2.0`).
- Fixed: the retirement exposure check finds deprecated declarations in imported export data built with `-trimpath`; tests no longer depend on the build-time GOROOT.
- Fixed: migration guide workflow now documents running `GOWORK=off go run github.com/weiloon1234/Foundry-Go/cmd/foundry@v0.2.0 codemod` while on v0.1.0 rather than invoking `go tool foundry codemod` before the tool directive is bumped.

## v0.2.0 — 2026-10-30

- **Breaking (v0.2 compile footprint):** Validation `Field[T,V]` and `Rule[T]`
  handles are now methodless structs, and their operations become descriptor-first
  package functions (`validation.Rules(field, ...)`, `validation.Check(rule, ...)`,
  `validation.WithLabel`, `validation.ValidateField`). Inline field and leaf rule
  execution and concrete DTO types are preserved without value boxing. In probe
  measurements, the 16-DTO declaration archive fell 58.08% in defined functions
  (6,302 → 2,642) and 39.94% in peak compiler RSS (347.17 → 208.52 MiB); its importing
  archive fell 85.70% in functions (4,182 → 598) and 60.87% in peak compiler RSS
  (249.88 → 97.77 MiB). Validation alone fell 278 → 72 marginal functions/DTO
  (−74.10%). Former methods on `Field` and `Rule` are removed, with no shims.
  See the current [validation guide](docs/guides/validation.md) and
  [endpoint guide](docs/guides/http-endpoints.md).
- **Breaking (v0.2 compile footprint):** HTTP endpoint and route configuration
  moves to trailing options (`http.Within`, `http.Timeout`, `http.Use`, `http.Errors`)
  and typed package functions. Route and payload descriptors (`Path`, `Query`,
  `Body`, `Response`, `Multipart`) are methodless, and idempotent replay binding
  is explicit via `modelbinding.BindIdempotent`. In probe measurements (including
  methodless validation), 16 endpoints (8 authenticated) fell 70.51% in defined
  functions (17,346 → 5,116) and 56.33% in peak compiler RSS (908.25 → 396.67 MiB);
  1 public endpoint fell 1,683 → 897 functions (−46.70%) and 147.42 → 126.09 MiB
  (−14.47%), and 1 authenticated endpoint fell 1,824 → 972 functions (−46.71%)
  and 158.88 → 131.58 MiB (−17.18%). Ordinary endpoint core fell 176.5 → 36
  functions/endpoint, and authenticated core fell 79 → 14 functions/authenticated
  endpoint. Former descriptor and fluent configuration methods are removed, with no shims.
- **Breaking (v0.2 compile footprint):** ORM Design 2 replaces column handle
  methods with methodless column handles and per-kind package functions
  (`orm.TextEq`, `orm.NumberGt`, `orm.KeyAsc`, `orm.EnumEq`, etc.). Query terminals
  and locking become package functions (`orm.All`, `orm.First`, `orm.Require`,
  `orm.Count`, `orm.Exists`, `orm.Lock`, `orm.AllLocked`), direct table operations
  become package functions (`orm.Find`, `orm.RequireKey`, `orm.Insert`, `orm.Update`,
  `orm.Delete`), and expression/rows arguments require explicit sealed adapters
  (`orm.TextExpr`, `orm.NumberExpr`). In probe measurements, 32 models fell
  77.93% in defined functions (24,236 → 5,349) and 74.90% in peak compiler RSS
  (1,353.6 → 339.7 MB); 1 model fell 1,327 → 730 functions (−44.99%) and 133.6 →
  99.0 MB (−25.90%), and marginal model cost fell 739 → 149 functions/model
  (−79.84%) and 39.35 → 7.93 MB (−79.85%). Replaced column, query, locking, and
  table methods are removed, with no shims.
- Add `foundry codemod` (runnable via `go run github.com/weiloon1234/Foundry-Go/cmd/foundry@v0.2.0 codemod`
  during migration or `go tool foundry codemod` once bumped), a type-aware AST and `go/types` migration tool
  that automatically rewrites v0.1 validation, HTTP, and ORM call sites to v0.2.
  It provides a dry-run inventory by default and refuses `--apply` if unresolved findings
  remain, preserving callback receiver capture order before upgrading `go.mod` and
  running `go tool foundry generate`.

- Allow gopls shutdown to finish pending workspace analysis within a separate
  30-second cleanup budget. Preserve caller cancellation, report cleanup deadlines,
  and retain process/output ownership until exit; cover shutdown beyond the former
  five-second limit with a deterministic batch regression.
- Select Go 1.27.3 through the root toolchain directive while retaining the Go
  1.27.1 consumer minimum. Update `golang.org/x/net` to v0.62.0, gopls to v0.24.0,
  govulncheck to v1.9.0 and TypeScript tooling's `source-map-js` to 1.2.2 for
  security fixes. Preserve module-only vulnerability findings for review under
  the existing policy, without exceptions.
- Run verification, backend races and security analysis as parallel macOS CI
  jobs with shared setup, per-profile Go caches, serial package compilation
  (`GOFLAGS=-p=1`) for the 7 GB runners, PostgreSQL 18 as the tested backend,
  independent time budgets and security evidence upload; exclude NOSCRIPT cache
  misses from Redis test execution counts. Preserve required tools, services and
  acceptance gates.

## v0.1.0 — 2026-10-27

**Highlights:** The native typed ORM replaces generated models and `database/query`.
This is a breaking change; see the [migration guide](https://github.com/weiloon1234/Foundry-Go/blob/7b364318/docs/guides/orm-migration.md).
Against the previous main, the 70-model app measured a 72% faster cold build, 76%
less cache and 78% smaller archives; reads were 11–57% faster with fewer allocations.
See the Stage 11 release-candidate measurements.

### Known limitations

The models-package archive is about 26.8% of the old size in the 70-model synthetic
app and 30% in the consumer fixture, against a 25% goal. At 70 models, median compiler
RSS is about 5.9 GB against a 5 GB goal. Per-model generic instantiation is a likely
contributor. ChainBuild is within measurement noise of its pre-4a baseline; its
strict no-slower target is not established. See the Stage 11 report.

- Preserve custom codec handling of nil interface comparison values without
  escaping compiler containment; cached adapter type mismatches retain their
  existing typed panic diagnostic without per-value isolation.

- Reduce database codec and query overhead while retaining H1 containment:
  private framework codecs use a direct path; custom codecs, validators and
  scanners retain panic/Goexit isolation. Native SQL receives sealed scanner
  errors, and model collection reuses scratch storage without publishing partial
  rows. Collection owns sequential driver iteration; native SQL scanning and
  closing keep their own isolation. Comparison binding isolates a bounded
  application batch and keeps earlier validation failures authoritative. Retained predicate literals stay opaque.

### Breaking data-layer changes

- Remove generated persistence models, drafts, query/projection wrappers and their
  generator directives. Handwrite `database/orm` declarations and `orm/rows`
  projections; DTO, enum, validation, configuration and transport generation remain.
- Remove `database/query`, all data-layer legacy bridges and compatibility aliases.
  The [migration table](https://github.com/weiloon1234/Foundry-Go/blob/7b364318/docs/guides/orm-migration.md#removed-api-spellings) lists every
  denied spelling and the native replacement. The retirement guard has no allowlist.
- Remove `Predicate.Not`, `rows.Count`, `RecordRead.All`, `SetQuery.All`,
  `ValueSetQuery.All`, `ValueCursorQuery.Key`, `expr.Select` for row values,
  `expr.JSONKind` and its constant re-exports, the `JSONPath` convenience methods,
  `rows.Compile/Preflight/Each`, `orm.Load/LoadMissing`, `orm.Mutate`, `model.NewID`, transitional
  morph aliases, and `datatable.Config.DownloadTimeout`. Keep row/aggregate
  `.Value()`, `Table.Find/Require/Update/Delete`, distinct scoped writes,
  `rows.Result`, the `*Read` terminals, `LoadFrom/LoadMissingFrom` and
  `Manager.DownloadTimeout`. Extension slots use native handles and explicit slots;
  removed owner/factory/model-binding helpers are covered in the migration table.
- Remove `rows.Query.All`; collect projections with `rows.Read(query).All`.
  Complete model reads retain hydration, retrieval callbacks and error propagation.
- Remove `rows.Paginate` and `rows.SimplePaginate`; use the `Result` methods.
- Remove `rows.Query.OrderBy`; use `rows.OrderBy(query, orders...)` for row and selected orders.
- Remove `rows.ExplainLocked` and `rows.ExplainAnalyzeLocked`; use the transaction explain family.
- Remove `orm.DoesntHave`; use `orm.Not(orm.Has(...))`.
- Remove `expr.JSONOrderedScalar`; compose `expr.OrderNullableRow(expr.JSONScalar(...))`.
- Remove `expr.NullFor`; compose `expr.NullableRow(v).Param(value.Null[T]())`.
- Remove `extensions.Scope`, `Owner.ModelName` and `Owner.Reference`; use the corresponding
  methods on `extensions.ORMIdentity(owner)`. Persisted `Owner.Scope` and storage-aware `Owner.Parse` remain.
- Remove `extensions.Owner.Active`; use `ActiveSubjects` and discard ordered keys when unused.
- Remove `rows.ScalarQuery` and `rows.ScalarNullableQuery`; use the corresponding
  `ScalarRowQuery` / `ScalarNullableRowQuery` constructor followed by `.Value()`.
- Remove `rows.CorrelatedScalarQuery` and `rows.CorrelatedScalarNullableQuery`; use
  the corresponding `CorrelatedScalarRowQuery` / `CorrelatedScalarNullableRowQuery` plus `.Value()`.
- Remove `rows.TransactionScalarQuery` and `rows.TransactionScalarNullableQuery`; use
  `TransactionScalarRowQuery` / `TransactionScalarNullableRowQuery` plus `.Value()`.
- Remove `rows.TransactionCorrelatedScalarQuery` and `rows.TransactionCorrelatedScalarNullableQuery`;
  use `TransactionCorrelatedScalarRowQuery` / `TransactionCorrelatedScalarNullableRowQuery` plus `.Value()`.
- Rename model-query `RequireFirst` to `Require` (row-result `RequireFirst` remains), and
  insertion-first `InsertOrFirst` to `orm.CreateOrFirst`.
- Rename `jobs.LegacyEnvelope` to `jobs.EnvelopeV1`, without an alias. Version-1
  bytes and default decoding are unchanged.
- Canonicalize UPDATE SET lists into model declaration order, with bindings in the
  same order. Frozen historical SET-order comparisons retain their original bytes.
- **Contract-ID change:** cursor request schemas now identify
  `github.com/weiloon1234/Foundry-Go/database/orm.Cursor[...]`, replacing
  `github.com/weiloon1234/Foundry-Go/database/query.Cursor[...]`. Regenerate clients,
  manifests and OpenAPI together. Cursor token bytes, version and model identity
  are unchanged. The historical datatable baseline is retained; the new native
  cursor contract cohort records every old/new protected-artifact hash.
- Add built-in validation message keys `foundry.decimal_positive` and
  `foundry.positive`. Applications with translation-completeness tests must add
  locale text for both keys.

- Document lone timestamps as developer-managed fields with `NoTimestamps` and
  a compiled migration example.

- Add codec-based `expr.Constant`, row-phase `expr.Row` and thin ORM/row
  `BoolOf` constructors, retaining typed scope, projection and codec boundaries.
- Add `application.WithQueryObserver` (and its infrastructure option) for all
  configured named primary/read pools, preserving isolated callbacks and argument
  redaction. Clarify native JSON startup validation, framework enums in rows and
  attachment stored-name migration.

- Go-way branch guardrails: compiler-case mapping, emitter/contract audit, separate
  release consumer and deterministic old/new synthetic application measurement tool.


### Earlier Go-way delivery history

These entries describe intermediate checkpoints. Stage 8 is now complete; the
breaking-change summary above supersedes their coexistence and pending-retirement notes.

- Complete Stage 8c: model generation retired, persistence models recognized
  natively and rejected deterministically after generation; the legacy engine is
  retained until 8d3.

- Add pilot migration-guide entries and recipes covering locked finds by key,
  handwritten model reference and identity, datatable isolated test schemas,
  per-package generation, and optional insert assignments.
- Add `RowComparison.Value` and nullable comparison values for datatable enum
  sorts.
- Support and document the short `Stable` spelling `expr.Value(Model.ID).Asc()` on
  datatable specifications.
- Complete Stage 8d2 behavior-test ports for database writes/reads, maintenance,
  factories, extension ownership/matching/slots, decoding and pagination. Native
  tests replay 53 captured legacy observations and retain existing frozen IDs,
  including nine pagination observations. Public legacy APIs and the engine remain
  for the separately authorized retirement step.
- Complete the integrated Stage 10 guides and editor coverage for handwritten
  ORM declarations, lifecycle writes, relations/expressions/rows and framework
  adapters. Examples are tied to compiled consumers; editor anchors and handwritten
  field comments retain completion, hover and definition coverage. DTO generation
  and published report/client contracts remain unchanged.
- Bounded per-model adjustments distinguish missing or hidden keys
  (`database.NotFound`) from visible rows rejected by the bound
  (`orm.ErrBoundExceeded`). Empty guarded results add one scoped key-only locking
  read; successful writes and unknown-commit handling remain unchanged.
- Prepare Stage 11 paired measurement tooling and its runbook. Final runtime,
  footprint and whole-app performance gates still require quiet-host measurements.

- Retire CurrentEmailDraft/CreatorDraft in favor of typed assignment helpers.
  Separate legacy oracle recording from ordinary behavior tests, migrate sensitive
  and mutator PostgreSQL coverage to ORM declarations, and enforce parsed import
  guards (including escaped paths). The three migration-before example files keep
  a temporary exception until Stage 8c; final oracle freezing remains pending.

- Complete the Stage 9 compiler catalogue (587 ported, 445 unaffected, zero pending)
  and begin the generated-consumer cleanup barrier. Add the reviewed oracle freeze
  harness; freezing and remaining legacy retirement are still pending.
- Publish the [ORM migration guide](https://github.com/weiloon1234/Foundry-Go/blob/7b364318/docs/guides/orm-migration.md) with compiled
  examples and breaking changes: explicit
  declarations/roles, typed assignments instead of drafts, explicit soft-delete
  capabilities, lifecycle observers and reconciliation-aware write outcomes.
  Business assignment helpers preserve supplied empty values and concrete owner keys.

- Complete retrieval streaming and cursor/page consumers through ORM read terminals,
  including complete-record DISTINCT ON. Migrate scalar, key, JSON, frame, set,
  recursive and derived-report consumers while preserving explicit legacy SQL oracles.
- Add derived-row aggregates, relation expression/pivot ordering and cursor
  compile/preflight functions through shared owners. JSONKind now has one database
  owner with compatible public aliases.
- Migrate root relation loading tests and editor probes to LoadFrom/LoadMissingFrom
  and handwritten field declarations. Remove unused audit-query draft helpers;
  generated outputs remain until the separate cleanup barrier.

- Add complete-model relation aggregate reads through expr.RelatedValue and
  rows.WithValue/Annotated, and LoadFrom/LoadMissingFrom for loading existing
  parents with query-owned relation limits. No parent statement is issued.
- Migrate office, tooling, HTTP model, extension and root-harness consumers to
  ORM declarations; retain generated coexistence and explicit legacy parity tests.
  Add owner-typed extension matching and AddFilesTo for bound attachment batches.
- Redact retained predicate, statement, assignment, numeric-bound, plan, cursor
  and pivot values, including private/nested formatting; explicit accessors keep
  their existing values and ownership contracts.

- Migrate application/profile, pivot lifecycle, relationship-filter and correlation
  consumers to ORM declarations. Migrate recovery, authentication and nested binding
  consumers while retaining model-first locking and typed reconciliation outcomes.
  Recovery uses WriteUnset to omit an unchanged revision rather than reassign it.
- Add correlated scalar grouping, selected-key DISTINCT ON and selected ordering,
  plus value-set DISTINCT ON, through the shared clause owners. Existing scopes,
  window bounds and nullable codecs are retained.
- Use ORM pagination result aliases in client contracts with explicit DTO mapping;
  published contract bytes and TypeScript sources remain unchanged. Generated
  coexistence and the remaining caller migrations stay at their existing barriers.

- Add rows.CompileRead, PreflightRead and EachRead for ordinary scalar, record and
  set results. Complete-model iteration shares the legacy/ORM batch owner, retains
  retrieval callbacks and duplicate IDs, and preserves returned callback errors
  without formatting them.
- Add expr.RelationFilter for expression-constrained relations, retaining target
  ownership and construction errors. Add scalar GROUP BY/HAVING/DISTINCT/DISTINCT ON
  and record/set DISTINCT package functions through the existing clause owners.
- Migrate shared-model upsert consumers and extend DISTINCT/conditional-expression
  consumers without changing persisted models or wire contracts. Remaining caller
  cutovers and generated-output retirement remain separate Stage 9 work.

- Continue Stage 9 consumer migration with shared model/catalog/report declarations,
  ORM query fixtures, lifecycle consumers and the query families recorded in the
  blueprint. Generated callers and ownership manifests remain until their cleanup
  barrier.
- Add lifecycle.CountObservers for callback-free registration counts, WriteUnset
  for typed omission inside live write hooks, and bounded RestoreEach/ForceDeleteEach
  operations through the existing lifecycle and reconciliation owner.
- Add scalar ordering/windows and correlated HAVING/DISTINCT/DISTINCT ON package
  functions, preserving selected-source boundaries and typed scope ownership.

- Complete Stage 7 with explicit application.WithTables registration, model-owned
  Tables lists, transactional ORM seeding and pagination consumer coverage.
  Declaration checks contain panic/Goexit per table; redacted binding, decoding,
  SQL and JSON-key failures retain diagnostic causes without granting HTTP status.
- Make the existing model scaffold emit handwritten ORM tables and extension
  declarations, with collision-safe identifiers. DTO generation remains supported;
  model/query emitter retirement remains a separate Stage 8 step.
- Begin Stage 9 wave 1: publish link, mutator, observer, distinct-input, article,
  profile, password and MFA declarations; migrate reporting authority, interval,
  transaction and profile lifecycle consumers. Retain generated APIs and ownership
  manifests until their dependent callers reach the cleanup barrier.

- Complete all 13 framework-store migrations with webhook, notification,
  attachment, extension and audit declarations. Preserve persisted identities,
  scoped lifecycle writes, bounded streaming and reconciliation outcomes.
- Move advisory database Unique/Exists rules to typed ORM stored-column lookups,
  preserving rule metadata, scopes, batch bounds and redacted diagnostics.
- Share extension loading through internal/extensionslot and page/cursor contracts
  through querycore, including shared Explain execution and plan decoding. Typed extension slots and HTTP cursor schema identities stay
  compatible; legacy adapters remain during Stage 8a retirement. Lanes B, C and D
  are integrated, with B34 editor anchors covering the declaration APIs.

- Complete the Stage 6 slices with creation/lookup writes, guarded adjustments,
  bounded pruning and explain functions. The Stage 6 measurement gate is pending.
  Numeric key handles no longer expose Increment/Decrement; ordinary numeric
  columns retain positive finite magnitudes and AtMost/AtLeast guards.
- Harden CreateOrFirst recovery to require its own insert's schema/table/index
  identity and confirmed child-savepoint rollback. AfterCommit failures retain
  committed outcomes and original causes without formatting application errors.
- Move shared limits to querycore and concrete observer lookup to database.
  Register ORM pruning through prune.ORMModel/ORMSoftModel; generated-query
  compatibility adapters remain available during Stage 8a retirement work.
- Use ordinary foundry:dto reporting declarations with handwritten row schemas.
  Frozen contract byte gates retain manifest/OpenAPI/client artifacts; reporting
  client and editor probes cover the datatable migration.

- Cut datatable sources over to `orm/rows.Query`, expression predicates and typed
  selected ordering. Migrate generated SQL selections to handwritten ORM/rows
  declarations; retain DTO descriptors, authorization, bounded streaming exports
  and repeatable-read pagination. See the datatable guide for consumer migration.

- Complete Stage 6b with transaction-only joins, subqueries, correlation and
  LATERAL. A go/types conversion guard pins phase boundaries across ORM and the
  generated API; no temporary input-role conversion exceptions remain.
- Add typed declaration roles for managed timestamps, source-write targets and
  primary keys. Mutated fields use Input carriers even when input and stored
  types match. Force-delete paths require the declaration's SoftDeletable token;
  the six deferred source-write compiler cases are now ported.
- Add declaration-owned extension identities/slots, thin extension handles,
  scoped model binding, HTTP pagination aliases and lifecycle-aware factories.
  Lookup diagnostics redact private/nested wrappers; wire contracts are retained.

- Add insert-select and source update/delete builders (6e3), retaining scoped
  sources, defaults, conventions, atomic bounded RETURNING and reconciliation.
  These set writes skip per-model lifecycle callbacks; typed declaration roles
  now enforce their source-write exclusions.
- Complete Stage 6d with handwritten, startup-validated JSON path declarations,
  typed map keys/indices and explicit missing, SQL NULL and JSON null behavior.
- Migrate seven more framework stores (8/13 total), preserving schema and wire
  contracts. Add scoped keyed `orm.Update`/`Delete` through the ordinary lifecycle.
- Add typed UUID seek predicates and bounded `UpdateEach`/`DeleteEach`, with full
  candidate locking, one transaction/savepoint, lifecycle callbacks and typed
  reconciliation candidates. Remaining store migrations are separate work.

- Complete Stage 6c with result/scalar cursors, read/page adapters and transaction-only
  result locks. Sensitive cursor keys fail before SQL across projections, sets,
  CTEs, relation aggregates and computed expressions in both query APIs.
- Add typed windows and frames (6d1), plus text, temporal, interval and geographic
  functions (6d2), preserving row/selected phases, NULL behavior and codecs.
- Add computed/partial conflict targets and stored/proposed calculations (6e2),
  including scoped scalar subqueries; retain the documented set-write lifecycle.
- Migrate the outbox store and publisher to ORM declarations (Stage 7 slice 1),
  preserving public event/job APIs, locking, payload codecs and commit outcomes.

- Complete Stage 5 with typed pivot relation writes: Attach/Detach/Sync/Toggle/
  UpdatePivot package functions reuse the lifecycle, scoped endpoint locks and
  atomic bounds. Hook-free batches use set writes; failures retain typed
  reconciliation candidates without publishing partial success.
- Add ordinary/transaction CTEs, recursive UNION/UNION ALL and all six record
  and scalar set operators (6c2), retaining decoder identity, input windows,
  output scopes, nullability and transaction locks.
- Add immutable column/constraint conflict policies and Upsert/UpsertMany (6e1).
  Mutators, proposed-value encryption, timestamps and RETURNING remain active;
  upserts skip per-model callbacks and automatic audit. DO UPDATE retains global
  scopes; unconditional updates suppressed by those scopes roll back the batch.

- Complete 6a with typed raw fragments (`expr.Raw`, `RawWithCodec`, `orm.WhereRaw`)
  and opt-in `foundry lint --no-raw`. Fragments retain query scopes and transaction
  ownership; raw-bearing statements use private detector fingerprints. The lexer
  rejects ambiguous syntax; lint is a best-effort source policy, not a runtime proof.
- Add complete model/projection record adapters and transaction-only record and
  projection composition (6c1), preserving derived windows, decoder identity,
  retrieval callbacks and inner locks; completed-result terminals follow in 6c3.
- Add opt-in model audit policies and typed historical readers (B5d), reusing
  Automatic/Exclude/Redact, stored codecs and transactional observer capture.
  Updates capture touched fields; creates/deletes capture complete snapshots.
  Historical reads distinguish omission, absence, SQL NULL and redaction.

- Complete read relations with typed aggregate slots (`ValueOf`, `expr.Related`,
  `Pivot`) loaded through `With`/`Load`/`LoadMissing` (4d). Each slot keeps its
  own grouped statement per eligible-key batch, shared limits and typed results.
- Add row-phase ON comparisons, independent scalar/IN/EXISTS subqueries (6b2),
  explicit correlation and model/projected cross/inner/left LATERAL (6b3).
  Sealed source validation rejects unwrapped selections and foreign join scopes.
- Add separate complete-model retrieval hooks/observers and typed global scopes
  (B5c). Callbacks run on closed, fully hydrated batches; tenant scope errors,
  including source panic/Goexit, fail closed across both APIs. Raw model reads
  dispatch retrieval callbacks while retaining their scope/routing bypass.
- Preserve observer ownership for pointer primary executors and internal enclosing
  transactions through the shared concrete-owner lookup; wrappers remain untrusted.

- Add outer/cross joins, nullable scopes and typed column lifting (6b1).
  `LeftScope`/`RightScope` now accept sealed preserved-side interfaces. Inferred
  calls remain valid; explicit type arguments change from `[L,R,M]` to `[S,L,M]`
  and `[S,R,M]`, respectively.
- Give ordered input columns the same stored-value aggregate capabilities as their
  ordinary kinds, with a framework-only marker. R1 retains the limit of 25
  exported methods and the existing footprint ceilings.

- Add typed exact, float and interval aggregates, sealed ordered Min/Max,
  Count variants and immutable FILTER (6a3), with GROUP BY/HAVING, selected
  ordering and keys, and read-only DISTINCT/DISTINCT ON. Nullable aggregate
  `Param(V)` supplies a required fallback; raw fragments are delivered in 6a4.

- Add per-write hooks, typed observers and persisted change tracking (B5b), with
  stage-major callback order, observer-only models and nullable input draft getters.
  Require explicit set-write acknowledgement, preserve force-delete visibility,
  and share redacted callback/codec errors and trusted observer lookup. After-commit
  work remains process-local; durable outbox/audit effects use the supplied transaction.

- Add typed row and selected expressions, arithmetic, casts, comparisons,
  Count/Exists and `rows.MapSelected` (6a1), plus CASE/COALESCE/NULLIF (6a2).
  Keep row, selected and HAVING phases distinct; preserve parameter ownership and
  deduplicate references. Internal SQL bridges now validate seven capability
  families and dispatch observer lookup only through concrete framework owners.

- Add typed field mutators, input-column kinds and `InputKeyOf`, with startup
  validation of `Mutate<Field>`/`Access<Field>` methods and redacted mutator errors
  shared by both data APIs (B5a). Stored lookup keys retain their type; distinct
  mutation inputs disable automatic UUID creation.

- Add typed pivot relations, has-one/has-many-through, one-of-many choices and
  polymorphic relations with immutable constraints and batch-bounded eager loading
  under shared scopes and budgets (Stage 4c). The old API remains unchanged.

- Add has-one, immutable constrained direct eager trees, `LoadMissing`, shared
  relation limits and nested `Has`/`DoesntHave` predicates with batch-bounded
  statement counts (Stage 4b). The old API remains unchanged.

- Add opt-in scoped N+1 statement-shape detection, test assertions and configured
  HTTP warnings with bounded diagnostics (Stage 4a). Only shared-compiler shapes
  display SQL structure; raw SQL uses instance-keyed fingerprints. Violations carry
  bounded call sites, and transaction-control events remain excluded by provenance.
  Compile shapes only inside active scopes; inactive compiles allocate no tracking state.

- Add `Table.Raw` and `rows.Raw` with exact named-column hydration, no automatic
  scopes or read routing, and existing model encryption opening (Stage 3.1d).

- Add cursor pagination and key-chunk package functions with shared old/new token
  handling and unchanged HTTP pagination contracts (Stage 3.1c).

- Share encrypted-field orchestration across old/new data layers; add restricted
  encrypted handles, typed password codecs and write-outcome coverage (Stage 3.1b).
  Reject encrypted types bound as ordinary columns or projections at startup.

- Add typed JSON and interval column constructors, literal `IContains`, and production
  codec/ownership coverage with 30 compiler-rule ports (Stage 3.1a). JSON retains
  `Asc`/`Desc` and `IsJSONNull`; `Kind`/`Length` expressions remain Stage 6d.

- Flatten column method sets and private relation adapters; preserve public methods
  and add per-kind/model-growth footprint budgets (Stage 3.0). Deliberately remove
  the formerly promoted `.Column` field; no consumer migration is needed on this branch.

- Add `database/orm`, `orm/expr` and `orm/rows` for handwritten typed table and row
  declarations, common reads/writes, strict positive numeric adjustments, direct
  eager relations, inner joins and projections. Shared query planning and metadata
  remain in the existing internal owners; the old `database/query` API is unchanged.
- Add server-side `validation.Positive` and `validation.DecimalPositive` rules.
- Add the independent `goway` fixture: 56-statement old/new SQL, binding and value
  equivalence, compiler rejection cases, compile footprint budgets, benchmarks and
  an opt-in PostgreSQL smoke test. Invalid nullable inner codecs fail before SQL.

- H1 follow-up contains Redis TLS peer/connection verification, client-certificate
  selection, random-reader, key-log writer, signer (including selected certificates),
  clock and session-cache delegates. Startup regressions cover returned errors
  where supported and panic/Goexit; TLS 1.2 and 1.3 session-cache writes are covered.
  Post-startup delegate failures on reconnect and a recorded Close-time failure
  are covered.
  Read/Write per-I/O isolation is removed in favor of per-delegate containment,
  eliminating hot-path channel and goroutine allocations (`BenchmarkTLSReadWrite`,
  64-byte loopback TCP echo, darwin/arm64, `GOMAXPROCS=4`: 28 allocs and 1,216 B
  before; 0 allocs and 0 B after) while closing connections only on delegate
  failure or contained panics, leaving connections usable across read timeouts.
  Unit tests cover wrapped ECH rejection verify in panic,
  Goexit and returned-error modes without a live ECH handshake.
  Database observer Goexit is contained while retaining query cleanup. Failed
  raw-body error inspection remains HTTP 500; CSV inspection failure retains its
  cause. Nested JSON recovery does not leak metadata from handled failures;
  two-child decoder propagation and joins retain earlier panic/Goexit classification
  and exact HTTP 500 response bytes, while returning only the ordinary child stays
  HTTP 400.
  Reports retain independent transaction and rollback attributes, and successful
  slow statements retain an empty error code.

- H1 review corrections preserve asset-drain reporting, terminal JSON diagnostics,
  enum `errors.As` identity and distinct structured fault notes. Cache/config JSON
  callbacks and downstream error matching use bounded containment. Structured
  database/HTTP reports accept known codes and captured framework operations;
  arbitrary adapter metadata is retained structurally but omitted from reports.
  Public CLI `Report` remains an intentional operator-facing presentation API
  that calls application `Error()` inside isolation; runtime redaction guarantees
  do not apply to that explicit presentation contract.

### Application-error containment (H1 / B37)

- Restored encoding/json map-key precedence for named string keys that implement MarshalText (regression from H1).

- Carry containment onto the native ORM after query-engine retirement: isolate
  mutators and hydration, retain immutable cursor/write diagnostics, and use the
  shared SQL callback owner. Preserve canonical UPDATE SET order and native
  conflict provenance; no retired engine or API is restored.

- Retain attachment-owned publication diagnostics through nested operation and
  extension-transaction containment, including uploads invisible to a transaction
  snapshot. Preserve `fault.Invalid`, the fault message and unpublished operation
  identity. A shared internal immutable marker now also owns importer and
  registration diagnostics; application-created faults remain redacted.

- Preserve framework-owned container construction and plugin configuration
  diagnostics, including missing dependencies, constructor cycles, type mismatches,
  nil services, unknown configuration fields and decoder/validator failures.
  Savepoint and cleanup aggregation retain immutable diagnostic text and all
  outcome causes. Shared neutral wrappers and direct foreign capsules preserve
  marked diagnostics without trusting application-created faults or formatters.
  This corrects diagnostic text; public signatures and classifications are unchanged.
- Capture diagnostic provenance at handwritten and generated framework construction
  sites. Preserve source-owned enum, codec, query, storage, authentication, HTTP,
  job, email, CLI, idempotency and WebSocket diagnostics through nested callbacks
  and cleanup. Built-in CLI usage and protocol/status errors are marked at their
  framework return sites, including cookie/URL-signature and storage-address
  failures; application-defined messages and codes stay untrusted.
  Database
  owners capture known operation/code diagnostics after settling write and commit
  outcomes; application-created database errors and custom code text remain
  untrusted. Supervised pubsub handler failures retain their terminal identity
  through presentation wrappers. Public
  fault sentinels retain their concrete type and exact identity; their captured
  text cannot be replaced by mutating an exposed fault. Application-generated
  code and application-created faults do not receive framework provenance.
- Structured failure reports now read immutable framework notes and panic frames.
  Arbitrary application fault messages and unknown custom classification text are
  redacted. This is a diagnostic logging compatibility correction; classifications
  and inspectable causes remain available. Error-returning APIs may add internal
  wrappers; use `errors.Is/As` for sentinel and typed identity.
- Preserve importer-owned CSV/XLSX diagnostics and typed input-error causes through
  callback redaction, including oversized XML tokens, forbidden document types and
  “import XLSX could not be read”. Archive-read failures retain their reader cause.
  Application reader and handler errors remain redacted. Restore locale/file/key
  diagnostics from localization catalog loading without exposing filesystem errors.
  Keep registry-owned duplicate and override diagnostics through provider callbacks.
  Snapshot owned diagnostic text so mutating an inspectable fault cannot expose
  application text through importer or registration errors.
- **Compatibility correction:** canonical JSON map-key `MarshalText` panic or
  Goexit now returns HTTP 500 instead of HTTP 400 on `e1c2356a`. These are internal
  failures; ordinary returned key-codec errors remain invalid input (HTTP 400).
- Redact callback and codec failures without formatting application errors. Keep
  causes available through `errors.Is/As` and preserve classification precedence.
- Shield SQL and JSON libraries from application error inspection with opaque
  failures, restoring causes only after the library returns. Add guarded adapters
  for indirect SQL values, built-in PostgreSQL conversions and JSON/text methods.
  Native List streaming and nested value wrappers retain contained cause identity.
- Bound and contain error inspection in pagination, seeding and migrations.
  Failed inspection cannot become success, a missing row, or a retry decision.
- Add `postgres.Config.RegisterTypes` and its scoped `TypeRegistry` for custom
  native codecs. Connection-owned wrapping preserves descriptor aliases and
  registration order. This is a compatibility change: move native registrations
  out of query rewriters and into the hook; see the [PostgreSQL guide](docs/guides/postgresql.md#custom-postgresql-types).
- Remove per-rewrite catalog queries. A public pgx encode-plan sentinel rejects
  native registration during custom rewrites, naming the Foundry hook and
  discarding that connection without retry. Unchanged rewrites preserve caches
  and issue no additional server statements. Type loading uses a protected
  setup search path and restores the original scope. Dependencies are unchanged.
- Contain field-mutator and autocommit-decoder failures; close rows and retain
  unknown write outcomes. Restore legacy-driver cancellation checks and cleanup.
- Keep enum round-trip decode causes diagnostic-only for HTTP classification.
- Preserve HTTP JSON error status and response bytes when retaining diagnostic
  causes, except for the canonical JSON map-key `MarshalText` panic/Goexit
  400→500 compatibility correction above. JSON conversion and HTTP
  error-classification Goexit now return a contained failure instead of
  terminating the caller's goroutine.

### Credential contention and subject creation (B39)

- Handle both subject unique indexes during concurrent token, session and
  challenge creation. Retain scoped locking, stored-identity validation,
  capacity limits, revocation and single-use behavior without automatic retries or schema changes.
- Classify confirmed credential lock/deadlock/serialization rollbacks as conflicts,
  preserve pool overload and deadline classifications, and retain database causes.
  Bounded, isolated inspection includes custom `As`; committed or unknown outcomes,
  typed-nil results and inspection failures prevent optimistic classification.
- Add concurrent first-subject and forced lock/pool contention regressions, plus
  safe diagnostics for unexpected token issuance failures.

### Editor probes and database conflict and callback failures (B34–B36)

- Update editor probes for `http.SignedAuthenticated` and authenticated route
  completions after the endpoint constructor changes.
- Preserve server-reported schema and table in `database.Detail` and expose them
  through `database.Error.Schema()` and `.Table()`. Native `orm.CreateOrFirst` requires the
  schema, table and constraint to match the resolved destination's unique index.
  Missing metadata, cross-schema collisions and child-relation violations fail
  closed. Deferred commit failures do not trigger lookup or retry.
- Wrap local and observer AfterCommit errors before callback isolation formats
  them. Causes retain `errors.Is` and `errors.As` identity and the committed
  outcome without invoking their `Error()` or formatting methods.

### Pubsub test synchronization and scope-source isolation (B32/B33)

- Synchronize pubsub ownership and admission tests with blocked-goroutine barriers
  and callback channels, including shutdown cancellation, so host load cannot
  change their ordering or expire their test deadlines.
- Isolate lazy global-scope sources and wait for actual callback exit. A panic or
  `runtime.Goexit` leaves a cached, safe `fault.Panicked` error; later reads,
  writes, relations, aggregates, joins, subqueries, cursors and chunks that apply
  those scopes fail before issuing SQL instead of running unscoped.

### Asset navigation fallback and validated framework seals (B30/B31)

- Add `AssetMount.WithNavigationFallback(net/http.Handler)` for missing HTML
  navigations inside mount middleware, and export the shared
  `http.IsHTMLNavigation` predicate. Existing assets, typed JSON errors, route
  and SPA precedence, and SPA exclusions retain their behavior. The handler
  owns its response and receives no mount cache headers.
- Validate distinct framework capabilities for observer metadata, autocommit
  queries, statement outcomes, relation collections and error diagnostics.
  Inferred zero seals fail closed; concrete ownership checks prevent application
  wrappers from capturing capabilities. Unknown database wrappers count as
  observed; previously supported concrete pointer/value owner forms remain
  recognized. Pure adapter markers remain no-ops with no capability.
- Copy relation loader input slices before publishing collections and links.
  Normal caller APIs and generated/persisted formats are unchanged; internal-seal
  bridge signatures are a documented security correction. See
  compatibility.

### Temporal precision (B29)

- Linux system clocks retain sub-microsecond nanoseconds, causing system-clock
  instants to fail binding under database codecs that reject sub-microsecond
  values ("invalid database codec value or destination", returned as HTTP 500).
- Normalize application time sources (`clock.System.Now()`) and temporal value
  constructors (`temporal.NewDateTime`, `temporal.NewTime`, `temporal.ParseDateTime`,
  `temporal.ParseTime`, `temporal.ParseLocalDateTime`, `temporal.DateTime.Add`,
  `temporal.LocalDateTime.Add`) to microsecond (PostgreSQL) precision by truncating
  sub-microsecond fractions without rounding up.
- Database codecs remain strict: raw `time.Time` bindings with sub-microsecond
  nanoseconds continue to be rejected rather than silently truncated.
- Consumer migration note: consumers may remove app-level truncating clocks if
  they were introduced only to avoid binding rejections; raw `time.Now()` values
  bound directly without framework temporal types must continue to truncate
  to microsecond precision.

### Compile footprint

Go compiles every method of each generic type reachable from a type's method
signatures and fields, in every importing package. Generated models and endpoint
types no longer expose such edges, so packages that only read a model or declare a
plain endpoint stop compiling query engines and signed/idempotent families.
Measured on the consumer fixture: a package reading `Order.TotalCents` 70.9 MB →
4.7 MB (compile 850 → 113 MB RSS), one typed query 76.4 → 20.8 MB, a model
without relations 12.2 → 0.62 MB, a plain endpoint 16.4 → 4.9 MB. Typed
contracts and runtime behavior are unchanged. See the
[build resources guide](docs/guides/query-build-resources.md).

- Generated models replace `FoundryQuery()` with the methodless witness
  `FoundryModel() query.ModelRef[M]`; add `query.NewModelRef` and
  `query.ModelQueryOf`. `factory.Model` is an alias of `query.ModelQuery`.
  Migration: regenerate; a hand-written `FoundryQuery()` becomes `FoundryModel()`
  built with `query.NewModelRef`.
- Model declarations move from receiver methods to unexported package functions:
  `define<Model>Relations`, `define<Model>Aggregates`, `define<Model>Extensions`
  and `define<Model>GlobalScopes`. Migration: rename the method, keeping its body
  (`func (Order) DefineRelations() OrderRelationSet` →
  `func defineOrderRelations() OrderRelationSet`). The old method form fails
  generation with a diagnostic naming the exact function signature.
- Endpoint transition methods become top-level functions: `e.Signed(s)` →
  `http.Signed(e, s)`, `e.Idempotent(st, d)` → `http.Idempotent(e, st, d)`, plus
  `http.IdempotentSigned`, `http.SignedAuthenticated`,
  `http.SignedOptionalAuthentication`, `http.IdempotentAuthenticated`,
  `modelbinding.Idempotent` and `modelbinding.IdempotentAuthenticated`.
- Add regression guards: a generator closure guard
  (`internal/generate/closure_guard_test.go`) and export-archive budget probes
  (`tests/fixtures/consumer/footprint_test.go`).

### Redis key inventory (B28)

- Add service-free `infrastructure.Plan.RedisKeys` and
  `application.Builder.RedisKeys` inspection, grouped by named Redis connection
  with sorted exact feature/namespace prefixes. Include cache metadata and fill
  leases, jobs, coordination, realtime and separate pub/sub channel requirements.
- Add typed `RedisRateLimitStore` and `RedisLockoutStore` declarations through
  `WithRedisStores`, sharing resolved configuration with runtime construction.
  Add the `application.RedisKeysCommand` CLI helper for `redis.keys --json`.
  Existing store APIs and persisted key formats remain unchanged. See the
  [Redis guide](docs/guides/redis.md#inspect-configured-redis-key-permissions).

### Documentation and editor accuracy

- Reconcile current guides with delivered query, events/outbox, authentication,
  HTTP, storage, localization and client APIs. Keep dated acceptance records
  tied to their recorded source. Check explicit stale future-work claims against
  the master milestone table through `make docs-check`.
- Preserve original Go field help on generated query/draft/projection/change,
  extension, JSON property, transport validation and configuration selectors,
  including imported nested settings. Keep managed model notices opt in through
  `--field-docs`. No runtime, schema or public signature changes are required.
- Cover original help and recent field-computation, geographic-distance and
  transactional-setting APIs through real gopls completion, hover and definition.
  Clarify generation, formatting and read-only agent inspection workflows.

### Configured queued event outboxes (B26)

- `application.EventOutbox(key, destination)` and `features.outbox.events` bind
  typed event producers, framework delivery jobs and publisher routes to named
  durable job connections. Build validates destinations, feature enablement and
  durability before startup. Connections share one delivery job using their
  default queue/policy; zero-listener topics succeed and queued listeners keep
  their separate jobs. Existing direct composition remains supported, with
  `events.QueuedOutboxDefinition` exposing the private payload's registration
  definition through type inference. No wire format or migration changes.

### Existing consumer capabilities retained

- Preserve the typed spherical-distance expressions and validated geographic
  points introduced in `43a10d9`, with SQL compilation in the shared query engine.
  See [geographic distance](docs/guides/geographic-distance.md).
- Preserve `settings.Key.EnsureIn` from `38a8be6` so transactional seeders initialize
  defaults without replacing existing values. Parent rollback includes the
  initialization; see [settings](docs/guides/settings.md).

### Typed runtime compilation footprint

- Share record-field codec metadata across model owners while retaining concrete
  getters, keys, mutation inputs and complete result decoders.
- Share HTTP transport preflight/publication and JSON/validation execution
  envelopes without changing typed endpoint declarations, handler signatures,
  lifecycle ordering or resource cleanup ownership.
- Share datatable declaration and request validation metadata while preserving
  typed SQL scopes, rows, actors, filters and export callbacks. Existing consumer
  calls and generated output remain unchanged; no deprecated APIs are added.
  Matched Boss Club builds retain 0.69% less combined build/vet/race cache and
  improve cold-build median by 1.19%; unchanged-build timing ranges overlap.
  See [runtime build resources](docs/guides/query-build-resources.md).

### Query compilation footprint

- Share remaining upsert policy/index-target planning, correlation qualification,
  INSERT SELECT and joined UPDATE/DELETE SQL assembly across concrete model and
  source types. Keep public query calls, generated declarations, codecs and
  transaction/lifecycle behavior unchanged; no consumer source migration or
  deprecated compatibility methods are introduced. Matched ordinary builds use
  13.2% less cache and a 30.6% smaller consumer archive; see the
  [continuation measurements](docs/guides/query-build-resources.md).

- Preserve the typed query API while isolating the non-generic SQL/planning
  engine in `internal/querycore`, sharing model-independent builder state,
  declaration checks, global scopes, ordering, keyset predicates, SELECT planning,
  write eligibility and mutation SQL assembly, projection mapping, complete-record
  selection, joins and cursor hashing. Query filtering/execution and generated declarations retain their
  signatures. Optional stored-field computations move to typed functions; follow
  [the migration table](docs/guides/typed-field-computations.md). No database migration
  is required.
- A controlled private SQL-engine edit rebuilds two packages instead of 159;
  additional retained cache drops from 8.42 GiB to 6.33 MiB. Add matched native
  build/cache measurements and ownership regressions; see the workloads and
  limits in [query build resources](docs/guides/query-build-resources.md).

### TypeScript generator performance

- Received DTO naming walks schema references in linear time, including recursive
  graphs, instead of repeatedly scanning the full catalogue.
- The renderer parses immutable embedded runtime text once and reuses each
  entry's owned manifest snapshot. Public APIs, generated bytes and guarded
  publication remain unchanged; see the [renderer benchmarks](docs/guides/client-contracts.md).
- Five alternating native samples measured 6–30% less ordinary rendering time,
  80% less time for a deep schema chain, and 8% less time for a complete
  eight-surface generation check. The guide records workloads and timing limits.

### ORM performance

- Typed model queries reuse validated immutable column selections and avoid
  rebuilding an unused mutation column map during reads. Identifier quoting
  and LIKE escaping allocate less while preserving SQL and bindings.
- SQL codec scanners retain only their concrete decoder and destination,
  reducing per-column allocation size without changing validation or hydration.
  Existing generated models and consumer APIs continue to work unchanged.
- Independent consumer benchmarks compare direct SQL, framework SQL and typed
  ORM reads with identical SQL/pgx/codecs, plus database-free query compilation;
  see [ORM performance](docs/guides/orm-performance.md).
- Five alternating native samples measured 16–30% less query build/compile
  time, 23–57% fewer allocated bytes during compilation, and 7–13% fewer bytes
  for typed reads. Full verification, real PostgreSQL and focused database/
  consumer races passed; the guide records workload and timing limits.

### Developer operations primitives

- Owned rotating log sinks support bounded file listing/reading, rotation,
  descriptor-preserving clearing and closed-archive deletion. Generation IDs,
  async write barriers and existing rotation locks preserve ownership.
  `application.Services.LogFiles` borrows the existing channel owner.
- `http.RequestMetrics` provides bounded route histograms, owned interval drains
  and Prometheus output. `observability.EstimateQuantile` estimates window
  percentiles and exposes missing samples and overflow.
- Opt-in `http.SecurityRequestObserver` receives bounded query-free paths and
  trusted client addresses, including early rejections. Default completion
  events remain payload-free. Error reports retain validated declared routes.

### Datatable request rejection

- Datatable request bounds, undeclared sorts/filters, invalid scalar values,
  malformed direct request decoding and invalid export options now match
  `http.BadRequest`, so ordinary handlers return them unchanged as a localized
  HTTP 400. They retain `fault.Invalid` and underlying decoder diagnostics for
  Go callers. Declaration/configuration, source and infrastructure failures keep
  their existing classification; applications should remove broad
  `fault.Invalid`-to-400 mappings after adopting this revision.

### Security scan corrections

- Generator dependency discovery rejects option-shaped imports before export
  loading and separates package operands from Go command flags. Generation and
  scaffolding still support declarations awaiting their generated definitions.
- Remote attachment imports acquire `Manager.MaxActive` admission before
  downloading and retain it through validation, storage and publication. The
  upload preparer reuses the owned download bytes instead of copying the body.
- Unavailable HTTP responses contain panics from custom error methods during
  overload retry classification, preserving the safe 503 response and omitting
  `Retry-After` when classification fails.

### Framework message definitions in one set

- `application.MessageDefinitions()` returns the framework message definitions a
  configured catalog registers: validation, HTTP and pagination messages. An
  application building its own catalog declares them through it, so a message the
  framework adds later cannot be missed. The configured catalog uses the same
  function.

- Automatically discovers an installed libvips runtime without custom build tags,
  libvips development headers or build-time linkage: HEIF/HEIC, JPEG 2000, JPEG XL, bounded SVG rasterization,
  ICC-to-sRGB conversion, metadata policies and attention/entropy smart cropping.
  Configured application services, attachment variants and upload dimension rules
  share backend-aware inspection. Missing libraries leave portable imaging usable,
  emit a configured startup warning and return `imaging.ErrNativeUnavailable` for native
  requests. `NativeError()` explains discovery failures; explicit portable and
  required-native modes remain available. Native calls require cgo, while
  `CGO_ENABLED=0` builds remain portable.

- Adds portable lossy WebP output for stills and animations, typed lossless/lossy
  mode, quality and search effort controls. Lossless remains the default, alpha
  stays exact, and consumers continue to import only Foundry. Replaces the
  lossless-only codec and accounts for the new encoder's working buffers.

### Portable image editing expansion

- Extends immutable imaging plans with positioned fill/crop, one-axis resizing,
  downsize-only resize, padding with or without enlargement, absolute/relative
  canvas sizing, resampling selection and arbitrary clockwise rotation.
- Adds image creation, reusable image insertion with positioning/opacity and eight
  blend modes, alpha/luminance masks, plus invert, gamma, saturation, hue, sepia,
  threshold, pixelation and unsharp masking. Consumers use Foundry types and the
  existing attachment variant API; no new dependency is required for this stage.
- Preflights aggregate source/layer bytes, retained canvas and layer decoding,
  resized canvases and filter scratch before pixel processing. Plans and prepared
  layers are safe to reuse concurrently; failures return no partial image.
- Adds owned built-in/custom fonts, antialiased text with wrapping, kerning,
  alignment and positioning, plus filled/stroked shapes and immutable Bézier paths.
  Text, fonts and drawing scratch share the engine's bounds and attachment plans.
  The portable renderer provides left-to-right outline text; complex script shaping
  and color emoji are not implied. This stage adds no dependency.
- Adds explicit GIF/APNG animation preservation, including frame disposal,
  blending, timing, looping and transformations on each displayed canvas. Animated
  output is supported in GIF and PNG; unsupported outputs fail explicitly. Engine
  capability snapshots distinguish format reading, writing and animation support.
  Aggregate frames, pixels and retained buffers are admitted before decoding.

- Adds portable AVIF input, including 8/10/12-bit images, alpha, grids,
  clean-aperture cropping, rotation/mirroring and image sequences. Existing plans
  and attachment variants accept AVIF without consumer dependencies or OS libraries.
  Bounded container/bitstream admission precedes decoding; sequence counts,
  dimensions and timing are checked to reject silent codec fallback.

- Adds typed PNG/APNG compression selection and AVIF speed/independent alpha
  quality controls. Explicit zero AVIF speed is preserved; incompatible output
  formats fail validation. Clarifies that maximum AVIF quality still performs
  RGB conversion and 4:2:0 subsampling rather than guaranteeing exact RGB pixels.
- Preserves bounded-writer failures even when a codec ignores write errors,
  preventing oversized WebP output from being reported as a successful partial file.
- Checks extended WebP canvas dimensions against the coded VP8/VP8L header before
  decoding, so conflicting headers cannot bypass input pixel/workspace admission.

- Adds portable animated WebP input (lossy/lossless) and lossless output, with
  frame placement, alpha blending, disposal, timing, looping and complete plan
  transforms. The existing frame policy and attachment variant API apply.
  Checks nested coded dimensions and RIFF bounds before decoding, retains writer
  failures and rejects unrepresentable output dimensions/timing/loop counts.
- Corrects lossy WebP video-range color conversion and chroma interpolation;
  accounts for padded decoder macroblocks and fixed encoder hash-table scratch.
- Reduces fractional animation delays before APNG encoding when needed, allowing
  exact conversions from higher-frequency source clocks.

- Documents the configured `application.New` / `Services.Image()` path as the
  ordinary consumer entry point. The independent authenticated upload fixture now
  verifies image enlargement/padding, persisted colors and application-owned
  engine shutdown.

### Configured Cloudflare mail and direct attachment sources

- Adds `email/cloudflare` and `infrastructure.CloudflareMail` with generated
  `API.AccountID` configuration. Consumers choose Cloudflare alongside SMTP,
  Resend, Postmark, Mailgun and SES through the existing named mailer settings,
  including failover. The adapter reuses MIME, storage and bounded HTTP handling;
  it checks response envelopes and the general 5 MiB message limit, and never
  retries an uncertain submission automatically.
- `Message.AttachUpload(ctx, http.UploadedFile)` captures a browser upload without
  storing it, closes its reader, and uses shared media detection. The resulting
  message survives request cleanup and works with every mail adapter.
- `Message.AttachStored(file)` accepts a Foundry attachment file, owned attachment
  or loaded single-file model slot. `EmailAttachment()` exposes its pinned
  reference for typed queue DTOs. Stored bytes resolve through the mailer's disk
  registry; runtime upload bytes still require persistence before queueing.
- Documents consumer provider configuration, environment secrets and the common
  attachment API, with executable application, HTTP and stored-model fixtures.

### Translatable pagination labels

- Numbered, simple and cursor pagination label their page number and size
  parameters with `pagination.NumberLabelKey` (`http.pagination.page`, "Page")
  and `pagination.SizeLabelKey` (`http.pagination.size`, "Page size"). Their 422
  issues and messages name the field in the request's language instead of the
  wire name, and exported query metadata carries the keys.
- `pagination.MessageDefinitions()` declares them; configured applications
  register them beside the validation and HTTP messages. Untranslated English
  messages now say "Page" and "Page size" rather than `page` and `per_page`.

### JSON catalogs shared by Go and browser clients

- `i18n.ReadTemplates` reads a catalog tree with `Load`'s layout, limits and
  errors but without definitions, so an application can declare its own keys
  before `NewCatalog` compiles the templates. `Load` now uses it.
- Generated clients export `catalogTranslations`, which flattens imported JSON
  catalog files under the Go rules, and `formatText`, which formats any key with
  the validation message renderer and an explicit plural argument. They also
  export `formatMessage`, typed by the new `CatalogMessageKey` and
  `CatalogMessageArguments` from the exported catalog, which takes the plural
  parameter from the declaration.
- The semantic identifier grammar and message limits are emitted from Go into
  the runtime, where realtime frames and catalog keys share one check.
- Every generated entry exports `catalogLocales`, the catalog's default and
  supported locales as a frozen literal (or `undefined` without a catalog), which
  bundles without the embedded manifest.

### Enum label keys for type-prefixed constants

- `//foundry:enum labels=prefix trim_type=true` derives label keys without the
  enum type's name, so `ProjectStatusDraft` of `ProjectStatus` gets
  `prefix.draft` instead of `prefix.project_status_draft`. It is opt-in; existing
  keys are unchanged. A case that does not begin with the type name fails
  generation, and case names in descriptors and the manifest stay the Go names.

### Client surfaces and shared runtime modules

- `typescript.Surface` declares a portal's client entry: `Options.Surfaces` and
  the variadic surfaces of `typescript.ExportCommand` publish
  `<prefix>_<name>_foundry.gen.ts` beside the full entry, with the same API
  restricted to route and channel ID namespaces (`admin` selects `admin.login`,
  not `administration.list`) and literal route path prefixes (`Paths:
  []string{"/api/admin"}` selects `/api/admin/orders/{id}`, not
  `/api/administration`) and guards (`Guards` selects every channel declared for
  a guard that occurs in the manifest). Each embeds only its projection of the
  manifest, built by the new `manifest.Manifest.Project` and `manifest.Selection`.
- Generated entries import the shared runtime modules
  `<prefix>_runtime_foundry.gen.ts` and `<prefix>_runtime_realtime_foundry.gen.ts`,
  which have no top-level side effects, so bundlers drop unused features. A
  surface without channels does not load the realtime module. Schema names,
  identity brands and runtime classes are shared by every entry of a directory.
- Entries embed compact manifest JSON, and generated modules compile with
  `isolatedModules` and `verbatimModuleSyntax`. `typescript.Render` still returns
  one self-contained module.
- On the client fixture, an HTTP-only seven-operation surface bundles to 14.9 KB
  gzip against 19.2 KB for the full entry (esbuild, minified).

### Per-guard token lifetimes

- `token.New` and `application.NewTokenGuard` accept options; `token.WithLifetimes`
  shortens one guard's personal, renewable or challenge lifetimes below its
  store's, so admins can expire sooner than users on one configured store. A zero
  `Lifetime` keeps the store's; a longer duration, one invalid for its mode, a
  renewable access lifetime below `AccessGrace` or a repeated option fails
  construction. Issued families keep their lifetime across refreshes.

### Encrypted model fields

- `database/encrypted` adds Laravel-style encrypted casts: model fields of type
  `encrypted.Text` and `encrypted.JSON[T]` (optionally `value.Nullable`) take
  plaintext in drafts (`encrypted.NewText`, `encrypted.NewJSON`) and read it with
  `Reveal`/`Decode`, while the column stores an AES-256-GCM envelope.
- Writes seal values inside the write transaction with the database key ring;
  every hydration path decrypts while scanning and fails rather than publishing
  ciphertext. Values are bound to table, column and the row's
  application-assigned primary key, so copied ciphertext does not decrypt.
- Configured applications pass their `Encryption` key ring to every database
  connection (`infrastructure.WithDatabaseEncryption`,
  `database.WithEncryption`); without one, encrypted reads and writes fail with
  `fault.Missing`. `DB`, `Tx` and `Session` expose `Encryption()`, and result
  rows carry it (`database.FieldEncryption`).
- Encrypted fields get `query.EncryptedField`/`NullableEncryptedField`, with no
  comparison, ordering, conflict update or SQL source mapping. Set-based writes
  reject encrypted assignments; generation rejects encrypted identity keys,
  database defaults, mutators and projections. `codec.WithEquality` lets change
  detection compare plaintext.

### Browser refresh-token cookies

- `http.DefineRefreshCookie(name, csrf)` declares an `HttpOnly` refresh cookie
  with fixed attributes (`__Host-`, `Secure`, `SameSite=Strict`, `Path=/`).
  `TokenCookieResponse` returns only the access token in JSON and sets the
  refresh secret in the cookie (Max-Age at the family's refresh-idle deadline,
  re-set on every rotation). `RefreshTokenCookie` reads the refresh credential
  only from the cookie, with no body or query string, and its handler stays
  `Tokens.Refresh(ctx, input.Body.RefreshToken.Secret())`.
  `ClearRefreshCookie(cookie, response)` clears it on logout.
- `RefreshTokenCookieLogout(cookie)` is a browser logout authenticated by the
  refresh cookie itself, so an expired access token no longer strands a live
  family: its handler passes a present credential to the new
  `Tokens.LogoutRefresh`, which revokes the family of a current, previous or
  consumed refresh secret (an expired family too) and reports `EventLogout`. A
  missing, malformed or unknown cookie revokes nothing and still answers success
  with the cookie cleared; a transient failure keeps the cookie. It requires
  `ClearRefreshCookie` as its response. Token backends implement the new
  `token.RefreshRevocationBackend`; the PostgreSQL backend does.
- Every endpoint that sets, reads or clears the cookie requires POST, TLS and
  no-store, and checks the cookie's origin protection first (which also
  prevents login CSRF). A refresh endpoint's 401 clears the cookie, and a logout
  endpoint clears it on success and on a 401 from its handler; 403, input
  rejections and transient failures keep it. A bearer-guarded logout whose access
  token is rejected by the authentication middleware keeps it and revokes
  nothing; browsers use the cookie logout instead. A refresh-cookie read must be
  paired with a response that sets or clears the cookie. Families from
  either transport behave identically. No refresh-reuse window is added.
- `EndpointInfo`, the manifest and OpenAPI describe `refresh_cookie` use: no
  request body and a cookie security scheme for refresh, and `Set-Cookie` on
  success and on 401. A cookie logout's description is `optional`, and its OpenAPI
  security also accepts a request without the cookie. The new DTO `AccessTokenResponse` has no refresh field.
- `RefreshTokenRequest` can now come from the refresh cookie as well as JSON.

### Realtime handshake tickets

- Browser SPAs that authenticate with bearer tokens can join WebSocket channels
  with a single-use ticket: `token.Tokens.IssueTicket(ctx)` on a guarded request,
  delivered by `http.TicketResponse` (POST, TLS, no-store), and offered as
  `foundry.ticket.<ticket>` beside `foundry.v1` (`websocket.TicketSubprotocolPrefix`,
  generated TypeScript `realtimeProtocols(ticket)`). Tickets never travel in a URL.
- `websocket.WithTickets(...)` (configured applications:
  `RealtimeDeclarations.Tickets`) redeems a ticket after the origin check in one
  atomic statement: unknown, expired or replayed tickets get 401, an undecided
  redeemer 503, and only `foundry.v1` is negotiated. A ticket authenticates only
  its own guard; one hub can list several token guards.
- `auth.BindStrategy`, `auth.Binder`, `auth.BoundCredential` and
  `Credentials.WithBound` let a strategy verify credentials exchanged at a
  trusted boundary. Transport capture never creates them, and every scope
  re-verifies them. A ticket connection is re-checked against its token family
  at every subscribe and authorization refresh, so revocation, refresh-token
  replay, expiry or a disabled subject disconnects it, while ordinary access
  refreshes do not.
- Token migration `000004_create_tickets` adds the hashed ticket table (family
  deletion cascades). `token.Config` gains `TicketLifetime` (default 30s, zero
  disables) and `MaxTicketsPerFamily` (default 8), configurable as
  `features.auth.tokens.config.ticket_lifetime` and `max_tickets_per_family`;
  `Prune` also removes expired tickets while tickets are enabled.
- `testkit/websocket.DialTicket` performs a browser-style ticket handshake.

### Application migration targets

- `Builder.Migrations(targets...)` declares the application's own migration
  targets. They join `App.Migrations()` after the framework feature targets and
  are validated with them at `Build`.
- `infrastructure.DatabaseSettings.MigrationGroups` is the one target resolution
  used by `Build`, `App.RunDatabaseCommand` and the PostgreSQL testkit: blank
  connections select the default, blank schemas the connection's schema (or
  `public`), targets on the same primary host/port/database/schema merge into one
  history, identical repeats collapse and conflicting definitions fail.
- `App.RunDatabaseCommand` runs one parsed database command against the
  `--database` connection (the default when omitted) without starting the
  application: it opens only that primary pool. Each schema on that database gets
  a runner with history in `<schema>.schema_migrations`, the testkit's location.
  It does not read `foundry_ops.schema_migrations` history from hand-built
  `DefaultPostgresConfig` runners.
- `migrate.PostgresConfig.SearchPath` runs migration SQL with one schema as the
  session search path and restores it afterwards.
- Database commands accept `--database` (migrate, `seed run`, `prune run`) and
  `--schema` (migrate). `command.Resources.MigrationTargets` and `DatabaseName`
  carry per-schema runners; rollback needs `--schema` when a database has
  several. Single-runner `Resources.Migrations` output is unchanged and refuses
  these selections.

- `migrate show --migration origin/id` prints one registered definition,
  including its SQL and Down statements, without database I/O
  (`migrate.Registry.Definition`, `migrate.Postgres.Registry`,
  `command.Command.NeedsDatabase`). `RunDatabaseCommand` connects only when the
  command needs the database.
- `foundry make migration` names the file after the migration ID, for example
  `20260911000001_add_record_label_migration.go`, so a directory lists
  migrations in their conventional run order. `--name` still names the Go
  function and ID constant; checksums are unaffected. Rename existing files
  freely if you want the same ordering.

### Migration definition snapshots

- `migrate.Definition.Clone` copies `SQL`, `Down` and `Requires`. Plugin
  migration registration, `App.Migrations()` and the PostgreSQL testkit now use
  it, so registered `Down` SQL no longer shares storage with the caller and a
  later caller edit cannot change what a rollback executes.
- `foundry make migration` emits an empty `Down` field for optional reviewed
  rollback SQL. Leaving it empty keeps the migration irreversible.

### Client, routing and extension-slot follow-ups

- The TypeScript SDK reports a response that breaks its contract after the server
  answered (an undeclared status, malformed error envelope, wrong media type or
  invalid body, file or event stream) as `ResponseContractError`, a
  `ContractError` subclass carrying the received `status`. Form submissions add
  `outcome` to `failed` results: `not_sent`, `error_response` or `unknown`; a
  response contract failure is `unknown` with one `form_response` issue.
- `operation(name).body()` describes a JSON request body from its root, so a body
  that is a union, array or map can be navigated and bound in forms
  (`OperationJSONBodies` lists the operations that have one).
- Form tasks accept `dependsOn`: descriptors of the fields the callback reads
  (an `.element()` template covers every entry). Such a task is invalidated only
  by an overlapping value write, reset, cancel or disposal; unparsed text and
  other edits keep its run and result. Tasks without it are unchanged.
- The generated `Locale` type is the union of the exported catalog's supported
  locales (`string` without a catalog). Request maps keyed by `i18n.LocaleID` are
  `LocaleMap<V>`, which rejects other locales and binds entries with `.at(locale)`;
  received values keep `string` keys through a `...Received` variant.
- Password-hinted outputs now fail at registration for datatable rows,
  notification inbox and realtime payloads, WebSocket presence members and
  server-to-client events, as they already did for HTTP responses.
- A SPA more specific than a matching asset mount now answers outside that
  mount's route middleware, budget and metadata, as an unmatched request does; an
  equal-prefix SPA still extends the mount inside its middleware.
- `foundry make model` accepts `--translated`, `--attachment`, `--attachments`,
  `--metadata` and `--disk`, checks the model together with the slot declarations
  generation creates for it, then generates them. Attachment policies accept
  nothing until the application lists their media types.
- Generated slot cleanup observers are registered on every configured database
  connection. A model deleted through a connection other than the extension
  store's is cleaned after the deletion commits, skipping an owner that exists
  again; `slots.Runtime.Store` enables this for direct assembly. The observer is
  a `lifecycle.NewDeletionObserver`: only deletions take the observed path for
  it, so creates, updates, `UpdateAll` and `Increment` keep their unhooked paths
  on every connection, while set-based deletions still need `WithoutModelHooks()`.
- Attachments publish inside a caller's transaction in two phases:
  `PrepareFile`/`Prepare` read, check and store the file (locking an existing
  owner) before the transaction begins, and `ReplaceIn`/`AddIn` publish the
  prepared upload using only that transaction, at any isolation level; a model
  created there can own it, a rollback leaves it for another attempt, and
  `Discard` or `ReconcilePending` reclaims an unpublished one. Replaced files are
  cleaned after the commit. `attachments.Collection` has the same methods.
- Slot loading derives each owner's subject key once per batch
  (`extensions.Owner.ActiveSubjects`), about 9% faster at 1000 parents.
- Generation loads export data for `extensions/slots` when a slot type is reached
  only through an alias package.
- `features.extension_cleanup.jobs` makes cleanup after deletions through another
  connection crash-safe: every database connection gets an outbox producer, and
  the deletion enqueues the idempotent `foundry.extensions.cleanup` job
  (`slots.CleanupJob`, `slots.CleanupRequest`) in its own transaction; failures
  surface through failed-job inspection. Build requires the outbox destination,
  and startup refuses a connection that reaches another database.
  `metadata.CleanupIdentity`, `translations.CleanupIdentity` and
  `attachments.CleanupIdentity` clean up by owner name and persisted identity,
  sharing the typed `Cleanup` logic; `slots.Runtime.CleanupQueue` enables the
  job for direct assembly.
- `foundry make model` (with slots), `make endpoint` and `make notification`
  accept `--field-docs` and run their generation with the tool's framework
  build, as `foundry generate` does. A slot model's scaffold check reuses the
  first package load instead of listing packages again.
- `contract.RejectPasswordOutput` is the one password-output refusal that
  responses, event streams, table rows, notification payloads, presence and
  server events share; `testkit/redis.Config` reads the Redis acceptance
  endpoint for application and consumer tests.
- `websocket.Hub.Stop` no longer returns while a closing connection's observation
  is still active: the connection ends its observation before it leaves the
  Hub's connection index, so no completion check can find the Hub drained
  first. This pre-existing race failed an observability test intermittently.

### SPA fallbacks with application.New

- `application.Builder.SPA(id, assetsKey, config)` declares a browser portal's
  client-route fallback on the application router, using the existing
  `http.SPAConfig`; several portals can use distinct prefixes. Build rejects an
  unknown assets key, an invalid configuration and a route ID or prefix that
  repeats another SPA or a declared route before any asset directory opens.
  Route inspection lists each SPA; contract export is unchanged.
- `http.RegisterSPA` adds the same declaration to a router assembled from
  contributions; `Builder.SPA` uses it.
- SPAs now compose with asset mounts by prefix. A SPA more specific than a
  matching mount owns its subtree, so a root `public/` mount no longer answers
  (and 404s) client routes under `/admin`; a SPA with the same prefix answers
  the mount's misses, so a portal at `/` can sit beside a root `public/` mount.
  Declared routes and more specific mounts, such as immutable hashed bundles,
  keep precedence. See [SPA fallbacks with application.New](docs/guides/http-assets.md#spa-fallbacks-with-applicationnew).

### Re-audit of client descriptors, forms and startup diagnostics

- Form submissions report actual outcomes. Edits and reset no longer abort a sent
  request; its `succeeded`/`failed` result is returned with `changed`, and only
  `cancel()`, `dispose()` or the caller's signal abort, returning `canceled` with
  `outcome` `not_sent` or `unknown`. `stale` is no longer produced. Non-`AbortSignal`
  signals are rejected before the busy guard is taken.
- Form tasks release capacity at once when a run is replaced or invalidated before
  its debounce ends, so re-running several tasks from one handler is not refused.
  Abort listeners observe the edit that aborted them. Built-in number/boolean
  parsing is exact: surrounding whitespace, `+` and the text `null` fail.
- The Vue adapter subscribes when its component mounts, so server rendering leaves
  no subscription on a borrowed store.
- Descriptors navigate maps keyed by model IDs through `.at(identity)`; `.at`
  applies the codec's key rules and fixed array lengths; enum choices decode once
  per type; the descriptor document checks the manifest version. TypeScript's
  `PresentationKind` is generated from the new `contract.PresentationKinds()`.
- Password hints stay out of outputs and URLs: route registration rejects JSON and
  event-stream responses reaching one, even without a client export; path, query
  and realtime room parameters reject them. `contract.PasswordTypes` is the shared
  reachability owner.
- `contract.MaxPresentationKeyBytes` is now 128, the message-key limit keys already
  had to meet. Contradictory hints on enum fields and plain scalar transport fields
  fail generation with a source diagnostic; codec contradictions found at
  registration name their type and field. Manifest label/format consistency is
  checked per element for repeated inputs and for a comparison's other field, and
  OpenAPI places a repeated input's hint on its items. `validation.EmailRuleID` and
  `validation.URLRuleID` own the rule IDs presentation checks recognize.
  See the re-audit evidence.
- Form task runs ended by a newer run, an edit, `cancel()` or disposal resolve
  `canceled` whether or not their callback had started; `stale` is no longer a
  task result. `variant()` accepts only the key that tags every union member, so
  an enum-typed property of a plain object no longer type-checks as one.
  Contradictory hints on multipart file and JSON parts name the part. The form
  guide documents a React `StrictMode`-safe owner that creates the controller in
  the effect that disposes it.

### Form controllers and startup diagnostics

- Generated `createForm` owns typed drafts, explicit exact parsing, touched/dirty
  state, existing validation reports, server issue pointers and guarded submission.
  Bounded async tasks prevent stale options/check results replacing current input.
- Optional `--react`/`--vue` exports subscribe to the same core state. Their modules
  are separate; the pure core SDK imports no UI dependencies. See the
  [form guide](docs/guides/client-forms.md).
- Database Modules log startup/ready, transient retries and terminal failures with
  safe pool/attempt/timing/classification metadata. Direct pools can use
  `WithStartupLog`. Retry behavior and timeouts remain unchanged; B08 stays open.

### Typed client descriptors and presentation

- Generated `operation(name)` and `schema(typeID)` expose typed, immutable field
  descriptors, nested/collection/union navigation, exact enum choices and route
  metadata. Calls and validation reuse the existing SDK owners.
- Optional `client` field tags and typed `contract.Presentation` values supply
  semantic hints and shared label/help keys across JSON, URL and multipart
  declarations, manifest and OpenAPI. Contradictory/bounded metadata is validated;
  explicit password hints reject public output graphs and credential examples.
- Manifest format is now 6. Regenerate saved manifests, OpenAPI and TypeScript
  together with the matching runtime/tool. See the
  [descriptor guide](docs/guides/client-descriptors.md).

### Model extension slots

- E01: models declare `translations.Text`, `attachments.One`/`Many` and
  `metadata.Value` fields with an optional `DefineExtensions` policy method.
  Generation emits the policy set, typed slot descriptors, the extension owner,
  `From(slots.Runtime)` binding and a declaration per model, plus a package-level
  `FoundryExtensions()`. `application.Builder.Models` registers owners and slots
  with the existing managers and a hard-delete cleanup observer on the extension
  database; `Services.ModelExtensions()` returns the enabled managers. Slot stored
  names follow the Go field (`foundry:"name=..."` pins one) and the
  `extension_owner=` directive pins the owner. `attachments.Attachment` now embeds
  the owner-free `attachments.File`; its method set is unchanged.
  `translations.Options` gains `Require`, an `i18n.LocaleRequirement`, and
  `contract.JSON` gains `IsZero`.
  See the [slot guide](docs/guides/model-extension-slots.md).
- E02: bound slot descriptors are eager-loading relations. `With`, `Load`,
  `LoadMissing`, pagination, chunked iteration and nested relations fill
  slots with a constant number of statements per parent batch; batches beyond
  a store's row or byte limit are halved and retried. A load joins the caller's
  transaction on the extension store's pool and otherwise reads the store's own
  snapshot. Slots expose pure reads (`Exact`, `Resolve`, `ResolveRequest`,
  `Get`, `Len`, `All`) and attachment descriptors derive public, temporary and
  variant links from loaded files. `query.ExtensionSlot`, `extensions.LoadInParts`
  and `Store.ReadFor` are the new extension boundaries.
- E03: bound descriptors write for a model value. Translated slots offer
  `SaveIn` (merge) and `SyncIn` (exact, enforcing `Require`) plus forget and
  clear; metadata slots offer `SaveIn` and `ForgetIn`; attachment slots publish
  any `attachments.FileSource`, such as `foundryhttp.UploadedFile`, through
  `ReplaceFile`/`AddFile` and `attachments.AddFiles`, and check uploads with
  `Accepts` using write-time detection. `TextSlot.Rule()` (complete input) and
  `MergeRule()` (partial input) validate locale-keyed input through the new
  server-only `validation.Locales` and `validation.MaxBytes` rules (issue codes
  `foundry.supported_locale` and `foundry.max_bytes`).
- E04: `inspection.Sources.Models` adds an `extensions` section describing
  owners and slots (field, kind, stored name, storage and policy bounds) from
  declarations alone. Read-only `translations`, `metadata` and `attachments`
  `undeclared` commands and `InspectUndeclared` functions list stored names no
  registration declares, for example after renaming a slot field. The
  independent `articles` consumer exercises slots over real HTTP, PostgreSQL and
  local storage. `App.Models()` returns the declarations registered with
  `Builder.Models` for inspection.
- E05 re-audit: slot loading charges the relation budget per parent batch and
  enforces `MaxDepth`; `validation.Locales` reports unrepresentable locale keys
  at the map instead of failing execution; translated input rules reject NUL
  text and `SyncIn` shares the rule's blank check; `Accepts` buffers under the
  attachment write admission; projections reject `foundry:"name=..."`;
  generation refuses scalar inference for enum metadata, reports malformed
  `JSONContract` methods and duplicate owner names, and field notices state
  whether a stored name is pinned. See the [blueprint series](https://github.com/weiloon1234/Foundry-Go/blob/54a1ad8f/blueprint/model-extension-slots/README.md)
  and the E05 acceptance evidence.
- Extension batch reads check each owner's identity once instead of re-deriving
  it for every stored row: a row whose stored identity is its owner's canonical
  identity is matched directly, and any other row, such as one recorded before a
  declared table rename, is still validated in full. `extensions.Owner.SubjectKey`
  and `Registry.SubjectKey` return `Subject.Key` without its identity snapshot,
  and `Owner.Active` now returns the active subject keys as `map[string]bool`,
  like `RetainedSubjects`, instead of full subjects. Loading two translated
  fields and one metadata value for 1000 articles fell from about 281 ms and
  180 MB to 166 ms and 86 MB (measurements).

### Stabilization review

- Rotating log files no longer drop a newer retention request while an older one
  is queued. The pending request now keeps the latest time, so an archive that
  expires is removed on the write that expires it rather than up to one prune
  interval later under load.
- Query row cancellation hooks are registered under the row mutex. Cancellation
  during driver return can no longer race cleanup-hook initialization; forgotten
  streams still release their connection and owner automatically.
- Cache `Stats.Loads` counts actual loader invocations, including failed loaders;
  a fill whose storage recheck finds fresh data no longer increments it. This
  fixes timing-dependent overcounting during stale-while-revalidate reads.
- Outbox `PublishOne`, `PublishBatch` and `Run` reject nil and uninitialized
  publishers with `fault.Invalid` instead of dereferencing the receiver first.
- Transaction retry now inspects the complete bounded error graph inside callback
  isolation. Committed, unknown and unconfirmed outcomes veto replay; custom
  error panics, Goexit and cyclic wrapping cannot escape or trigger retries.
  Exponential delays saturate without duration overflow and cancellation stops
  another attempt.
- Policy, permission, hook and guest-policy denial inspection stays inside the
  authentication scope's owned callback. Wrapped typed denials remain supported;
  inspection failures cannot grant access or release scope ownership prematurely.
- Impersonation resume checks the unchanged live actor session and rechecks
  expiry before commit in one transaction. Concurrent resume, revocation and
  rotation cannot recreate a credential from a stale listing. (The second review
  later changed resume to rotate the actor session in place through
  `session.ResumptionBackend.ResumeActor`.) PostgreSQL implements the optional
  `session.ResumptionBackend`; custom adapters must implement it before
  supporting resume. `session.DeadlineBackend` shares checked
  creation deadlines with MFA completion.
- OAuth/OIDC rejects trailing JSON data and enforces the documented minimum RSA
  signing-key strength of 2048 bits.
- The native idempotent-client fixture now receives the manifest version from
  its Go owner instead of retaining a stale version-4 assertion. Publisher
  shutdown has deterministic coverage for driver failures that do not wrap the
  task's cancellation error, while one-shot publication preserves the failure.

Acceptance scope and rollout handoff: stabilization review.

### Second independent review

After the stabilization pass, eight read-only reviewers re-examined all changed
areas and the owning implementers fixed about 110 confirmed defects with
regression tests. The most important corrections: impersonation can no longer
mint unmarked credentials, extend the actor's absolute lifetime or survive the
actor's revocation; invalid polymorphic names can no longer drop the morph type
filter; HMAC webhook presets derive delivery IDs from signed content;
S3-compatible disks require explicit credentials; maximum-size Redis workflows
with callbacks and migrated queues can no longer corrupt a queue; global
compression, ETag and browser-session middleware honor per-route timeouts;
WebSocket membership conflicts and mixed-version relays no longer stop a hub;
maintenance allowlists resolve the trusted-proxy client and bypass cookies use
application keys; cache stores drain background loads at shutdown; and lease
tokens are single-use. Each fix is listed under its area's "Fixed" section below.
Record: second review.
Subsequent package, starter, PostgreSQL, security and fuzz evidence, including an
unresolved Linux queue stress timeout, is in the
acceptance follow-up.

### Framework improvement program

A framework-wide audit against Laravel-style production expectations was
followed by fixes for every confirmed defect, performance work backed by
focused benchmarks and additional parity features. A second independent review
of every area then fixed further defects, which are included in the sections
below. Upgrade notes for persisted formats and rolling deploys are in
[compatibility](docs/compatibility.md). The sections below are grouped by
area; earlier unreleased changes follow them.


### Failure diagnostics, overload and shared runtime

- Server failures are now diagnosable. Every 5xx response is logged once as
  `HTTP request failed` with its route, status, error code and a redacted
  `fault.Diagnostic`: Go type names, framework fault codes and messages,
  framework attributes such as SQLSTATE, database code and constraint, and the
  source frames of contained panics. Error text, payloads, credentials and panic
  values are never formatted. `observability.ErrorReport.Diagnostic` carries the
  same summary to reporters, and `Span.EndWithDiagnostic` lets kernels attach it.
- Contained panics keep up to 32 source frames (`(*fault.Error).Frames()`), never
  the recovered value.
- The new `fault.Overloaded` classifies temporarily exhausted capacity. HTTP maps
  it to `503 unavailable` with `Retry-After: 1` instead of an internal error.
  Unclassified deadlines and cancellations (the server's own request budget) now
  map to `503 unavailable` instead of `408 request_timeout`.
- Bounded operation scopes and credential gates now queue bursts in FIFO order
  for a short bounded wait before reporting `fault.Overloaded`, instead of
  rejecting immediately with `fault.Conflict`. Nested admission into the same
  scope never waits. A credential callback that completed is reported as
  successful even when its deadline expires afterwards.
- Redis Lua scripts run with `EVALSHA` and upload their source only after a
  `NOSCRIPT` reply, which proves the script did not run. This removes the full
  script body from every cache, lease, rate-limit, job and WebSocket command.
- Credential-bearing responses (token, MFA enrollment/recovery and browser-session
  cookies) are never published after the request context ended, even when the
  issuing handler completed; the client obtains a fresh credential. Ordinary
  successful responses are still delivered after a late deadline.

### HTTP core pipeline and contracts

#### Fixed

- Global `Compression`, `ETags` and `BrowserSessions` no longer cut routes that
  declare a longer `WithTimeout` at the kernel `RequestTimeout`: they observe the
  matched route's effective context while it runs, and after a typed handler
  succeeded only client disconnect or forced shutdown. Event streams, progressive
  streams, long downloads and session logins on such routes now complete, and a
  success or error response completed after its deadline is delivered through
  these wrappers.
- `BrowserSessions` no longer turns every response completed after its deadline
  into a 503: only a publication that carries a staged session cookie (login,
  rotation or logout) is withheld once the request context ended.
- Download and stream sources opened after an expired deadline detach only from
  that deadline; client disconnect and forced shutdown still end them, and a
  client that already left prevents the source from opening. Previously such a
  transfer ignored all cancellation and could hold server shutdown.
- A typed event stream whose handler completed after its deadline now returns a
  reported 503 instead of an empty 200. `ServeEvents` defers its sink shutdown and
  producer wait, so a writer that exits abnormally (for example `runtime.Goexit`
  in an event codec) never releases the request while the producer runs.
- Admission rejections (capacity exhaustion, a closing server, draining and
  maintenance 503s) are no longer described and logged at ERROR per request;
  they remain counted as rejected outcomes. Real server failures are still
  reported with redacted diagnostics.
- The `LocaleWith` query selector (for example `?lang=ms`) no longer makes typed
  endpoints reject the request as an undeclared parameter, and no longer
  invalidates a signed link it is appended to. An endpoint that declares the same
  parameter still receives it.
- `Forwarded` parsing splits elements at every comma, so a client's unterminated
  quote can no longer swallow the hop a trusted proxy appended to the same line
  and attribute the client to the proxy's address (lockout and rate-limit bucket
  poisoning).
- `SignedURLInfo` now exports each signed route's link policy (`relative`,
  `permanent`, `ignored_parameters`) to route inspection, the manifest and
  OpenAPI, and the TypeScript client accepts relative, permanent and decorated
  signed links according to it.

- Every typed-endpoint 5xx, including codec, multipart, validation-infrastructure
  and response-encoding failures, reaches `WriteError`'s redacted server-failure
  report. A response write that fails after commit records its diagnostic on the
  request observation before aborting.
- The router matches each request once. Native canonical redirects still pass
  through unchanged, including headers set by earlier middleware.

#### Changed

- The client contract manifest is now version 5 (alternative statuses, redirect
  responses, raw request bodies and event stream responses). Regenerate saved
  manifests, OpenAPI and TypeScript clients together; older readers reject the
  new version. Generated
  `HTTPRequest` values now carry `redirect` ("follow" or "manual") and, for a
  streamed raw body, `duplex: "half"`; custom transports must forward both to
  `fetch`.
- Typed endpoints now authorize before they validate, in Laravel FormRequest
  order: decode, prohibited-input check, preparation, request authorization,
  binding (model binding and its resource policy), validation, then the handler. A denied caller no longer
  reaches database-backed rules such as `Unique` or `Exists`. Actor authorization
  from `RequireAuthentication(...).WithAuthorization` and
  `OptionalAuthentication(...).WithAuthorization` runs at the same stage, after
  any endpoint-level authorization, for new and idempotent requests alike.
  Authorization receives prepared, structurally decoded input that validation
  has not yet checked.
- A typed handler's outcome is authoritative. A successful result is prepared and
  written even if the request deadline expired after the handler returned, and a
  returned error (including a declared application error) is published as
  returned instead of being replaced by a timeout. Credential-bearing responses
  (browser-session cookies, token and MFA responses) remain the exception: they
  are never published after the request context ended.
- Timeouts are phase-aware. A deadline while the request body, query or
  multipart form is still being read or decoded returns 408 `request_timeout`;
  a deadline after decoding (preparation, authorization, validation, an
  unclassified handler error, opening a file source or an asset lookup) is the
  server's budget and returns 503 `unavailable`.
- `MaxConcurrentRequests` exhaustion no longer fails a burst immediately: the
  kernel queues the request in arrival order for at most
  min(`RequestTimeout`, 5s) and then returns 503 with `Retry-After: 1`. Shutdown
  ends waits at once.
- Default typed JSON response limits are now 32 MiB and 1,048,576 wire nodes
  (`DefaultResponseBytes`, `DefaultResponseNodes`), so ordinary large list pages
  no longer fail with 500. Request-body defaults are unchanged. An oversized
  response is still a 500, and its redacted diagnostic now names
  `EndpointLimits.Response` and the exceeded byte, depth or node bound.
- Optional and repeated multipart file fields treat a browser's blank file input
  (a part with `filename=""` and no bytes) as absent. Required fields still
  receive it as an empty upload; named zero-byte files remain uploads.
- Path and query codecs, URL generation, request-body reads, direct
  `contract.JSON.Encode`/`value.EncodeJSON` calls and error classification now run
  on the calling goroutine through `callback.Invoke` instead of a goroutine per
  call. Panics remain contained as internal faults with frames; `runtime.Goexit`
  in such a callback now ends the calling goroutine like any Go call (the kernel
  still releases the request). Application handlers, response preparation,
  preparation/authorization hooks, file sources and asset lookups keep the
  isolated boundary that also converts Goexit.
- Model binding resolves the bound model at the endpoint's new binding stage,
  after request authorization and before validation (Laravel route-binding
  order): a missing model is 404 and a `WithAuthorization` resource denial 403
  before body validation reports 422, and the handler receives the model from the
  single lookup. Custom transports without `HandleBound` keep resolving after
  validation; idempotent model-bound endpoints still resolve in their preparation.

#### Added

- `Endpoint.HandleBound(Binding)` (and `HandleBound(AuthenticatedBinding)` on
  authenticated, optional and signed endpoints) exposes a typed binding stage
  between request authorization and validation. The binding resolves request
  state and returns the handler that completes the request, so state such as a
  route model is resolved once.
- `Route.WithTimeout`/`Endpoint.WithTimeout` replace the kernel `RequestTimeout`
  for one route, and `WithBodyLimit` replaces `MaxBodyBytes` for one route, for
  example a large upload, without raising the server-wide default. Both apply
  after route matching, are bounded by `MaxRouteTimeout` (24 hours) and
  `MaxRouteBodyBytes`, and are inspectable through `RouteInfo.Timeout` and
  `RouteInfo.MaxBodyBytes` (server policy, not exported to client manifests). A
  longer route timeout keeps request values, client-disconnect and
  forced-shutdown cancellation, and extends the native connection read/write
  deadlines for that request.
- Within a scope, an empty route pattern (`StaticPath("")`) now names the scope
  root itself (`/api`) instead of forcing a trailing slash.
- Files that report no modification time, such as `embed.FS` assets, receive a
  strong SHA-256 content `ETag` computed once per file, so an embedded SPA shell
  can answer `If-None-Match` with 304.
- `Endpoint.WithHeaders` derives response metadata from a handler's successful
  result: `Location`, `Content-Location`, `Content-Language`, `Cache-Control`,
  `Expires`, `Last-Modified`, `Link`, `Vary` (added to framework values) and
  application `X-*` headers other than proxy, framework and security headers.
  `RouteLocation` and `EndpointLocation` build a `Location` from typed URL
  generation. Invalid or disallowed headers are internal failures; idempotent
  endpoints keep using `IdempotentEndpoint.WithHeaders`.
- The original router fallback API (superseded by `Router.WithFallbacks`) runs a handler, such as a custom HTML 404
  page, for GET and HEAD requests that match no route and no SPA fallback, like
  Laravel's `Route::fallback`. Declared routes, 405 responses and other methods
  are unchanged; route inspection lists it with `RouteInfo.Fallback`.
- Declared application errors can be localized: `ErrorDeclaration.MessageDefinition()`
  returns the parameter-free `http.error.<code>` catalog signature, and
  locale-enabled applications render its translation, falling back to the
  declared message. Codes, statuses and exported metadata are unchanged.
- `ServeEvents` publishes typed server-sent events (`text/event-stream`) from a
  raw route: each event's data is checked by its `contract.JSON[T]`, events are
  flushed individually, idle streams send heartbeat comments, `EventSink.Send`
  waits on a bounded queue, and the producer is cancellation-aware and owned
  until it returns (panics and Goexit contained).
- `Stream.Progressive()` flushes each accepted chunk of a typed stream response
  to the client for incremental output, keeping its length and byte checks.

- Typed responses can declare several success statuses:
  `JSONResponses(descriptor, 200, 201)` returns a `Response[Statused[R]]`, and
  the handler selects one through `Statused[R]{Status, Value}` (zero selects the
  primary). An undeclared status is an internal failure. `EndpointInfo.Statuses`,
  the manifest, OpenAPI and the TypeScript client expose every status; the
  client returns a typed `StatusResult<200 | 201, T>` with `status` and `body`.
- `RedirectResponse(status)` declares a bodiless 301/302/303/307/308 response.
  Handlers return a `Redirect` built by `RedirectToRoute`, `RedirectToEndpoint`
  or `RedirectTo`, which accept only relative URLs on the same origin, so request
  input cannot create an open redirect. The manifest and OpenAPI describe the
  `Location` header; the TypeScript client sends `redirect: "manual"` and returns
  `RedirectResult` (`status`, `location`) instead of following it.
- `RawRequestBody(media...)` declares a streaming request body of declared media
  types. Handlers read a `RawBody` (`io.Reader` with `MediaType` and `Length`),
  bounded by the new `EndpointLimits.Raw.Bytes` (default 2 MiB) and the route
  body limit; undeclared media is 415 and read errors map to 413/408/400.
  OpenAPI publishes binary content, and the TypeScript client sends a `Blob`,
  `ArrayBuffer`, typed array or `ReadableStream`, bounded while it streams.

- `EventStreamResponse(descriptor)` makes server-sent events a typed endpoint
  response: handlers return `EventsFrom(producer)`, each event's data is bounded
  by `EndpointLimits.Response`, and `LastEventID(ctx)` supports resuming. The
  manifest and OpenAPI describe `text/event-stream` with the data type; the
  TypeScript client returns an `EventStreamResult<T>` async iterable of decoded
  `{ id?, name, data, retry? }` events.

#### Performance

- Typed JSON endpoints (100-item list response and a JSON body request,
  `BenchmarkTypedJSONEndpoint`, Apple M4 Max, `-benchtime=2000x -count=3`):
  router ~314 µs, 211 KB, 5,826 allocs per request before; ~207 µs, 114 KB,
  2,733 allocs after. Through the kernel: ~322 µs, 215 KB, 5,854 allocs before;
  ~189 µs, 116 KB, 2,752 allocs after.
- `BenchmarkRequestLifecycle`: 6.5 µs, 10.6 KB, 77 allocs before; 4.6 µs, 8.5 KB,
  45 allocs after (with preparation and authorization: 7.6 µs/95 allocs before;
  5.5 µs/63 allocs after).
- The JSON wire parser uses `encoding/json/jsontext`: decoding a 100-item document
  fell from 108 µs and 1,936 allocs to 34 µs and 1,222 allocs. Encoded responses
  are bounded by an allocation-free `jsonwire.Measure` scan (8.8 µs, 0 allocs)
  instead of a second full parse, so a response is parsed once for its schema
  check. Request bodies are read into a buffer pre-sized from `Content-Length`
  (bounded to 32 KiB before bytes arrive).
- Kernel admission and drain tracking use atomic counters; the logger,
  observation and deadline budget share one request context value; the matched
  route's metadata is built once at registration. URL generation reuses the path
  grammar parsed once by `DefinePath`.
- `LocalDownload` files and directory assets reach the native writer's
  `io.ReaderFrom` (`sendfile` on plain TCP) through the kernel's observed writer,
  with the transferred length still verified. Successful asset lookups are cached
  for one second (at most 4,096 entries; misses are never cached).

### HTTP edge, middleware and web security

#### Fixed

- Request headers that belong to the browser or the network no longer reject a
  whole request with 400:
  - Cookie reads scan the `Cookie` header pair by pair. Cookies owned by other
    scripts or applications (JSON or quoted values, non-ASCII bytes, nameless
    pairs, trailing separators) are ignored; only the requested cookie's own
    value must be valid. Repeated occurrences of the requested name read as
    absent instead of 400, because the server cannot tell which path or domain
    set each copy; prefer `__Host-` names for credentials. Input bounds are now
    64 KiB, 256 fields and 2,048 pairs.
  - `TrustedProxy` validates `X-Forwarded-For`/`Forwarded` entries only as its
    right-to-left trust walk consumes them. `ip:port`, bracketed IPv6 with port
    and bare IPv6 spellings are accepted; an `unknown`, obfuscated or malformed
    hop, or an empty field, stops the walk at the last trusted hop. Entries
    beyond the trust boundary are never inspected, so spoof resistance is kept.
  - CORS treats a malformed, repeated, opaque (`null`) or non-HTTP(S) `Origin`
    as not allowed: ordinary requests reach the handler without sharing headers
    and preflights from such origins are 403.
  - A User-Agent with control characters, invalid UTF-8 or more than 4,096
    bytes is sanitized by the new `attribution.SanitizeUserAgent` (U+FFFD
    replacement, controls removed, truncation on a rune boundary) instead of
    failing every route, including health checks.
  - A malformed, duplicated or oversized `Accept-Encoding` field is ignored and
    the response is sent uncompressed.
- Automatic ETags no longer silently disappear beyond four concurrent GETs.
  Bodies written once with their declared length (typed JSON) are hashed in
  place without a capture copy or shared slot; captures up to 32 KiB need no
  slot either. `DefaultETagConfig` allows 64 concurrent large captures, and
  another waits up to the new `ETagConfig.AdmissionWait` (default 100 ms, at
  most 5 s) before passing through without a validator.
- CSRF adds `Vary: Sec-Fetch-Site, Origin` only to unsafe requests it actually
  checked, so cacheable GET responses no longer vary on them, and it no longer
  clones every request header per unsafe request.
- Pagination endpoints with `Config.Links=PublicLinks` now fail `ApplyMiddleware`
  when no `PublicURLs` covers them, instead of failing each request with a 500.
- Model-binding resolvers validate their declaration once at registration;
  request lookups and nested `Then` parents no longer revalidate every ancestor
  per request.

#### Changed

- `RateLimitByIP` keys IPv6 clients by /64 network (IPv4 stays per address), so
  one subscriber cannot bypass a limit by rotating addresses inside its prefix.
  Every 429 from `RateLimit`/`RateLimitByIP` carries `Retry-After` of at least
  one second alongside the `X-RateLimit-*` headers.
- `ApplyMiddleware` rejects actionable ordering hazards at assembly: rate
  limits, CSRF, `PublicURLs`, browser sessions and credential-request checks
  declared before `TrustedProxy` (or a route that installs `TrustedProxy` under
  such a global policy), and routers whose signed routes, `PublicLinks` pages or
  `RequirePublicURLs()` routes are not covered by `PublicURLs`.
- Numbered pagination bounds offset depth: `pagination.Config.MaximumPage`
  (default `DefaultMaximumPage`, 10,000) rejects deeper pages with 422 at
  `/query/page`, and navigation never links beyond it.
- Compression now waits briefly for an encoder slot when a client refuses
  identity, then returns 503 with `Retry-After`, instead of failing immediately.
- Built-in cookie codecs, the system signing clock and framework cookie
  encoding run on the calling goroutine (`callback.Invoke`); custom, text and
  enum codecs and application lookups keep the isolated boundary.

#### Added

- `Cookie.Encrypted(NewCookieEncrypter(keyring, clock))` returns an
  `EncryptedCookie[V]` sealed with the application's encryption keyring
  (AES-256-GCM, `foundry.cookie.v1` purpose), bound to the cookie's name and
  scope, with its expiry inside the ciphertext and key rotation through retained
  keys. Invalid values share `ErrInvalidEncryptedCookie` and read as BadRequest.
- `CORSConfig.OriginPatterns` allowlists exact custom-scheme origins
  (`capacitor://localhost`, `tauri://localhost`, `chrome-extension://<id>`) and
  validated subdomain wildcards (`https://*.example.com`; no bare `*`), and
  `CORSConfig.Paths` selects a complete policy per path prefix.
- `PublicURLConfig.ExemptPaths` serves exact probe paths (for example
  Kubernetes probes with `Host: <pod-ip>`) without host admission, and
  `PublicURLConfig.AllowedPatterns` admits tenant subdomains such as
  `https://*.example.com`; signed URLs verify on the admitted tenant origin.
  `RequirePublicURLs()` marks custom routes that generate public URLs.
- `RateLimitByIPWith(limiter, IPRateLimitOptions{...})` configures the IPv4 and
  IPv6 key prefixes, and `RateLimitExceeded(decision)` lets a handler that calls
  a limiter itself return a 429 with the same retry and quota headers.
- Signed routes and endpoints support `WithPermanentLinks()` with
  `PermanentURL` (explicit opt-in, no expiry), origin-relative `RelativeURL`
  links, and `WithIgnoredParameters(...)` for unauthenticated parameters such as
  mail-client analytics, which are removed before verification. Existing
  absolute expiring links remain valid.
- `LocaleWith(catalog, LocaleNegotiation{QueryParameter, Cookie, Preferred})`
  resolves the request locale from an explicit query parameter, a cookie and an
  application preference (such as an authenticated user's stored locale) before
  the context locale and `Accept-Language`, each validated against the catalog.
- `CacheControl(CachePolicy{...})` declares typed `Cache-Control` (private or
  public, `max-age`, `s-maxage`, `stale-while-revalidate`, `stale-if-error`,
  `no-cache`, `must-revalidate`, `immutable`, `no-store`) and optional
  `Expires` for GET/HEAD, composes with ETags, never overrides an outer
  `no-store` and downgrades public policies for requests with `Authorization`.
- `SecurityHeadersConfig` gains typed `CrossOriginOpener`, `CrossOriginEmbedder`,
  `CrossOriginResource` and `Permissions` (a structured `Permissions-Policy`).
- Model-binding `Resolver.WithMissing` customizes the error for an absent model.
- Pagination `Config.EdgeLinks` adds `first` and (numbered) `last` links and
  `Config.PageWindow` adds a bounded `window` of numbered page links; both are
  opt-in and absent from the wire when disabled.

#### Performance

- Compression reuses gzip and Brotli encoder state through per-middleware pools
  (`BenchmarkCompressionEncoderReuse`, 16 KiB JSON-like body, Apple M4 Max,
  `-count=3`): gzip fastest ~60 µs, 814 KB, 14 allocs per response before;
  ~6.7 µs, 36 B, 1 alloc after. Brotli level 4 ~60 µs, 793 KB, 12 allocs before;
  ~9.8 µs, 38 B, 1 alloc after.

### Authentication, authorization and encryption

#### Fixed

- Configured browser and token guards now share one application-owned
  authorization registry (`application.AuthorizationKey`). Previously each guard
  built a private registry containing only itself, so `WithPermissions` failed at
  router assembly, `Policy.Authorize` returned `Missing` (HTTP 500), and
  `auth.RegisterAuthorization` contributions were ignored. Contribute policies,
  permissions and hooks with `application.Authorization(id,
  application.Authorize(declaration)...)`; `Registry.With` derives the guard's
  registry without modifying the shared one and shares its callback capacity.
- Password lockout can no longer be used to lock a victim out indefinitely.
  `PasswordLogin.WithLockout` requires a client-aware `lockout.DefineLogin`
  declaration (single-key `lockout.Define` throttles are rejected with
  `fault.Invalid`). `lockout.DefaultLimits()` counts failures per account and
  trusted client IP (5 / 15 min) with an account ceiling (50 / 15 min); IPv6
  clients group per /64. An optional per-address ceiling
  (`Limits.Address`, for example `value.Set(lockout.DefaultAddressPolicy())`) is
  off by default because it locks every user behind a shared address. Success
  never clears the address ceiling. Redis and memory backends keep their per-key
  semantics.
- Pending-MFA sessions and challenge tokens no longer consume a subject's
  active-credential cap; they have their own `MaxPendingPerSubject` (default 8)
  and replace the oldest pending credential. Reaching the cap under the new
  `auth.RejectNew` policy returns the typed `auth.CredentialLimit` (HTTP 409
  `conflict`) instead of `fault.Conflict` (HTTP 500). Expired credentials never count.
- Losing the rehash compare-and-swap after a correct password (for example to a
  parallel login) no longer rejects the login: the model is reloaded once and the
  password verified against the winning hash. A password changed mid-attempt is
  rejected without counting as a lockout failure.
- Removing a scope from a token binding's ceiling no longer breaks `List` or makes
  `Refresh` commit and then return `Unauthenticated`. The current ceiling is
  intersected with stored grants (`AccessScopes.Intersect`); stored grants are
  never widened.
- A refreshed token family keeps the previous access token valid until its own
  expiry or `token.Config.AccessGrace` (default 30 s, zero disables) after the
  refresh, so parallel in-flight requests no longer fail with 401. A refresh whose
  commit completed is returned even when the deadline passes right afterwards.
- `http.NewAuthentication` rejects cookie credential sources without origin/CSRF
  protection. Use `http.NewCookieAuthentication` (or the browser-session adapter),
  or opt out explicitly with `CookieCredential(...).WithoutOriginProtection()`.
- An account with an enrolled second factor can no longer bypass MFA when
  `PasswordModel.RequiresMFA` forgets the factor state. Link the factors with
  `login.WithSecondFactor(factors)`; `mfa.Factors` implements `auth.EnrolledFactors`.
- A committed password reset can clear the account's login lockout with
  `passwordreset.WithLockout(reset, throttle, loginKey)` (best effort; it never
  undoes the reset).
- Email verification works when the login provider only admits verified accounts:
  `emailverification.Model`, `passwordreset.Model` and `challenge.Model` accept an
  optional `Eligible` callback that replaces provider eligibility for that flow.
- Recovery link requests no longer reveal account existence through latency.
  After the synchronous recipient-quota admission, lookup, issuance and delivery
  run in a bounded dispatch owned by `challenge.Requests`; the request returns
  immediately. Register `requests.Close(ctx)` for shutdown; `Wait(ctx)` observes
  completion. Dispatch capacity exhaustion reports `fault.Overloaded` before lookup.
- Auth registry, credential store, lockout and hashing capacity queue for a bounded
  wait and then report `fault.Overloaded` (HTTP 503) instead of failing immediately
  with `fault.Conflict` (HTTP 500).
- Token pruning removed only 16 families per call with per-family lookups.
  `token.MaxPruneFamilies` is now 1024 and session/token pruning run as one
  index-backed, set-based statement that skips rows locked by concurrent work and
  rechecks expiry on each deleted row.

- An impersonation session can no longer mint credentials for its subject:
  `Sessions.CurrentProof` and `auth.CurrentProof` refuse it (new
  `auth.AttachImpersonatedCredential` marks such credentials), and
  `Sessions.RevokeOthers` refuses it, with `auth.ImpersonationForbidden`.
- `Impersonation.Resume` rotates the actor's original session in place instead
  of issuing a new one, so its creation time, absolute expiry and remember policy
  are kept and repeated impersonation cannot extend it
  (`session.ResumptionBackend.ResumeActor` replaces `ConsumeActorIn`).
- Revoking or expiring the actor's session now ends the impersonations it
  started: session lookup and listing require the recorded actor session to still
  exist and be live, so logout, `RevokeAll` and password resets (`RevokeAllIn`)
  end them. Actors and targets must share one session store.
- `After` authorization hooks now also run after a `Before` hook allowed, so a
  global veto (read-only mode, suspension) applies to super-administrators.
- Session capacity validation accounts for three classes (full, pending MFA,
  impersonation): `MaxPerSubject + 2*MaxPendingPerSubject <= MaxSessions`. A
  committed or joined revocation no longer fails because of its count, which
  could roll back a password reset (`RevokeAllIn`) or report an error after a
  standalone `RevokeAll`/`RevokeOthers` committed.
- `Lifetime.TouchInterval` is capped at half the idle lifetime, so sessions with
  an idle window of one minute or less no longer log out active users.
- `Tokens.Revoke`/`Logout` with the previous generation's access token (still
  valid during `AccessGrace`) now revokes the family instead of doing nothing.
- Events emitted from an impersonation session (such as `EventLogout`) now carry
  `Event.Impersonator`.
- Password confirmation can be throttled per subject with
  `PasswordLogin.WithConfirmationLockout` (`auth.ConfirmationKeys()`), so a stolen
  session cannot brute-force the password through `Confirm`.
- Session and token column checks added in this release are created `NOT VALID`
  and validated by separate migrations (`000004_validate_session_state`,
  `000003_validate_token_state`), so no table scan runs under an exclusive lock.
- Nested policy or guard evaluation inside another callback of the same auth
  scope reuses the parent's callback slot instead of queueing behind it (a stall
  of up to five seconds on a saturated registry).
- The password-hashing guide documents that imported bcrypt hashes make login
  timing distinguishable until they are rehashed.

#### Changed

- `password.DefaultConfig().MaxConcurrent` is 4 (was 2). Each Argon2 check
  allocates its hash's memory cost: about 256 MiB with the defaults, 512 MiB worst
  case with legacy hashes at the verification ceiling.
- Session issuance defaults to `auth.EvictOldest`: at the cap, a new login revokes
  the subject's oldest session. Tokens default to `auth.RejectNew`. Set
  `session.Config.Limit` / `token.Config.Limit` to choose.
- Token refresh keeps only the current and previous generation rows; older refresh
  digests move to a compact consumed set that still detects reuse and revokes the
  family. Migration `000002_token_device_refresh_history` adds it with nullable
  device columns; existing rows stay valid.
- Removing a scope from a token binding's ceiling withdraws it from existing tokens
  instead of making them fail verification.

#### Added

- `sessions`/`tokens` `.Current(ctx)`, `.RevokeCurrent(ctx)`, `.RevokeOthers(ctx)`
  ("log out other devices") and `.CurrentProof(ctx)`, which keeps the request's
  scope grants when minting a token. Adapters use `auth.CredentialSlot`,
  `auth.AttachCredential`, `auth.CurrentCredential` and `auth.CurrentProof`.
- Authorization hooks: `auth.DefineBefore` (first `Allow`/`Deny` decides, for
  example a super-administrator) and `auth.DefineAfter` (veto only). Policies can
  return `auth.NewDenial(code, message)`; `Inspect` returns an `auth.Decision`, and
  `Authorize` returns the `*auth.Denial`, which remains `auth.Forbidden`.
  `auth.DefineGuestPolicy` evaluates anonymous requests with an omitted model.
- Authentication lifecycle events through `auth.Observer`: `EventLogin`,
  `EventLogout`, `EventOtherDevicesLoggedOut`, `EventFailed`, `EventLockout`,
  `EventPasswordReset` and `EventVerified`, via `WithObserver` on sessions, tokens,
  `PasswordLogin`, `passwordreset.Reset` and `emailverification.Verification`.
- Password confirmation: `PasswordLogin.Confirm(ctx, model, password)`,
  `sessions.ConfirmCurrent(ctx)`, `sessions.RequireConfirmed(ctx, within)`
  (returns `auth.ConfirmationRequired`, HTTP 403) and the route middleware
  `browser.RequirePasswordConfirmation(within)`.
- A post-authentication middleware stage: `WithActorMiddleware` on
  `RequireAuthentication`, `OptionalAuthentication` and their native route forms
  runs after the guard, scopes and permissions and reads the concrete actor from
  the scope cache. `http.RateLimitByActor(limiter, guard)` keys quotas by the
  authenticated model (`http.ActorKeys()`), falling back to the client IP for
  anonymous requests and failing when installed before authentication.
- Imported bcrypt (`$2a$`/`$2b$`/`$2y$`, bounded by `password.Config.MaxBcryptCost`)
  and Argon2i hashes verify and are rehashed to Argon2id on the next login.
- Device metadata (trusted client IP and user agent, 512 bytes) on sessions and
  token families: `Info().Device()`. Session migration
  `000002_session_device_confirmation` adds nullable device and confirmation columns.
- `token.Config.Prefix` prepends a scanner-friendly prefix (for example `acme_pat_`)
  to new token secrets; only the random part is hashed, so existing tokens keep working.
- `sessions.PruneExpired(ctx, batch, maxBatches)` and `tokens.PruneExpired(...)`
  prune in bounded batches until a short batch and report the removed count, for
  use from a scheduled handler or the configured housekeeping schedule. The auth
  packages do not depend on the scheduler.
- `sessions.Logout`/`tokens.Logout` revoke a presented credential and report
  `EventLogout`.

- Application encryption keys: `Encryption.KeyID`, `Encryption.Key` and
  `Encryption.Previous` (retired keys by ID) are generated sensitive settings that
  load from secret files (`NAME_FILE`) or environment. `application.New` parses
  them before acquiring resources and provides one `encryption.Keyring` through
  `Services.Encryption()`; `Services.CookieEncrypter()` uses it for encrypted
  cookies.
- `Features.Auth.MFA` constructs the MFA store from the configured database and
  the application key ring (`Services.MFA()`); it requires encryption keys.
- Password-free MFA key rotation: `(*mfa.Store).ReencryptStale(ctx, cursor, limit)`
  re-encrypts stored factors under the active key in bounded batches through the
  new `mfa.RotationBackend` contract (implemented by the PostgreSQL adapter),
  with conditional replacement so it is safe alongside logins.
  `application.MFACommand()` provides `mfa reencrypt`. `encryption.EnvelopePrefix`
  identifies envelopes of a key.

- Session impersonation: `session.NewImpersonation(actors, targets, maximum)`
  with `Start` (bounded, never remembered, marked with the actor's identity, guard
  and session; counted apart from the target's own sessions; ended with the
  actor's own session), `Actor`, `Resume` (returns to the actor's session under a
  fresh secret, keeping its lifetime) and `Stop`. Impersonated sessions are refused by
  `Sessions.RequireNotImpersonating` and `ConfirmCurrent`
  (`auth.ImpersonationForbidden`, HTTP 403). `EventImpersonationStarted` and
  `EventImpersonationStopped` carry `Event.Impersonator`. Browser guards add
  `Impersonate`, `StopImpersonating` and the `RefuseImpersonation()` route
  middleware. Migration `000003_session_impersonation` adds nullable columns.

- Social login: `auth/oauth` implements the OAuth 2.0 authorization-code flow
  with PKCE (S256), state and nonce, exact redirect URIs and token exchange
  through a destination-restricted `httpclient.Client`. OpenID Connect ID tokens
  are verified with the standard library (RS256/ES256 against a cached JWKS that
  follows key rotation; iss, aud/azp, exp, iat, nonce and sub checks). `Google`
  (OpenID Connect) and `GitHub` (user API, verified primary email) presets return
  a typed `Profile`. `oauth.Flow` keeps the pending request in an encrypted,
  short-lived cookie; `Client.Begin`/`Complete` support server-side storage.

#### Performance

- Cookie-session request authentication is one schema-qualified joined read with
  no transaction, row lock or `SET LOCAL search_path` (previously about 7-8 round
  trips and a `FOR UPDATE` on the per-user subject row that serialized parallel
  requests). Sliding activity is written at most once per max(1 min, idle/20) with
  a conditional update. Session listing no longer locks the subject.
- Bearer-token verification is one joined read without a transaction; listing,
  revoke-all, capacity enforcement and pruning are set-based instead of per-family
  queries.

### Database runtime and typed queries

#### Fixed

- A `Rows` stream the caller forgets to close no longer keeps its pool
  connection, transaction or session scope until shutdown: the end of the query's
  context now closes it, returning the connection and releasing the resource owner.
- A client disconnect while a transaction commits no longer turns the commit into
  `CommitUnknown`. After the callback succeeds, `COMMIT` (and rollback) run
  detached from caller cancellation and bounded by the new
  `PoolConfig.CommitTimeout` (default 30s).
- Transaction, savepoint and session callbacks that fail with an application error
  now return that error unchanged after a confirmed rollback, instead of a
  `database transaction: query_failed` wrapper. Failures containing a database
  error are still `*database.Error` values with the outcome; an unconfirmed
  rollback joins the application error with a `NoCommit` database error.
- `migrate up` failures now name the migration and the next safe action (not
  committed and retryable, lock wait exceeded, unknown outcome requiring
  `migrate status`), and checksum drift and reconciliation messages keep their own
  text instead of `database session: query_failed`.
- `RequireFirst`, locked-query `RequireFirst`, model-write `RETURNING` cardinality,
  relation cardinality and per-model identity failures now return
  `*database.Error` values (`NotFound`, `TooManyRows`) through `database.NewError`,
  so `errors.As` works like it does for `ScanOne`.
- Readiness probes no longer queue behind application work: each endpoint is
  pinged through one dedicated probe connection outside `MaxOpen`, so a saturated
  pool cannot make every replica unready at once.
- Typed queries now prove observer absence through a module-sealed owner
  capability implemented by `DB`, `PrimaryExecutor`, `Session` and `Tx`, so a
  pinned `db.Primary()` executor takes the same write and read paths as its pool
  instead of the slower wrapper fallback, without taking the pool lock per call.
- `Each`, `Chunk`, `EachChunked` and the batches `Each` uses for eager loading,
  retrieval hooks/observers and unknown executors no longer advance by
  `LIMIT`/`OFFSET`: after the first batch they continue after the last delivered
  row's ordered values and primary key, so rows deleted or inserted behind the
  traversal cannot shift later batches. Only unkeyable orders (computed
  expressions, explicit NULL placement, fields without generated getters) and
  complete-record results with joins, grouping or `DISTINCT` still use offsets.
- Keyset and cursor predicates no longer add `OR col IS NULL` alternatives for
  columns declared NOT NULL, and use a single row comparison
  `(a, id) > ($1, $2)` when every key is NOT NULL and shares one direction.
- Counts of paginated projections, sets and value queries omit the outer
  `ORDER BY` unless `DISTINCT ON` or a `Limit`/`Offset` window depends on it.
- PostgreSQL errors now classify `57014` as `QueryCanceled` (previously
  `Canceled`, which remains caller-context cancellation), `55P03` as
  `LockNotAvailable`, `23P01` `ExclusionViolation`, `23001` `RestrictViolation`,
  `25006` `ReadOnlyTransaction`, `25P03` `IdleInTransactionTimeout`, `55006`
  `ObjectInUse`, class 22 data errors (`StringDataRightTruncation`,
  `InvalidTextRepresentation`, `NumericValueOutOfRange`, `InvalidDatetimeFormat`,
  `DatetimeFieldOverflow`, `DivisionByZero`, otherwise `DataException`) and class
  53 as `InsufficientResources`.
- Per-model batch writes (`CreateEach`, `UpdateEach`, `DeleteEach`,
  `RestoreEach`, `ForceDeleteEach`, relation detachment), lookup writes, pivot
  attachment and factory `CreateMany` no longer open a savepoint per row. Rows run
  directly in the operation's one transaction (or the caller's single savepoint),
  avoiding PostgreSQL subtransaction-cache overflow beyond 64 rows.
- A PostgreSQL schema-scoped connection now lists `pg_temp` explicitly after the
  application schema, so session temporary tables cannot shadow application tables.
- A pool acquisition that times out while the caller's context is still live now
  also matches `fault.Overloaded` (keeping code `DeadlineExceeded`), so HTTP
  answers a saturated pool with a retryable 503 and `Retry-After: 1`.

- An invalid polymorphic `MorphName` (for example `App\Models\Post` or
  `blog-post`) no longer validates once a generated relation set binds the
  relationship: `MorphMany`, `MorphOne`, `MorphTo`, `MorphToMany` and
  `MorphedByMany` keep the declaration error through `Bind`, so every query, load
  and pivot write through them fails with `fault.Invalid`.
- `HasOneThrough(...).OfMany(...)` (and `LatestOfMany`/`OldestOfMany`) chooses one
  target per parent across all its intermediate rows instead of one per
  intermediate row, which failed with `too_many_rows` for a parent with several
  intermediates.
- `Sync`, `SyncWithoutDetaching`, `Toggle`, `DetachMany`, `DetachAll` and
  `UpdateExistingPivot` lock the source row `FOR NO KEY UPDATE`, so concurrent
  calls for one source serialize: two concurrent `Sync`s no longer leave the union
  of both sets and two `Toggle`s no longer create duplicate links. `AttachMany`
  keeps its shared lock.
- Sticky reads measure the window from the write's completion: `Exec`, primary
  `Query` streams (on close), `Session.Exec`/`Session.Query` and committed (or
  commit-unknown) transactions mark the request scope when they finish as well as
  when they start. `DB.Query` and `Session` statements previously did not mark at all.
- An upsert's `DO UPDATE` now honors the destination model's global scopes: a
  conflicting row outside them is not changed, and an unconditional update that
  skipped such a row fails with `fault.Conflict` instead of returning an omitted
  result.
- Generated queries register `DefineGlobalScopes` as a lazy scope source
  (`query.Definition.WithGlobalScopeSource`) evaluated on first compilation, so a
  scope may use the model's own relations (for example
  `DeskRelations().Office.Exists()`); calling them from `DefineGlobalScopes`
  previously deadlocked the generated query declaration. Regenerate models that
  declare global scopes.
- `CreateOrFirst`/`InsertOrFirst` resolve only a unique violation of the model's
  own `INSERT` on a unique index of the model's table, classified with bounded,
  isolated error inspection. Unique violations from hooks, observers and their
  writes, errors that merely claim to be one, and trigger violations on other
  tables are returned instead of being answered with an unrelated existing row.
- A schema-scoped PostgreSQL pool again discards, on its next checkout, a
  connection whose session created temporary objects, so session tables never
  reach another borrower. When the scope is unchanged this costs one
  simple-protocol catalog call per checkout; `set_config`/`pg_namespace` still
  run only when the scope changed.
- `foundry generate` validates a model's `DefineGlobalScopes` during discovery: a
  pointer receiver or any signature other than
  `func (M) DefineGlobalScopes() []query.GlobalScope[M]` is reported against the
  method instead of producing uncompilable generated code.

#### Changed

- `DefaultPoolConfig` now retains 16 idle connections (equal to `MaxOpen`, was 2)
  to avoid connection churn under steady load; `MaxIdleTime` still closes idle
  connections after a burst. The PostgreSQL adapter recycles each connection at a
  random point in the last fifth of `MaxLifetime`.
- `Start` retries transient connection failures with jittered backoff within the
  new `PoolConfig.StartupTimeout` (default 15s; zero makes one attempt).
  Authentication failures still fail at once.
- A hook-free `Create` on a pool (`*database.DB` or `db.Primary()`) is one
  autocommit `INSERT … RETURNING` statement instead of `BEGIN`, statement and
  `COMMIT`. A failure after the statement was sent — including an undecodable
  returned row — is now reported as `CommitUnknown`/`Unknown` with the hydrated
  candidate in `query.WriteError`, because the row may have been committed.
  Updates, deletes and application wrappers keep their transaction.
- `In`/`NotIn` on columns with integer, text, boolean, UUID, numeric, date or
  timestamptz codecs bind one array parameter (`= ANY($1)` / `<> ALL($1)`)
  instead of one parameter per value; lists are bounded by
  `query.MaxMembershipValues` (1,048,576) instead of the 65,535-parameter limit.
- Declared JSON property names are compiled as escaped SQL literals and a scalar
  directly below a property uses `->>`, so `(col ->> 'key')` expression indexes
  match typed JSON predicates under generic plans. Array indices, map keys and
  compared values remain bind parameters.
- An empty `And()`/`HavingAnd()` is now TRUE and an empty `Or()`/`HavingOr()`
  FALSE instead of an invalid-query error, for dynamically built filters.
- `migrate.PostgresConfig` gains `StatementLockTimeout` (default 10s, set as
  `lock_timeout` on the migration session) and `StatementTimeout` (default off).
- Generated `QueryX()`, `XFields()`, `XRelations()` and `XAggregates()` build
  their immutable metadata and hydration codecs once per process through
  `query.Memo`; `DefineRelations`/`DefineAggregates` therefore run once.
  Regenerate models.

- `FirstOrCreate`, `UpdateOrCreate` and `CreateOrFirst` now default omitted
  draft fields from the lookup's top-level equality filters and active global
  scopes (explicit draft inputs still win; mutator fields are skipped).
- `query.RelatedValue(relation, aggregate)` computes a typed relation aggregate
  per source row as a correlated subquery, for ordering (`Desc()`), filtering
  (`query.OrderRow(...).Gte(n)`) and projections without a model slot;
  `query.WithValue(q, value).All` returns `[]query.Annotated[M, V]` model/value
  pairs in one statement.
- `HasOne(...).LatestOfMany()`, `OldestOfMany()` and `OfMany(orders...)` load one
  chosen target per parent with `DISTINCT ON`; relationship filters take part in
  the choice.
- `query.HasManyThrough` and `query.HasOneThrough` reach targets through an
  intermediate generated model (`query.ModelQuery`), with the intermediate's soft
  deletion and scopes applied to loading, `WhereHas` and aggregates.
- Polymorphic relationships with a typed morph map: models declare
  `MorphName() query.MorphName` once; `query.MorphMany`, `MorphOne`,
  `MorphTo` (one typed slot per parent type, loaded empty for other types),
  `MorphToMany` and `MorphedByMany` read the name from the model type, and pivot
  writes fill it automatically.
- Read-your-writes routing: `database.WithStickyReads(window)` (configured
  `sticky_read_window`, `postgres.RoutingConfig.StickyReadWindow`) routes reads in
  a `database.StickyReads(ctx)` request scope to the primary for the window after
  a write; `database.StickyReadsHandler` installs a scope per HTTP request.
- Model pruning: `database/prune` declarations (`prune.Model(name, query,
  prune.Lifecycle|prune.Mass)`) remove obsolete models in bounded batches, each
  one transaction (`Query.PruneBatch`), with `prune list`/`prune run` database
  commands; soft-delete models are force-deleted within the selection's
  visibility.
- Optional `Down` SQL on migration definitions (excluded from the checksum;
  transactional migrations only) and `Postgres.Rollback`/`RollbackPlan`, exposed
  as `migrate rollback --step N`, which prints the plan unless `--confirm` is
  given and refuses irreversible, drifted or dependency-violating selections.

#### Added

- `postgres.Config` `StatementTimeout`, `LockTimeout` and
  `IdleInTransactionSessionTimeout` set the matching server limits once per
  connection; configured connections expose `primary.statement_timeout`,
  `primary.lock_timeout`, `primary.idle_in_transaction_session_timeout`, the
  `read.` equivalents, `primary.pool.commit_timeout` and
  `primary.pool.startup_timeout`.
- `database.Retry(ctx, transactor, policy, fn)` with `RetryPolicy` and
  `DefaultRetryPolicy` re-runs a whole transaction only after a confirmed rollback
  caused by a serialization failure or deadlock, with jittered backoff and bounded
  attempts; unknown outcomes are never retried.
- `database.WithQueryObserver` reports every completed statement (role,
  operation, SQL text, duration, pool wait, rows, code/SQLSTATE; never argument
  values). `WithSlowQueryLog(logger, threshold)` and
  `WithSlowQueryThreshold(threshold)` (bound to the application logger by a
  database Module; `postgres.RoutingConfig.SlowQueryThreshold`, configured
  `slow_query_threshold`) log slow statements with a fingerprint instead of SQL
  text. `PoolStats` adds `MaxIdleClosed`, `MaxIdleTimeClosed` and
  `MaxLifetimeClosed`.
- `query.True`/`query.False`, `NotIn`, `Between`, `StartsWith`, `EndsWith`,
  `IStartsWith`, `IEndsWith` and `ILike` (escaped like `Contains` except `ILike`),
  `Order.NullsFirst`/`NullsLast`, and JSON `Length()` and path `Contains()`.
- `relation.Many`/`Through` `Len()` and `All()` read loaded collections without
  copying them.
- Generated `CreateOrFirst` (`Query.InsertOrFirst`) creates through the ordinary
  lifecycle in its own savepoint and, when a unique constraint rejects the insert,
  returns the first model matching the query, resolving concurrent creation of the
  same unique key under READ COMMITTED.
- `*database.Error` contributes operation, code, SQLSTATE, constraint and outcome
  to redacted `errordiag` diagnostics.

- Model global scopes: `query.NewGlobalScope` (fixed typed predicate) and
  `query.NewContextScope` (predicate read explicitly from the executing request's
  typed context, failing closed when absent), declared by a model's
  `DefineGlobalScopes` method and attached by generation. They join the single
  effective-predicate owner with soft deletion, so reads, pagination, chunking,
  counts, relations, `WhereHas`, aggregates, joins, subqueries and all updates
  and deletes apply them. `WithoutGlobalScope(scope)`/`WithoutGlobalScopes()`
  opt out per query or relation; execution rebinds context scopes to each call's
  context, and `WithScopeContext(ctx)` serves `Compile`.
- Many-to-many `AttachMany`, `Sync`, `SyncWithoutDetaching`, `Toggle`,
  `DetachMany`, `DetachAll` and `UpdateExistingPivot`, returning typed
  `query.PivotChanges` (attached, detached and updated pivot models). Without
  pivot hooks they run a few set-based statements; with hooks each changed pivot
  runs its ordinary lifecycle, like `Attach`/`Detach`. Generated drafts gain
  `FoundryUpdateMutation` (`query.UpdateDraft`).
- Generated set-based `UpdateAll`, `DeleteAll` (soft-delete aware),
  `ForceDeleteAll`, `Increment` and `Decrement` (typed `Field.By(delta)`
  adjustments with an optional extra draft), returning affected counts. They run
  one statement without per-model hooks and are rejected on hooked models unless
  the query acknowledges `WithoutModelHooks()`.

#### Performance

- Pool owner acquisition/release and hot `Observers()`/`Clock()` reads are
  lock-free after `Start`; model writes and `Each` no longer call `Stats()`.
- A schema-scoped PostgreSQL connection validates its `search_path` once when it
  is established; checkouts re-establish it only when the server reports a
  change (PostgreSQL 18), instead of running `set_config`/`pg_namespace` on every
  checkout. An unchanged checkout still makes one simple-protocol
  `pg_my_temp_schema()` call to discard sessions holding temporary objects.
- Model declarations are validated once per generated query value instead of on
  every compiled statement; identifier checks use a byte scan instead of a
  regexp; nested relation trees are validated once per load instead of per level
  and key batch; eager loading copies the parent slice once per load and adopts
  loaded groups without re-copying them.

### Cache, Redis, leases, pub/sub, idempotency and rate limits

#### Fixed

- `Remember` no longer fails a request when publishing a successfully loaded value
  to the cache fails. The owner and its followers receive the value, the write is
  not retried, and the failure is counted (`Stats().WriteFailures`) and logged
  through `cache.WithLogger` with the cache family and a redacted diagnostic.
  Application assembly passes its configured logger automatically. A stale owner
  whose fill crossed an invalidation still returns its loaded value, but its
  publication is rejected, never stored. A coordinated fill whose lease release
  (or renewal) failed after a successful load also returns the value; the lease
  manager keeps reporting the cleanup error.
- A `Remember` owner's request cancellation no longer fails its followers. The
  loader runs in a store-owned fill under a context that keeps the caller's values
  but not its cancellation; cancelling any caller ends only that caller's wait, and
  a loader that failed only because it waited on the owner's ended request context
  makes followers elect a new owner (up to three attempts). The store-wide
  `Config.Timeout` bounds each backend step but no longer caps loaders.
- Tagged pure reads (`Get`, `Exists` and the lookup inside `Remember`) no longer
  return `fault.Conflict` while a tag or namespace invalidation runs. They re-resolve
  their snapshot up to three times and otherwise report a miss. Writes that cross an
  invalidation keep returning `Conflict` (Redis direct writes now resolve the
  snapshot inside the write, see Performance).
- A stored cache value larger than the current `MaxValueBytes` (written under an
  earlier, larger bound) or a Redis entry of the wrong type or shape is now a
  miss that a later write replaces and `Forget` removes, instead of an error that
  blocked the key. Corrupt tag metadata still fails with `fault.Invalid`.
- Cache, lease and invalidation wrappers keep the framework classification of their
  cause (`Overloaded`, `Invalid`, `Timeout`, `Closed`, `Conflict`) instead of
  re-wrapping it as `Internal`, so `errors.Is` works and HTTP maps capacity
  exhaustion to 503.
- A Redis command whose reply arrived is reported as a success even if its deadline
  expires immediately afterwards; it is no longer classified as
  `context.DeadlineExceeded`.
- Redis tag and namespace metadata now expires after 30 days without use. Every read
  or write refreshes it, a finite tagged write keeps it alive at least as long as the
  entry, and metadata written by earlier releases without a TTL receives one on first
  use. An idle expiry turns old entries into misses without resurrecting them.
- Coordinated fill followers re-read the cache at the lease manager's `PollInterval`
  (with jitter) between lease attempts, so a value published by another instance is
  returned as soon as it appears instead of failing with `DeadlineExceeded` while a
  slow loader still holds the lease.
- A lease key without expiry, previously treated as corrupt forever, can now be
  repaired with `Leases.ForceRelease`.
- Rate-limit policy changes no longer fail with `fault.Conflict`/503 until the old
  window expires. A live bucket switches to the requested policy immediately and
  keeps admitted usage, capped at the new capacity. Peeks persist nothing; a denial
  persists only a conversion whose window ends later, so tightening 10 per minute
  to 10 per hour keeps a spent key limited for the hour instead of reopening when
  the old minute ends. Memory and Redis clamp a backward clock step instead of failing or
  reopening quota, and Redis buckets written by earlier releases stay valid and are
  rewritten in the new versioned format on their next admission.
- Idempotent operations of one caller no longer serialize on a caller-wide
  advisory lock for the whole handler and commit. The retention quota is checked
  after the claim with a bounded indexed read and takes no lock; concurrently
  executing new operations of one caller can exceed `MaxRetainedPerCaller` by at
  most their own number.
- `MaxRetainedPerCaller` counts only unexpired committed outcomes; expired records
  awaiting pruning no longer consume quota.
- An idempotency lock timeout is reported as in progress (409) only while the claim
  waits for an uncommitted request with the same scoped key. The runner restores
  the caller's `lock_timeout` before the handler, and the handler's own lock
  timeout rolls back and returns retryable `Unavailable` (503).
- A changed idempotency result contract no longer makes every retained outcome
  unavailable until expiry. Replay returns the stored representation when the
  current codec accepts it; an incompatible outcome stays unavailable and is never
  re-executed early.
- File and PostgreSQL caches no longer let expired records block writes. A write
  that does not fit first reclaims up to 256 expired records and is rejected only
  when the cache is still full of live data.
- A file or PostgreSQL cache entry larger than the current value bound, or a corrupt
  file record, is now a miss that writes replace and `Forget` removes, instead of an
  error that blocked the key. Prune passes skip and count corrupt or foreign files
  instead of stopping.
- PostgreSQL cache expiry now uses the database clock, so application servers no
  longer need synchronized wall clocks. An injected `Config.Clock` remains for
  deterministic tests.
- `cache.Store` now has `Close(ctx)`/`Done()`. Remember loaders whose callers
  have gone, uncoalesced loads and Flexible background refreshes are Store-owned
  fills: `Close` rejects new operations with `fault.Closed`, cancels running fills
  and waits for them, bounded by its context. Configured applications close each
  cache store during shutdown before its backend, lease manager or database, so
  shutdown no longer closes Redis or PostgreSQL under a running loader.
- A Remember loader that reloads its own key while `MaxFills` is exhausted (an
  uncoalesced load) now fails with `fault.Cycle` instead of recursing without
  bound.
- `Topic.Supervise` no longer stops for good during a Redis outage. A connection
  that closes or reports a protocol anomaly while a subscription is being
  established is a retryable `pubsub.ErrDisconnected`; only the explicit shutdown
  sentinel `pubsub.ErrClosed` (and invalid input) ends supervision.
- Redis `Hash.GetAll` and set `Members` no longer fail on a Redis server with a
  non-C collation locale: the adapter sorts fields and members by bytes instead of
  relying on Lua's locale-dependent ordering.
- File lock waits (file cache, local storage) poll with a jittered backoff instead
  of blocking in `flock`, so a canceled waiter behind a paused holder no longer
  keeps a goroutine, an OS thread and a file descriptor until the holder releases.
- Idempotency migration `000002_index_retained_outcomes` first drops a leftover
  (possibly INVALID) `foundry_idempotency_retained` index, drops the old caller
  index only `IF EXISTS`, and raises the session `lock_timeout` to 300 seconds for
  the concurrent build before restoring the runner's value. The idempotency guide
  documents recovery from a failed build.
- Adapter types declared outside the framework that embed a framework adapter are
  no longer trusted as framework-owned by the inherited marker method; their own
  methods stay isolated, so `runtime.Goexit` in them is contained. Lease
  acquisition and restore release their admission slot even if an adapter exits
  the goroutine.
- `Topic.SubscribeKeys` on a zero `Topic` returns `fault.Invalid` instead of
  panicking.
- A maintenance store that uses the `null` cache driver is rejected at validation,
  since it would silently discard a fleet-wide pause.
- Redis tagged reads no longer delete a current payload that only exceeds the
  reader's `MaxValueBytes`; it is a miss, and processes with different bounds no
  longer delete each other's valid entries. Obsolete or malformed payloads are still
  reclaimed.

- A receive that is waiting when delivery is interrupted (overflow, disconnect
  or an undecodable payload) now reports that terminal cause instead of the
  cancellation of its internal operation, so `Supervise` reports the real gap
  cause. An explicit `Close` or broker shutdown still reports cancellation.

#### Changed

- The Redis client, lease manager and cache fills now wait briefly for capacity
  instead of failing immediately. A full Redis `MaxOperations` or lease `MaxActive`
  queues callers in FIFO order for at most the operation timeout (capped at five
  seconds) and the caller's deadline, then returns retryable `fault.Overloaded`
  (HTTP 503 with `Retry-After`); `Close` ends queued waits with `fault.Closed`. A
  full cache `MaxFills` loads directly without coalescing rather than failing, and a
  full `MaxFillWaiters` returns `fault.Overloaded` instead of `fault.Conflict`.
- Redis defaults rose to 64 pooled connections (`MaxConnections`) and 1024 admitted
  operations (`MaxOperations`); the per-command admission path uses atomics and a
  semaphore instead of a shared client mutex.
- Redis tagged payloads store their concatenated snapshot versions as a fingerprint
  compared server-side. Tagged payloads written by earlier releases are obsolete
  misses that the next write replaces.
- Fixed rate-limit windows now start at a deterministic per-key phase
  (`ratelimit.Key.WindowOffset`) instead of Unix-epoch multiples, so many keys no
  longer reset at the same moment. `ResetAfter` stays within the window.
- A busy rate-limit store, pub/sub broker, typed Redis data store or raw Redis
  command store now waits briefly for a slot, then returns retryable
  `fault.Overloaded` (HTTP 503 with `Retry-After`) instead of failing immediately
  with `fault.Conflict`. A pub/sub subscription limit fails
  immediately with `fault.Overloaded` (subscriptions are long-lived, so they do not
  queue).
- All typed Redis pub/sub subscriptions of one client now share one dedicated
  connection. A channel is unsubscribed only when no remaining subscription needs
  it, the connection closes with its last subscription, and a lost connection fails
  every subscription on it. `Publish` still returns Redis's subscriber count, which
  counts connections, so several subscriptions of one client count once.
- The memory cache evicts in recency order with a second chance for entries read
  since they were last ordered (approximately LRU) instead of strict LRU; reads no
  longer reorder storage.
- Exhausted local idempotency admission (`MaxActive`) queues briefly, then returns
  retryable `Unavailable` (HTTP 503 with `Retry-After`) wrapping `fault.Overloaded`,
  instead of the caller-quota `Capacity` (429). `idempotency.Store.Done` closes
  after both active operations and the pruner have exited.
- PostgreSQL cache reads are single statements without the schema-wide advisory
  lock or an explicit transaction. `Put`, `Add` and `Forget` are single statements;
  `Increment` and `Expire` lock only their own row.
- File cache mutations serialize per key through 32 hash-sharded process locks
  instead of one root lock polled every 10ms. Capacity uses a backend-owned usage
  estimate that each prune pass recounts, instead of listing the directory or
  counting the table on every write. Replacement checks only the record header.
- The PostgreSQL cache now has `Start`/`Close`/`Done`. Configured applications start
  and drain it with the application; `Start` performs no I/O.

#### Added

- `cache.Config.LoadTimeout` (default 30 seconds, at most `cache.MaxLoadTimeout` of
  24 hours) bounds each `Remember` loader, and `cache.WithLoadTimeout(d)` narrows one
  call.
- `Cache.GetMany(ctx, keys...)` returns `[]cache.Lookup[V]` in input order under one
  tag snapshot; memory and Redis (one script) implement the optional
  `cache.BatchReadBackend`/`TaggedBatchReadBackend` capabilities, and other adapters
  read each distinct key. `Cache.Pull` reads and then forgets one entry.
- `Cache.PutMany(ctx, ttl, entries...)` writes up to `MaxBatchEntries` typed
  `cache.Entry[K, V]` pairs after encoding all of them, under one snapshot, in
  input order (not atomic; the first failure stops the batch).
- `cache.WithObserver` installs a synchronous `cache.Observer` that receives a
  `cache.Event` per completed typed call (family, `cache.Operation`, key hits and
  misses, Remember `Loaded`/`Unpublished`, duration and failure `fault.Code`),
  never keys, values or error text.
- `Cache.Flexible(ctx, key, fresh, stale, loader)` serves a value younger than
  `fresh` directly and an older one (up to `fresh+stale`) immediately while one
  coalesced store-owned background fill refreshes it (stale-while-revalidate).
  Freshness is a reserved marker entry with TTL `fresh`, read with the value in one
  batch; it counts toward adapter capacity, invalidation removes it, and plain
  writes leave it unchanged.
- `cache.WithMemo(ctx)` memoizes typed reads (`Get`, `GetMany`, `Exists`,
  `Remember`) for the context's lifetime; writes and invalidations through the
  context forget the affected results. At most 256 results and 1 MiB are memoized.
- `cache/null` supplies a backend that retains nothing but implements every cache
  capability, and configured applications can select it with the `null` cache
  driver to disable a store without changing declarations.
- `Store.Stats()` returns lock-free totals of hits, misses, writes, publication
  failures, loader runs, coalesced followers, uncoalesced loads and snapshot
  re-resolutions. `cache.WithLogger` supplies the logger for failures that do not
  fail the caller.
- `cache.FlushBackend` lets adapters without tags implement `Store.Invalidate` by
  physically removing the namespace's entries; the file and PostgreSQL caches
  implement it. `cache.SnapshotReadBackend` lets an adapter resolve tag metadata and
  read an entry in one round trip (Redis implements it).
- File and PostgreSQL cache stores run an owned background pruner while started
  (`prune_interval`, default one minute; `0` disables it). Failures are logged as
  redacted diagnostics. `Sweep(ctx, limit)` reports removed, corrupt and
  unrecognized records and the recounted usage.
- `Leases.ForceRelease(ctx, key)` removes a lease whatever its owner (memory and Redis
  implement the optional `lease.ForceBackend`). `Leases.Export(guard)` and
  `Leases.Restore(ctx, token)` hand an explicit guard to another process as a typed,
  redacted `lease.Token[K]`; the exported guard ends with `lease.ErrExported` without
  releasing the key. Tokens are single-use: `Restore` atomically swaps the owner
  secret for a fresh one (`lease.TransferBackend`, implemented by memory and
  Redis), so restoring a redelivered token returns `lease.ErrLost`. `lease.DefineSemaphore(name, codec, slots)` bounds concurrent
  holders of each typed resource key across processes. `Manager.PollInterval`
  exposes the configured contention poll interval.
- `Limiter.Peek`, `Remaining`, `AvailableIn`, `Clear` and `Attempt`, backed by the
  optional `ratelimit.InspectBackend` capability that memory and Redis implement.
  `Clear` also repairs unreadable Redis state.
- `Topic.SubscribeKeys(ctx, first, rest...)` subscribes to several keys of one topic;
  each `pubsub.Delivery` carries the key it came from. `Topic.Supervise` keeps one
  key subscribed across dropped connections with jittered exponential backoff
  (`pubsub.SupervisePolicy`) and calls a gap handler with `pubsub.Gap` before
  delivering further messages, so applications can catch up on what they missed.
- Typed Redis data: `data.Hash.GetMany` (one script, `value.Optional[V]` per
  requested field) and `GetAll` (requires `HashDeclaration.WithFieldDecoder`),
  `data.IncrementField` for `Hash[K, F, int64]`, bounded sorted sets
  (`data.DefineSortedSet`: `Add`, `Increment`, `Remove`, `Score`, `Rank`, `Range`,
  `RangeByScore`, `CountByScore` with `data.Window`/`data.ScoreRange`) and bounded
  lists (`data.DefineList`: `Push`, `PushFront`, `PopFront`, `PopBack`, `Range`,
  `Trim`). Adapters opt in through the new `HashReadBackend`, `HashCounterBackend`,
  `SortedSetBackend` and `ListBackend` capabilities; Redis implements all of them.
- `idempotency.Config.PruneInterval` (default ten minutes; zero disables) and
  `PruneBatch` (default 500, at most `idempotency.MaxPrune`) schedule a store-owned
  pruner. The application module starts it with the application logger; standalone
  stores call `Store.Start(ctx)`. `idempotency.WithLogger` supplies the logger for
  redacted pruning failures, and `Close` stops the pruner.
- Migration `000002_index_retained_outcomes` (`idempotency.IndexRetainedOutcomes`)
  replaces the caller index with `(namespace, scope_digest, expires_at)` using
  nontransactional `CREATE/DROP INDEX CONCURRENTLY`.

#### Performance

- Redis typed cache reads resolve or create namespace/tag versions and read the
  tagged entry in one atomic script instead of separate round trips; the store
  derives its namespace stamp address once at construction.
- The memory cache reclaims expired entries earliest-deadline-first from an expiry
  heap instead of sweeping the table, copies hit bytes after releasing its lock and
  no longer re-inserts unchanged tag metadata on every resolution. Reads (`Get`,
  tagged and batch reads, `Exists` and resolution of existing tag metadata) share a
  read lock and mark entries referenced instead of taking the exclusive lock.
- Redis typed `Put`, `Add`, `Forget`, counter `Increment` and `Expire` resolve or
  create namespace/tag versions and mutate in one script (the new optional
  `cache.SnapshotWriteBackend` capability), so each costs one round trip instead of
  two and can no longer fail with `Conflict` because an invalidation ran between
  resolving and writing. A Remember miss costs three round trips instead of four.
- A waiting `lease.Semaphore` acquisition tries every slot once, then at most eight
  random slots per poll instead of every slot on every poll.
- The memory lease backend reclaims expired owners from an expiry heap in deadline
  order before checking capacity instead of scanning every entry on each operation.
- The memory rate limiter removes expired buckets from an expiry-ordered heap in
  amortized logarithmic time instead of scanning the table under its mutex for each
  new key when full.
- A new idempotent operation issues 13 SQL commands instead of 22, and a replay 7
  instead of 12. Infrastructure statements set transaction-local settings in one
  round trip instead of opening savepoint and `search_path` scopes, pruning uses one
  schema-qualified statement, and the operation runner no longer starts a goroutine
  per call.
- PostgreSQL cache writes no longer run `count(*)`/`sum` over the whole table, and
  reads no longer serialize on a schema-wide lock. File cache writes no longer list
  the directory or read and hash the previous record.

### Jobs, scheduling, events, outbox, mail and notifications

#### Fixed

- A job handler that returned nil now always succeeds, even if the worker began
  stopping or the job deadline passed after its side effects; `PreventRetry`
  with nil is also a success. Only non-nil errors are classified by cause.
- Worker shutdown is a graceful drain: reservations stop while admitted handlers
  keep their heartbeats and run for up to `WorkerConfig.DrainTimeout` (default
  5s) before cancellation. An attempt interrupted by `Stop` or the drain deadline
  is released with a refund (`jobs.Result.Refund`), so it no longer consumes its
  retry budget on the memory and Redis backends. The scheduler drains running
  tasks the same way (`schedule.Config.DrainTimeout`), keeping leadership and
  overlap leases. Application assembly rejects drain budgets that do not fit
  within `ShutdownTimeout - StopDelay`.
- Queue capacity (`QueueConfig.MaxEntries`/`MaxBytes`) now counts only live
  jobs. Terminal records are retained separately up to `MaxRetained` (default
  65536) and evicted oldest-first, so retained successes and failures never make
  enqueue fail. A full queue returns the retryable `jobs.ErrQueueFull`
  (`fault.Overloaded`, HTTP 503) instead of `fault.Conflict`. Redis now reports
  an identity conflict (`Conflict`), a full queue (`Overloaded`) and a queue
  policy mismatch between processes (`jobs.ErrQueuePolicy`, `fault.Internal`)
  distinctly.
- Worker backend failures (reserve, renew, start, finish, including Redis client
  overload) no longer stop the worker. Each is logged as `job backend operation
  failed` with a redacted diagnostic, and the loop backs off with jitter up to
  `WorkerConfig.FailureBackoff`. A renewal error keeps retrying until the lease
  would really have expired, and a lost lease cancels only its own handler.
- An unknown job name/version at the worker is transient by default
  (`WorkerConfig.RetryUnregistered`): it retries with the envelope's backoff, as
  during a rolling deploy, before failing as `unregistered`. A reservation that
  repeatedly expires before its attempt starts (a payload that crashes its
  process) now fails as `delivery_limit` instead of being redelivered forever.
- Retry jitter is proportional to the delay (`[0, max(Jitter, delay/5)]`), so
  failures with long backoff no longer retry in lockstep.
- The outbox publisher retries with exponential backoff and jitter (1s doubling
  to 5 minutes, 1,000 attempts: about 83 hours of broker outage) instead of a
  fixed delay. `Run` no longer returns on transient SQL, transaction or
  publication errors: it logs a redacted diagnostic through the application
  logger, backs off and continues. `fault.Missing` (a job or event not yet
  registered in the publishing process) is transient instead of permanent.
  Observer failures are logged and never stop `Run`.
- Scheduler catch-up resumes after a per-schedule cursor of the last completed or
  skipped occurrence, persisted in Redis coordination (`schedule.CursorBackend`),
  so restarts and leadership changes no longer replay completed occurrences. A
  backlog beyond `CatchUp.Max` now runs the most recent occurrences instead of
  the oldest. A due occurrence that finds every slot busy waits up to
  `Config.CapacityWait` (default 5s) before it is skipped as `capacity_reached`;
  default `Concurrency` is 16. Skipped occurrences and failed invocations are
  logged with redacted diagnostics and observed with `EndWithDiagnostic`.
- Email: a DNS, dial or TLS-handshake failure before a provider connection was
  obtained is `Transient` (retried) instead of `Ambiguous`. SMTP authentication
  that the server does not advertise or rejects with 5xx (including 504) is
  `Permanent`; 4xx stays `Transient`. The SMTP EHLO name defaults to the host
  name, never `localhost`. MIME `Message-ID` is derived from the delivery's
  idempotency key, so retries of one queued email carry the same ID, and its
  domain is configurable (`email.Config.MessageIDDomain`, default: the sender's
  domain) instead of `foundry.invalid`.
- Notifications captured before a binding's channel set changed stay readable
  and deliverable with the channels they were captured with; adding, removing or
  retiring a channel no longer makes older notifications invalid. A realtime
  publication that provably failed before anything was published (local
  admission, a stopping hub, encoding; `websocket.NotPublished`) is retried
  instead of becoming terminal `Uncertain`; a failure after publication began
  stays `Uncertain`.
- The process-local memory job driver is rejected outside the `local`,
  `development`, `dev`, `test` and `testing` environments unless the connection
  sets `allow_memory = true`, because jobs dispatched by a process without a
  worker would be silently lost.
- Redis workflows with a completion, catch and finally job at the maximum size
  (`jobs.MaxWorkflowSteps` steps, `jobs.MaxWorkflowMembers` jobs in all) run to
  completion: record positions are validated against all members, not only the
  steps, and larger workflows are rejected before reaching the backend.
- `jobs migrate-layout` counts retained failures from each record's own state:
  a record that failed, was retried and then succeeded is no longer counted as
  failed, and finished workflow groups' bytes are accounted as retained.
- The outbox publisher gives each publication its own deadline within
  `OperationTimeout`, keeping a bookkeeping margin for the batch transaction: a
  slow route no longer rolls back the batch and loses the attempts of rows that
  were published or timed out; those rows record their attempt and back off.
- A worker whose attempt start fails while it is stopping refunds the attempt,
  because the start may have applied before its reply was lost.
- A Redis queue policy mismatch between processes (`jobs.ErrQueuePolicy`,
  `fault.Internal`) is transient for the outbox publisher instead of permanent;
  fix the configuration and the rows publish.
- A finished workflow's group metadata bytes move from live to retained
  accounting (memory and Redis), so completed workflows no longer consume live
  queue capacity until retirement.
- Enqueues wake only workers subscribed to the same queue
  (`jobs.WakeBackend.JobWakeup(Key)`); workers wait on each of their queues.
- `events.Bus.Intercept` requires a framework-internal token and is reachable
  only through `testkit/events` fakes.
- `notifications.Binding.EnqueueMany` reports every ID of a failed run
  (`BulkResult.Stored`, `Unconfirmed`, `NotAttempted`) and
  `EnqueueManyWithIDs` accepts caller-supplied IDs, so an uncertain batch can be
  reconciled or retried idempotently.
- Failed-job archive, outbox and notification inbox pruning select each batch
  with one bounded `DELETE … WHERE id IN (SELECT id … LIMIT n)` and no longer
  load payloads.
- The failed-job archive stores each envelope's original bytes
  (`000002_store_original_envelopes`), bounded by `jobs.MaxEnvelopeBytes`
  before writing; jsonb re-rendering no longer rejects valid envelopes or makes
  near-limit ones unretryable.
- Failed-job archive listing pages by `(failed_at, id)` with an
  `archive.Cursor` (`Page.Next`, `ListOptions.After`, `failed-jobs list
  --after cursor`), so entries sharing an instant are not skipped and a pruned
  last entry does not restart the listing. `notifications.Manager.Deliveries`
  returns `notifications.ErrDeliveryAnchorMoved` when its `after` delivery left
  the listed state instead of silently restarting.

#### Changed

- Burst admission in the job dispatcher (default `MaxInFlight` 256), event bus
  (256), mailer (`MaxActive` 64), notification manager (`MaxActive` 128) and
  outbox publisher now waits briefly for a slot and then fails with the
  retryable `fault.Overloaded` instead of failing immediately with
  `fault.Conflict`. A nested operation from an active one never waits.
- Redis job queues use storage layout 2: the immutable envelope is stored apart
  from small mutable state, and the queue policy identity now includes
  `MaxRetained`. Existing layout-1 queues are never migrated implicitly: every
  operation on one returns the typed `jobs.ErrLegacyLayout` and changes nothing,
  so the previous release keeps working. After stopping or draining the previous
  release, run `jobs migrate-layout --queue … --confirm`
  (`Dispatcher.MigrateLayout`, `redis.JobBackend.JobMigrateLayout`), which
  migrates atomically, keeps every record and is idempotent. Rollback needs a
  pre-migration Redis snapshot or a fully drained queue (see the jobs operations
  guide and the compatibility table).
- Idle worker loops double their wait from `PollInterval` up to
  `MaxPollInterval` (default 1s) and wake immediately on an enqueue, workflow or
  manual retry accepted by the same backend instance. Each cycle tries every
  distinct subscribed queue at most once.
- The outbox publisher runs only beside the kernels listed in
  `features.outbox.kernels` when set (recommended: `worker` or `scheduler`);
  `foundation.Runtime.SelectedKernels` reports the kernels a process runs.

#### Added

- Queue operations: `Dispatcher.Stats`, `RetryFailed`, `FlushFailed`, `Forget`
  and `Clear` (optional `jobs.StatsBackend`/`ForgetBackend`, implemented by the
  memory and Redis backends) and the `jobs stats|retry-failed|flush-failed|forget|clear`
  commands. Bulk commands page through the queue and require `--confirm`.
- Outbox operations: `Publisher.Stats`, `Failed`, `Requeue` (all, by ID or by
  producer kind) and `Prune` (published rows older than a cutoff, bounded
  batches), the `outbox stats|failed|requeue|prune` command, and migration
  `000003_add_claim_indexes` with partial indexes for the pending claim and for
  pruning.
- Notification operations: `Manager.Deliveries`, `ResolveDelivery` (delivered,
  rejected or resend, guarded by the observed state) and `Deliver`, the
  `notifications deliveries|resolve|deliver` command, and inbox `MarkAllRead`
  and `Delete`.
- SMTP `AUTH LOGIN` and `XOAUTH2` (`smtp.Config.Auth`), a configurable EHLO name
  (`LocalName`) and an optional connection pool (`MaxIdle`, `IdleTimeout`, reset
  with `RSET`; configured mailers default to 2 idle connections).
- `email/failover` composes transports: `failover.New` tries them in order and
  `failover.RoundRobin` rotates the starting transport; both move on only after
  a known non-acceptance. Configured mailers use `driver = "failover"` or
  `"roundrobin"` with `transports = [...]`.
- Scheduler helpers: `EveryMinute`, `EveryFiveMinutes`, `EveryTenMinutes`,
  `EveryFifteenMinutes`, `EveryThirtyMinutes`, `LastDayOfMonthAt`, and options
  `Days` (`Weekdays()`, `Weekends()`), `Between`/`UnlessBetween` windows,
  `LastDayOfMonth`, the `When` predicate (skips as `filtered`) and
  `EvenInMaintenanceMode`. `Scheduler.RunNow` and the `schedule test --id`
  command run one schedule immediately.
- `HandlerOptions.Skip` completes a job successfully without running middleware
  or the handler when the work became unnecessary.
- Test helpers: `testkit/jobs.AssertPushed`, `AssertNotPushed` and
  `AssertPushedCount` with typed payload predicates; `testkit/email.AssertSent`,
  `AssertNotSent` and `AssertSentCount`; and `testkit/notifications`, a
  recording custom-channel transport with typed delivery assertions.

- Job execution policies: `HandlerOptions.Overlap = jobs.WithoutOverlapping(leases,
  key, options)` holds a typed, owner-conditional lease from before an attempt
  starts until the handler actually exits (renewed while it runs; losing it
  cancels the handler) and releases an overlapping job for a delay without
  consuming an attempt, or skips it. `HandlerOptions.Throttle =
  jobs.ThrottleExceptions(limiter, key, backoff)` uses a typed rate limiter as an
  exception budget and releases jobs while it is exhausted. `Policy.MaxExceptions`
  fails a job with reason `exception_limit` after that many handler exceptions
  (backends count `Record.Exceptions`), `Options.RetryUntil`/`Policy.RetryUntil`
  stops retries and starts after an absolute deadline (reason `retry_expired`),
  and `Unique.UntilProcessing` releases the uniqueness window when the first
  attempt starts. These fields use envelope format 3 (`jobs.ExtendedEnvelope`),
  selected only when used; upgrade workers and publishers before dispatching them.
- The `sync` job driver (`jobs/inline`): its dispatcher runs each accepted job
  inline in the caller through the worker path (admission, middleware, retries,
  history), with `Dispatcher.RunPending` for due retries. It is non-durable and
  follows the memory driver's environment guard.
- Workflow `WithCatch` and `WithFinally` callback jobs, released once every member
  is terminal (catch only after a failure; an untriggered catch ends with reason
  `not_triggered`); `Workflow.Status`/`Dispatcher.WorkflowStatus` progress
  (`jobs.WorkflowStatus`); and `Workflow.Enqueue` for transactional workflow
  enqueue through the job outbox.
- Queued event listeners: `events.Listen(...).Queued()`, `RegisterQueuedListener`
  and `application.ListenQueued` run a listener as a job through a per-bus
  `events.ListenerQueue`, mixed with sync listeners in declaration order
  (`features.events.queued_listeners`). Event subscribers (`events.Subscriber`,
  `events.Subscribe`, `RegisterSubscriber`, `application.Subscribe`) group several
  listeners in one type. `testkit/events.NewFake` suppresses a bus's listeners and
  records payloads for typed `AssertDispatched`/`AssertNotDispatched`/
  `AssertDispatchedCount` assertions.
- Mail: `TemplateSource.Layout` wraps text and HTML bodies with a typed layout;
  `email.NewLocalizedTemplate[T]` selects a template along an `i18n.LocaleSet`
  fallback chain and records the locale on the message (`Message.Locale`, sent as
  `Content-Language`); `email.NewDataAttachment` and `Message.AttachData` attach
  bounded in-memory content; `log.NewPreview` (`driver = "preview"`) logs the
  rendered message for development with credential-like headers redacted.
- Notifications: `notifications.BindOnDemand` with `notifications.Route` delivers
  to explicit email/custom addresses without a recipient model;
  `Binding.EnqueueMany` notifies up to 10,000 recipients in bounded batches with
  one storage-and-outbox transaction per batch; `Manager.PruneInbox` deletes old
  inbox records in bounded batches (migration `000002_add_inbox_prune_index`).
- The optional durable failed-job archive (`jobs/archive`): workers record every
  confirmed terminal failure (complete envelope, reason, attempts) through a
  `jobs.FailureSink` (`jobs.WithFailureSink`, `jobs.RegisterFailureSink`, or
  `worker.archive` settings) into `foundry_failed_jobs`; `Store.List`,
  `Store.Retry` (re-dispatch as a new job via `Dispatcher.Redispatch`) and
  `Store.Prune`, with the `failed-jobs list|retry|prune` command.
- Queue depth metrics: `jobs.DepthMonitor` samples `Dispatcher.Stats` in the
  background; configured applications with observability export
  `foundry_jobs_queue_jobs{connection,queue,state}` and
  `foundry_jobs_queue_sampled_timestamp_seconds` through the `foundry.jobs`
  collector.
- Opt-in encrypted job payloads: `definition.Encrypted(keyring)` seals payloads at
  capture and workers decrypt them before decoding; `Definition.Payload` decodes
  and decrypts an envelope for tooling.

#### Performance

- Redis job heartbeats and transitions no longer decode or rewrite the job
  envelope and history payload, and an empty reservation writes nothing.
- The outbox publisher claims up to `MaxInFlight` rows across all routes in one
  transaction and publishes them concurrently, with adaptive idle polling,
  instead of one transaction per route per row.
- Provider API mail drivers (Resend, Postmark, Mailgun) skip MIME rendering;
  pooled SMTP connections avoid a TCP/TLS/AUTH handshake per message.
- The final notification status report reads only delivery rows instead of
  reloading and re-verifying the envelope.

### Storage, attachments, imaging, HTTP client and webhooks

#### Fixed

- Attachment cleanup now works on versioned buckets. A retained version ID is
  deleted by `Version` alone (exactly that version, no delete marker) instead of
  `IfMatch`+`Version`, which AWS rejects as `Unsupported`; previously every
  replace, detach and owner delete failed there and orphans accumulated.
  `storage.Capabilities` gains the combination flag `ConditionalVersionDelete`
  plus `ValidatePut`/`ValidateRead`/`ValidateDelete`/`ValidateList`, the shared
  checks used by `Disk` and the adapters.
- The default image budget now admits the advertised 25-megapixel `Pixels` limit.
  `WorkingBytes` is checked per pipeline phase with measured per-pixel costs
  (decoder, transforms, encoder) instead of `input*4 + pixels*64 + output`, which
  capped images at about 7 MP and rejected ordinary 12 MP phone photos. The
  default rises from 512 MiB to 640 MiB; the imaging guide documents the per-phase
  costs and memory per concurrent operation. Full-size 25 MP lossless WebP output
  (about 1.5 GiB) still requires a larger budget.
- Attachment reads (`Load`, `List`, `First`, `Find`, `ReadBytes`, `Image`, links,
  inspection) and writes use separate queued admission (`MaxReads` 64,
  `MaxActive` 8, previously 2 shared), and owner-delete observers use their own
  pool, so a model deletion no longer fails because uploads are busy. Exhausted
  capacity waits briefly, then fails as retryable `fault.Overloaded`.
- S3 listing no longer sends a HEAD per listed object. Entries come from the
  `ListObjectsV2` page (content type and checksum stay zero; use `Stat`), and a
  foreign, oversized, unparsable or unvalidated entry is counted in the new
  `Page.Skipped` instead of failing the whole page.
- Open storage readers no longer hold the 5-minute operation timeout and one of
  the 32 operation slots for the whole download. Streams use a separate
  `Config.MaxStreams` pool (default 256) and are cancelled only after
  `StreamIdleTimeout` (default 2 minutes) without read progress, so slow clients
  are not cut off mid-body and cannot block `Put`/`Stat`. Disk and S3 upload
  admission queue briefly and then report `fault.Overloaded`. The HTTP storage
  bridge maps capacity exhaustion, disk shutdown and server deadlines to 503
  `unavailable` instead of 500/408.
- A failed or refused verification HEAD after S3 `PutObject` or
  `CompleteMultipartUpload` (for example with write-only credentials) no longer
  reports an applied publication as a failure, which left attachments
  `uncertain`. The acknowledgement's ETag/version is returned; the pinned HEAD is
  optional (`s3.Config.VerifyPublication`, default on) and only refines
  Last-Modified.
- Empty outbound HTTP request bodies are sent as `http.NoBody`: no chunked empty
  body (411 from strict servers) and no body-probe goroutine per GET. Requests
  carrying an idempotency key keep the replay guard.
- Webhook verification work is bounded: duplicate signatures count once, at most
  eight distinct signatures and eight Ed25519 checks are considered, each HMAC
  key is computed once, and verification stops at the first match. Standard
  Webhooks delivery IDs accept the visible ASCII provider IDs the specification
  allows (except `.` and `,`).
- Foundry cloud credentials without a reported expiry are now refreshed every
  five minutes instead of being cached forever by the SDK, so rotating providers
  take effect; the synthetic refresh deadline does not shorten signed URLs.
- The S3 adapter no longer installs a no-retry policy for the whole AWS config,
  which also disabled retries of IMDS/STS/SSO credential clients; only S3 API
  operations are single-attempt. Replayable-operation retryers are built once
  per backend instead of per call.
- `httpclient.Module` snapshots destination host/network and retry-status slices
  when it is called, not later during provider construction.
- Attachment display names strip zero-width and bidirectional formatting
  characters (for example U+202E), so a name cannot render as a different
  extension; `internal/filename.Normalize` (download `Content-Disposition`)
  applies the same rule.
- Outbound HTTP capacity exhaustion is a `*httpclient.Error` of kind `Overloaded`
  (still matching `fault.Overloaded`).
- Public storage URLs encode a literal `+` in keys as `%2B`, which some CDNs and
  S3-compatible servers otherwise decode as a space.
- The HTTP client fake records a request only after reading its complete body,
  instead of exposing a blank placeholder while the body is consumed.

- HMAC webhook presets (GitHub, Shopify and custom schemes) no longer take the
  delivery ID from an unsigned provider header: a captured body and signature
  could be replayed forever with a fresh `X-GitHub-Delivery`, and every replay
  passed durable idempotency. `Delivery.ID` is now `sha256-` of the verified
  signed content (body, plus the signed timestamp when present); the provider
  header is exposed only as `Delivery.UnverifiedProviderID`.
- S3-compatible disks require explicit static credentials, as R2 does. Without
  them, or with a chain credential source, the AWS default chain could send the
  host's AWS machine credentials (environment, IMDS, ECS, SSO) to a MinIO,
  Spaces or B2 operator.
- `outbound.Queue.ReplayFailed` skips deliveries of inactive endpoints instead
  of rolling back the whole batch, and reports committed replays only.
- Outbound deliveries no longer stay `pending` forever after pre-send failures
  (storage, signing secrets) or runtime-decided exhaustion (retry deadline,
  exception limit, timeout). Each attempt is logged with a category, and the new
  `DeliveryJob.FailureSink` records terminal job failures as `failed`; the
  handler no longer re-derives finality from the declared attempts.
- An accepted webhook (2xx) whose response body exceeds the client's response
  limit is recorded as delivered, not retried and then failed. Responses are
  read through a bounded stream and never buffered.
- `outbound.Config.SecretGrace` is used: `RotateSecret(ctx, endpoint)` keeps
  previous secrets for the configured grace, and `RotateSecretWithGrace` takes
  an explicit overlap.
- Server-side copies (S3 `CopyObject`, local file copy) check the source size
  against both disks' `MaxObjectBytes` before publishing, failing with
  `LimitExceeded`/`Unchanged`, so an oversized move publishes and deletes
  nothing. S3 copies always use `MetadataDirective: REPLACE` and write the same
  metadata as a streamed copy instead of inheriting the source's headers.
  `ServerCopier.Copy` takes the maximum size.
- Presigned upload links reject a zero `Size`: SigV4 does not sign a zero
  Content-Length, so an empty link accepted uploads up to 5 GiB.
- Local conditional publications and conditional deletes hold their shard lock
  until the directory sync made the change durable.
- Attachment links never render script-capable files (SVG, HTML, XML,
  JavaScript) inline by default: `PublicURL`/`PublicURLOf` fail with
  `ActiveContentRefused`, and signed links force a download disposition unless
  `Policy.InlineActiveContent` is set.

#### Changed

- Attachment media detection recognizes OOXML (docx/xlsx/pptx and
  macro-enabled variants), ODF/EPUB, SVG and ISO media brands (AVIF, HEIC/HEIF,
  MP4, QuickTime, 3GPP, M4A), so `Accepted` lists for these work. The client
  content-type hint only specializes plain text to CSV/TSV/Markdown/calendar or
  valid JSON when the policy accepts it; it never overrides binary detection.
- `attachments.DefaultConfig()` now admits 8 writes and 64 reads (previously 2
  operations in total).
- `ReconcilePending` settles `writing`/`uncertain` intents automatically once they
  are older than the longest disk `Timeout` plus `Config.SettleAfter` (default 15
  minutes), and only when storage is unambiguous: absent, or present with the
  intent's exact size and full checksum. Ambiguous intents stay `uncertain` with
  failure `settlement_ambiguous`; `Settle` remains the operator path.
- Attachment `PublicURL`/`TemporaryURL` no longer run a storage HEAD; keys are
  immutable per upload, and membership is still rechecked.
- The local store locks per key hash shard (holding the store lock shared, so
  older processes that take it exclusively still exclude writers), waits in the
  kernel instead of polling every 10 ms, releases the lock before the staging
  close and directory sync, and syncs parent directories only when a shard is
  first created. `internal/filelock` gains `AcquireShared`; `Acquire`/`Try` keep
  their API for `cache/file`.
- `httpclient.DefaultRetryPolicy()` enables full jitter.

#### Added

- `storage.PutOptions.Metadata`: Cache-Control, Content-Disposition,
  Content-Encoding, storage class, SSE-KMS key ID and custom metadata
  (`Capabilities.ObjectMetadata`, S3 profiles).
- Presigned direct uploads: `Disk.TemporaryUploadURL` returns a redacted
  `storage.UploadLink` whose exact size, media type, checksum metadata and
  optional absence condition are signed (S3 PUT, up to 5 GiB). Presigned reads
  accept `LinkOptions.ResponseContentType`/`ResponseContentDisposition`.
- Directory and batch APIs: `ListOptions.Delimited` with `Page.Directories`
  (local and S3), `Disk.DeleteMany` (one `DeleteObjects` request on AWS) and
  `Disk.DeletePrefix`.
- Server-side copies: `storage.ServerCopier`; `CopyTo`/`MoveTo` between disks on
  the same adapter use S3 `CopyObject` (pinned to the source ETag/version) or a
  local file-to-file copy instead of streaming through the process.
- `s3.Compatible` provider (`CompatibleConfig`, `CompatibleCapabilities`) for
  MinIO/Spaces/B2 with explicitly declared capabilities, `AllowHTTP` opt-in for
  local plain-HTTP endpoints, and the `s3_compatible` disk driver.
- `s3.Config.PartConcurrency` (bounded concurrent multipart parts) and
  `VerifyPublication`; `storage.Config.MaxStreams`/`StreamIdleTimeout`;
  `Disk.Config()` and `Stats.Streams`.
- Attachment `Open` (streaming, digest-verified reads of any stored size),
  `PublicURLOf`, `PublicURLsOf` and `TemporaryURLOf` (links from loaded rows with
  no database or storage I/O), and `Config.MaxReads`/`SettleAfter`.
- `Collection.AddFromURL` imports a remote file through an `httpclient.Client`
  that enforces a restricted destination policy (`Client.RestrictsDestinations`),
  within the collection's byte limit and ordinary media detection.
- Imaging `Plan.Background` (flatten transparency before JPEG) and
  `Plan.AVIFQuality`.
- HTTP client: `Retry-After` handling, `RetryPolicy.Jitter` and `Statuses`,
  `Request.Form`, `Multipart` (`Field`/`File`), `BasicAuth`, `Config.TLS`
  (custom CAs, client certificates, server name), `Client.Download` (streams to a
  writer beyond `ResponseBytes`) and `Client.DoAll` (bounded ordered batch).
  `testkit/httpclient` gains `NewRoutes`/`On` URL-pattern fakes, `Unmatched`,
  `AssertSent`, `AssertNotSent` and `AssertSentCount`.
- Webhooks: `webhook.HMAC` protocol with a configurable `HMACScheme` (header,
  prefix, SHA-256/512/legacy SHA-1, hex/base64, optional signed timestamp and
  delivery header) and `GitHubConfig`, `ShopifyConfig` and `SlackConfig` presets.

- Attachment image variants: `attachments.DefineVariant(name, plan)` and
  `Policy.Variants` declare named derived images (for example thumbnails)
  stored beside the unchanged original in the new `foundry_attachment_variants`
  journal (migration `000002_create_variants`, generated
  `internal/attachmentstore.Variant`). Variants are generated after publication,
  or through the typed `DefineVariantJob`/`WithVariantQueue` outbox job
  (`Manager.GenerateVariants` is idempotent); `Result.PendingVariants` reports
  queued or failed generation without unpublishing. Variants follow the
  original's lifecycle (replace, detach, clear, owner deletion, orphan pruning
  and `DetachKeepFile`), are deleted before it, and are swept by
  `ReconcilePending`. Loaded attachments carry them (`Attachment.Variant`,
  `Variants`); `VariantPublicURLOf`/`VariantTemporaryURLOf` link without I/O and
  report `VariantUnavailable` until generated. `RegenerateVariants` (collection
  and manager forms) processes bounded batches, and the `attachment-variants`
  command (`command.VariantDeclaration`) runs them.
- Browser form uploads: `Disk.TemporaryUploadForm` returns a redacted
  `storage.UploadForm` for an S3 POST policy pinned to the exact key, exact
  Content-Type, a `content-length-range` and optional checksum metadata. R2 does
  not support it; compatible profiles declare `CompatibleCapabilities.FormUploads`
  (`cloud.compatible.form_uploads`).
- Outbound webhooks: `webhook/outbound` sends typed events
  (`DefineEvent` over a generated JSON contract) to a registry of endpoints
  whose URLs must pass the restricted `httpclient` destination policy. Each
  endpoint's signing secrets are stored encrypted with the application keyring
  and rotated with a grace period (`RotateSecret`). `Send`/`Publish` write a
  delivery log row and enqueue a typed `DefineDeliveryJob` job in the caller's
  transaction; attempts carry Standard Webhooks `webhook-id` (stable across
  retries and replays), `webhook-timestamp` and multi-secret `webhook-signature`
  headers verifiable by `webhook.Standard`. Retryable failures follow the job
  backoff; `DeliveryJob.FailureSink` records the runtime's terminal failures. The delivery log
  (`foundry_webhook_deliveries`, generated `internal/webhookstore`) keeps state,
  attempts, last status and a failure category without payloads in output;
  `Queue.Replay`/`ReplayFailed` and the `webhooks` command (`deliveries`,
  `replay`, `prune`) inspect, replay and prune deliveries. `outbound.Module` owns the service.

- `outbound.Service.PruneDeliveries` and `webhooks prune --older-than`
  delete finished delivery-log rows (and their stored payloads) in bounded
  batches.

#### Performance

- S3 part buffers are sized by the declared size and pooled; multipart parts can
  upload concurrently (`PartConcurrency`).
- Attachment uploads hash the source in the reading pass (an image policy hashes
  only its output); full reads verified by the disk's stored checksum are not
  hashed again; `imaging.ProcessBytes` no longer copies its input.
- Brightness, contrast and grayscale operate on pixel rows with lookup tables
  instead of per-pixel `At`/`Convert`.
- Storage byte transfers reuse pooled copy buffers; framework-owned S3
  publication, part and inspection calls use `callback.Invoke` without an extra
  goroutine.

### Application lifecycle, realtime and operations

#### Fixed

- A WebSocket subscribe that met a different record of the same connection for
  the scope (left by a leave that failed transiently) was reported by Redis as
  a namespace `PolicyConflict`, stopping the hub and exiting the process. It is
  now `websocket.MembershipConflict`: the hub releases the stale record and joins
  again. Presence leaves, disconnects and restored entries advance the presence
  revision, and presence members are ordered by bytes in Go rather than by the
  Redis server's collation locale.
- Relaying to others (`RelayToOthers`, `ExceptConnection` of a local connection)
  no longer adds a `connection` member to the fan-out envelope, which earlier
  releases reject by stopping their hub, so a rolling upgrade no longer stops old
  instances. Excluding a connection on another instance requires the new
  `ClusterConfig.ExcludeRemoteConnections` once every instance is upgraded; an
  envelope this release cannot read is dropped alone.
- A startup deadline is reported as `fault.Timeout` and logged as `application
  startup failed` even when a provider returns only `ctx.Err()`, so CLI commands
  exit with a failure instead of the interrupt status 130.
- Maintenance allow networks matched the socket peer because admission runs
  before `TrustedProxy`; behind a load balancer, allowing its private subnet
  admitted every client. `http.WithAdmissionProxy` (passed automatically by
  configured applications with a global `TrustedProxy`) resolves the client and
  public scheme with the same policy, and the bypass cookie is `Secure` for a
  trusted https scheme.
- Maintenance bypass cookies were signed with the stored secret digest, so anyone
  able to read the shared store could mint one. They are now sealed with the
  application encryption keys (`maintenance.Policy.Keys`) and bound to the
  digest; without keys they are valid only on the issuing instance.
- An exhausted `MaxTotalQueuedBytes` disconnected whichever WebSocket connection
  was receiving the next frame, even one with an empty queue; it now disconnects
  the largest queue holders first and releases their bytes immediately.
- The public `/ready` route ran every dependency probe per unauthenticated
  request; it now reads lifecycle and maintenance state live and reuses one
  dependency check for `http.probes.readiness_cache` (default one second,
  `diagnostics.ReadinessCache`), refreshed by a single request, and no longer uses
  the diagnostics operation slots.
- `checks.Disk` treats a 403 on its probe key as answered, because S3 answers 403
  for a missing key without `s3:ListBucket`; the required permissions are
  documented.
- Adapter code calling `runtime.Goexit` in the cluster receive loop left the hub
  reporting a live stream nobody read; the stream is now recorded as lost and
  supervision continues on a new goroutine.
- A successful WebSocket authorization refresh extends the freshness window
  before waiting for in-flight messages, so that wait can no longer revoke the
  connection; the documented revocation bound now includes `PongTimeout` and the
  cluster lease renewal. Lease renewals are bounded by
  `min(ConnectionTTL/3, OperationTimeout)`, and their own deadline is a tolerated
  transient failure rather than a disconnect.
- Application shutdown now waits for the managed realtime publisher to exit
  before later cleanups close its Redis client (`websocket.Publisher.Done`).
- Queue depth sampling runs only in worker or scheduler processes (or without a
  selected kernel), not in HTTP replicas and CLI commands.
- `app.Migrations()` now includes the failed-job archive migrations when
  `worker.archive.enabled` is set, and the archive's default database and
  schema are selected and checked once before any resource is acquired, so
  registration and migration tooling agree on one target.
- Distributed WebSocket hubs no longer stop, and the process no longer exits, on a
  transient Redis failure. A failing per-connection operation (a latency spike,
  failover, evicted key or stepped Redis clock) fails only that upgrade, subscribe,
  message or trusted call with a retryable 503 or the new `unavailable` code and
  marks the hub degraded until an operation succeeds. Lease renewal failures are
  tolerated until the lease would expire, disconnect cleanup failures are counted
  and reconciled, and a Redis clock stepped back within the namespace retention
  window is clamped instead of rejecting every operation (a larger gap still
  fails each operation as corrupt state without rewriting it). Only a
  `websocket.PolicyConflict` or a failed initial subscription is terminal.
- A lost fan-out stream, including pub/sub buffer overflow, is now recovered: the
  hub resubscribes with jittered backoff (100 ms to 5 s), closes local sockets with
  status 1013 so clients reconnect and request replay (or keeps them with
  `ClusterConfig.RetainConnectionsOnGap`), and resynchronizes every active presence
  scope. Presence refreshes left the receive loop for a debounced, bounded worker;
  each envelope is decoded once and invalid envelopes are dropped and counted.
- The WebSocket inbound queue default rose from 4 to 64 frames and generated
  TypeScript clients now keep in-flight operations within
  `min(subscriptions, inbound_queue)` and within the exported message rate.
  `malformed` replies carry the request ID when it was decoded, and
  `rate_limited` replies (checked before decoding) when it is among the frame's
  first scalar members, as generated clients send it; clients treat uncorrelated
  error replies as non-fatal.
- WebSocket per-connection rate limiting uses a monotonic token bucket, so NTP
  wall-clock steps no longer disconnect clients.
- A graceful signal stop of a service kernel now returns nil from `App.Run` (exit
  status 0 through `cli.Report`) instead of `context.Canceled` joined with a
  shutdown timeout; executables no longer call `Shutdown` again. An interrupted CLI
  command still reports its cancellation.
- `App.Run` reports a kernel or boot failure once instead of joining it with the
  same failure from shutdown.
- Lifecycle cancellation classification reuses the shared bounded error walker.
- Maintenance admission no longer depends on observability. Every application owns
  one gate (`services.Maintenance()`, `App.Maintenance()`), carried by the runtime
  context through `maintenance.FromContext` and shared with a configured recorder;
  `features.observability.maintenance` now works with observability disabled. HTTP,
  CLI, scheduler and diagnostics readiness consult that gate, falling back to a
  context recorder's gate for manual compositions.
- Readiness probes within one check now run concurrently, each under its own
  timeout, so one slow dependency no longer consumes the whole readiness budget.
  Results keep declaration order and the shared concurrency bound is unchanged.
- File log sinks no longer lose records when retention cleanup or rollover fails.
  A failed cleanup is counted and retried after one minute, doubling up to an
  hour, instead of rescanning and failing every write; a failed rollover keeps
  appending to the current file with the same backoff. Startup cleanup failures
  no longer prevent startup. Only a missing active file that cannot be reopened
  fails a write.
- Destination write failures are counted per sink. File, stdout and syslog sinks
  rewrite a failed record of at most 256 KiB to stderr; the first failure of each
  kind emits one fixed-text stderr notice with a redacted diagnostic and errno,
  never error messages or payloads. Stacks keep delivering to healthy children.
- `observability.Observe` now derives the outcome only from the callback's
  returned error: work that returned `nil` stays `Succeeded` even when its
  context is cancelled or expires afterwards. `tracing.Start` and
  `Recorder.Start` no longer reject an already-cancelled context, so cancelled
  operations keep their span, metrics and `Cancelled` outcome instead of being
  counted as dropped spans.

#### Changed

- `application.AboutCommand` reports a shared or publisher-only realtime
  configuration.
- `Settings.ShutdownTimeout`/`foundation.WithShutdownTimeout` is now one budget
  that starts with shutdown and covers the stop delay, kernel drain and all
  cleanups, which share its remaining deadline; `foundation.DefaultShutdownTimeout`
  is now 25 seconds. Configured assembly rejects budgets where the stop delay plus
  an enabled listener's shutdown grace (plus the WebSocket drain for a dedicated
  realtime listener) leaves no time for cleanup.
- WebSocket queue memory is bounded by actual queued bytes (`MaxQueuedBytes`,
  default 1 MiB per connection; `MaxTotalQueuedBytes`, default 256 MiB per hub)
  instead of a worst-case product, so defaults rose to 10,000 connections per
  process and 256 outbound frames; cluster `MaxConnections` accepts up to 1,048,576
  and defaults to 65,536, and the fan-out buffer defaults to 4,096 messages / 32 MiB.
  Changing cluster `MaxConnections` changes the namespace policy fingerprint: pin
  the previous value (1,024) during a rolling upgrade or use a new namespace.
- WebSocket trusted publication, presence and disconnect operations use a separate
  `Config.MaxOperations` (default 1,024) with a bounded wait and report
  `fault.Overloaded` instead of failing immediately at socket capacity.
- Incoming WebSocket messages reuse the connection's authorization freshness
  window (current auth scope and each subscription's last authorization) instead of
  resolving credentials and re-running channel authorization per frame. Subscribe
  still authorizes freshly; the periodic refresh, now jittered by ±10%, replaces
  the cached state or disconnects.
- The maintenance gate exists even when observability is disabled. The runtime
  context carries it for `maintenance.FromContext`; websocket upgrades and
  operations use it.
- `diagnostics.Runtime` readiness and status report the application gate's mode.
  Schemas whose environment names differ only by a `_FILE` suffix are rejected.
- Retention cleanup after rollover and hourly writes runs in one worker owned by
  the sink, so record writes never scan the log directory. Close stops the
  worker before releasing the file and rotation lock.
- Trace sampling adds `observability.Config.TraceSampleRatio` (application
  `features.observability.trace_sample_ratio`), sampling that fraction of traces
  deterministically from the trace ID so every span and process agrees. Zero
  selects every trace; `SampleTraces = false` still disables sampling.
  `tracing.StartSampled`, `tracing.Sampler` and `tracing.RatioSampler` expose the
  same policy.

#### Added

- Opt-in housekeeping schedule: `features.maintenance.enabled` registers
  leader-only, non-overlapping `foundry.maintenance.<task>` schedules in
  processes running the scheduler kernel for every enabled bounded store with a
  prune API: published outbox rows past retention (30 days), expired
  idempotency outcomes (only while the store's own pruner is disabled, never
  both), audit entries past `retention_days`, archived failed jobs (30 days) and
  read notification inbox records (90 days). Applications add guards, prunable
  models and other stores through `FeatureDeclarations.Pruning` with
  `application.PruneSessions`, `PruneTokens`, `PruneModels` (selections derived
  again at each run from the application clock) and `PruneWith`. Each task
  removes bounded batches (`batch`, `max_batches`, `timeout`, `interval`,
  `retention`, `disabled` per task or under `defaults`), logs committed
  removals and leaves failures to the scheduler's logging and observation;
  Build rejects out-of-bound settings before any resource is acquired.
- Configured HTTP kernels install `database.StickyReadsHandler` as the
  outermost global middleware (`application.StickyReadsMiddlewareID`) when a
  database connection enables its read pool and sets `sticky_read_window`, so
  each request reads its own writes; nothing is added otherwise.
- `foundation.WithStopDelay`/`Settings.StopDelay`: a lame-duck period in which
  readiness fails while listeners keep serving before admission closes.
- `foundation.WithStartupTimeout`/`Settings.StartupTimeout`, and structured
  lifecycle log events for startup, readiness, shutdown, cleanup failures/timeouts
  and completion with redacted diagnostics. The completion record is written
  before `Run`/`Shutdown` return, so an exiting process keeps it.
- `App.RunKernels` runs several service kernels (for example HTTP and a worker) in
  one process; `foundation.WithMaintenance`, `App.Maintenance` and
  `Runtime.Maintenance` expose the application gate.
- `Realtime.Shared` serves WebSocket upgrades from the application HTTP listener
  (`websocket.SharedModule`, `websocket.Route`); `Realtime.Publisher` and
  `Services.RealtimePublisher()` provide a managed publisher for HTTP handlers and
  jobs in processes without a hub.
- `websocket.ExceptConnection` and `Incoming.RelayToOthers` skip live delivery to
  the sender; `Hub.Probe` is an I/O-free readiness check; `websocket.WithLogger`
  logs cluster degradation, stream loss/recovery and terminal faults.
- Hub snapshots report streaming state, gaps, resubscriptions, dropped envelopes,
  operation overloads and queued bytes; diagnostics report cleanup failures.
- Fleet-wide maintenance: `maintenance.State` (down flag, Retry-After, public
  message, bypass secret digest, allowed networks, `[METHOD ]/path[/*]` exemption
  rules), `maintenance.Store`, `Refresh`, `Publish` and `Watch`, and
  `maintenance/cachestore` over any configured cache store (Redis or PostgreSQL for
  several hosts). `maintenance.store`/`poll_interval` apply the shared record at boot
  and poll it; a store outage keeps the last applied state and logs once.
  `application.MaintenanceCommands()` provides `down` (`--retry`, `--message`,
  `--secret`/`--with-secret`, `--allow`, `--except`) and `up`. Paused HTTP responses
  keep the standard error envelope with the operator message and `Retry-After`, and
  are not logged as server failures. Visiting `/<secret>` issues a signed HTTP-only
  bypass cookie valid on every instance until the secret changes; only the secret's
  SHA-256 digest is stored. `maintenance.exempt`/`allow` add configured exemptions
  beyond exact GET/HEAD `MaintenanceReadPaths`. Draining still rejects everything.
- CLI commands declared with `Command.AllowDuringMaintenance()`, or invoked with the
  leading `--during-maintenance` flag, run while maintenance is paused (never while
  draining). `cli.FlagsWithArgs`/`cli.ExactArgs` bind typed positional arguments;
  `cli.Confirm`/`cli.ConfirmInProduction` require an interactive `y`/`yes` unless
  forced; `cli.WriteTable` writes aligned, control-character-safe tables;
  `application.AboutCommand` prints the framework/Go versions, platform, namespace,
  kernels and configured drivers without hosts or credentials.
- Public probes: `http.probes.liveness`/`readiness` mount unauthenticated `/up` and
  `/ready` routes through `diagnostics.PublicProbe`, returning only a status body
  (liveness performs no dependency checks; readiness reuses diagnostics readiness).
  Probe paths stay reachable while paused. Authenticated diagnostics are unchanged.
- Opt-in profiling: `diagnostics.Profile` serves bounded `runtime/pprof` heap,
  goroutine, allocs, block, mutex, threadcreate, CPU and trace captures through an
  authenticated diagnostics route when `diagnostics.Config.Profiling` is set, one
  capture at a time, without registering on `http.DefaultServeMux`.
- `health/checks` adds read-only disk (`checks.Disk`) and mailer admission
  (`checks.Mailer`) probes; configured assembly adds the realtime hub probe with
  `configured_connections` and disk/mailer probes with
  `features.health.configured_storage`/`configured_mail`.
- Configuration: `NAME_FILE` environment variables read a value from a bounded
  regular file (one trailing newline removed; setting both is an error), and with
  `Inputs.Environ` (e.g. `os.Environ`) per-entry variables such as
  `APP__SERVICES__DATABASE__CONNECTIONS__MAIN__PRIMARY__PASSWORD` override one field
  of one named connection, merging into the supplied collection and decoding
  through its generated element schema.
- `Sink.Stats()` and `ChannelSet.Stats()` report typed per-channel delivery
  counters (records, failures, stderr fallbacks, dropped, queued, rotation and
  retention failures) for metrics.
- Optional asynchronous sinks (`sink.async.enabled`, bounded `queue` and
  `max_bytes`) write through one owned writer, drop and count the newest record
  with `fault.Overloaded` when full instead of blocking, and drain on Close.
- A `syslog` sink driver (macOS/Linux) with udp/tcp/unix/local daemon, tag and
  facility settings maps record levels to syslog severities.
- Custom `slog.Handler` channels through `application.WithLogHandler` and
  `logging.WithHandler`, with a deployment-selected minimum level via the
  `custom` driver and strict binding validation.
- `logging.WithAttrs` attaches bounded, redacted request-scoped fields that JSON
  loggers emit under a reserved `context` group; `logging.ContextFields` snapshots
  them as bounded JSON for job payloads and restores them in handlers.
- Prometheus exposition (`Recorder.WritePrometheus`, served by the authenticated
  diagnostics metrics endpoint) now includes Go runtime metrics read without
  stopping the world, process start/uptime metrics, CPU seconds and descriptor
  limits on Unix, and open descriptors/resident memory on Linux.
- Typed metric collectors: `Recorder.RegisterCollector(name, collector)` with
  validated/escaped `MetricWriter.Gauge`/`Counter` samples and `Label` values,
  per-scrape callback isolation, bounded collectors/samples/labels and a
  `foundry_collector_failures_total` counter. Configured applications register
  database pool, Redis pool, log channel (`foundry_log_*{channel}` delivery,
  fallback, drop, rotation and retention counters) and realtime hub collectors
  automatically when observability is enabled.
- `TraceBatchExporter`/`Config.TraceBatchExporters`/`TraceBatchSize` export queued
  spans in bounded batches without waiting to fill them, and
  `observability.NewOTLPExporter` posts them as OTLP/HTTP JSON using only the
  standard library: explicit redacted headers, no redirects, one attempt per
  batch, no payloads or vendor state. Applications add it with
  `application.WithTraceBatchExporter`.
- `observability.LogReporter` logs each failed operation once as a structured
  record with the redacted diagnostic and correlation IDs, suppressing duplicate
  fingerprints within a window (reporting the suppressed count afterwards), with
  bounded fingerprint retention and `DontReportFaults`/`DontReportStatuses`/
  `DontReportOutcomes` filters. Configured applications enable it with
  `features.observability.error_log.enabled`.

#### Performance

- WebSocket publication routing, presence notification, subject quotas and
  subject disconnects use subscription and subject indexes instead of scanning
  every connection; counters are atomic and queued-byte accounting no longer takes
  the hub lock.
- Each WebSocket connection uses one maintenance timer (pings, authorization
  refresh, lease renewal) and a plain token bucket instead of separate tickers and
  a rate-limit store; request, publication and cluster envelopes are decoded in one
  strict pass; framework publication steps and cluster receive no longer spawn an
  isolation goroutine per message.
- Redis WebSocket lease renewal touches only the connection's own entries instead
  of loading every presence member, shared metadata is rewritten only when it
  changes or ages (an unchanged presence read no longer advances the revision),
  and history appends are skipped for channels without replay. Inbound frames
  are rate-limited before they are decoded.
- The observation recorder no longer serializes every span on one mutex: span
  admission uses an atomic counter, metric series live in hash-selected shards
  with atomic counters, the recent ring locks individual slots, and snapshots
  sort after releasing their locks. Trace/span IDs come from pooled ChaCha8
  streams seeded from the operating system's cryptographic source rather than a
  system call per ID. On an Apple M4 Max the parallel span benchmark measured
  about 430/195/295/505 ns per span at 1/4/8/16 CPUs versus 605/755/1040/1190 ns
  before.

### Validation, localization, reporting, settings and audit

#### Fixed

- Model-content translations and UI catalogs now share one parent-locale rule,
  `i18n.LocaleSet.Match`: `Resolve` tries the requested locale, its supported
  regional parents (`en-GB` → `en`, `zh-Hant-TW` → `zh-Hant`), then the
  default, then the remaining supported locales. As in CLDR, a script subtag
  directly after the language ends the chain, so `zh-Hant` never falls back to
  `zh` nor `sr-Latn` to `sr`, which may use another writing system. UI lookup
  tries the requested locale, its supported parents, then
  `CatalogOptions.Fallback`, and still never an unrelated sibling.
  `LocaleSet.Fallbacks` (also used by localized attachments) gains the same
  parent step.
- `translations` `Load` pages through translation rows with keyset pages of
  4,096 rows in the same snapshot, so batches of owners × locales beyond one page
  load completely instead of failing. Rows remain bounded by owners × supported
  locales and text by `MaxBatchBytes`.
- `i18n.Load` ignores dot entries (`.DS_Store`, `.git`, `.gitkeep`) at every level
  and regular files without a `.json` suffix. Root `.json` files, nested
  directories and symlinks still fail. Every catalog, declaration and argument
  error names its locale, file, key and parameter where known, with a fixed
  reason and bounded ASCII quoting; template text, JSON values and argument
  values are never included. A duplicate key names the file that first defined it.

- Large audited values no longer fail or roll back the business write. A value
  above the configurable `audit.Config.MaxValueBytes` (default 64 KiB) is stored
  as a `record.Oversized` marker with its byte size and SHA-256 digest; JSON is
  digested only after sensitive keys are redacted. When a whole record would
  still exceed its representation bound, the largest values are digested until
  it fits. Reading a digested value returns `fault.Missing`, never a fabricated
  value.
- Audit history written in one transaction keeps its actual order. Rows gain a
  database-assigned insertion `sequence`; history is ordered by it instead of the
  shared transaction timestamp and a random ID tiebreak. The new
  `000002_add_history_keys` migration backfills existing rows in their previous
  `(created_at, id)` order.
- Extending sensitive-name redaction no longer invalidates stored history. Every
  row records the redaction policy that wrote it (`record.Redaction`), and reads
  validate model snapshots and domain documents under that policy. Values that
  the current policy treats as sensitive are then masked on read, so an older
  row no longer returns an `otp`, `card_number` or `session` value, or such JSON
  keys: sensitive columns read as redacted, disclosed JSON with a newly
  sensitive key is redacted completely, and already redacted JSON also redacts
  the new keys. Masked model entries stay valid under their capturing policy;
  a masked domain document is redacted and reports `CurrentRedaction`.

- Datatable `like` filters are disabled until a declaration calls
  `FilterSource.AllowLike()`, matching the documented contract; client patterns
  can no longer reach text columns that only declared literal search.
- Negated datatable filters mean "not true": `ne` and `not_in` on nullable
  columns and `not` groups (pushed down to each comparison) now include rows
  whose operand is NULL instead of silently dropping them. NULL tests negate
  exactly and double negation restores the original filter.
- One awkward value no longer fails a datatable export: invalid UTF-8 becomes
  U+FFFD, CSV carries control characters literally, XLSX escapes C0 controls
  and U+FFFE/U+FFFF as `_xHHHH_`, and cells above `MaxCellBytes` or the 32,767
  UTF-16 unit spreadsheet limit are truncated with an explicit `…[truncated]`
  marker. `MaxCellBytes` must now be at least 64.
- Datatable downloads send the artifact SHA-256 as a strong `ETag` plus
  `Last-Modified`, so a Range resume with `If-Range` receives the complete new
  file when a regenerated report differs instead of splicing two runs.
- Datatable downloads no longer end as a 503 while generation keeps an export
  slot, a read transaction and a temporary file until `ExportTimeout`.
  Generation and transfer run under the request's single deadline: declare the
  download route with `.WithTimeout(manager.DownloadTimeout())`
  (`Config.DownloadTimeout()`, twice `ExportTimeout`, 20 minutes by default).
  When the request ends through its deadline, a client disconnect or shutdown,
  generation stops and promptly releases its slot, transaction and file.
  Completed artifact reads no longer end with the generation lease.
- `datatable.Define` rejects searchable columns that span the WHERE and HAVING
  phases instead of failing every search request at runtime.

- Model extension owners can declare a stable persisted identity with
  `extensions.DefineOwnerWith(name, source, extensions.OwnerOptions{StorageModel: "users"})`.
  The owner scope, row keys and attachment object paths then depend on the
  declared owner identity instead of the current table name, so renaming an owner
  table no longer hides its metadata, translations and attachments; identities
  stored under the old table decode through the current key codec. The default
  remains the table name, which keeps every existing scope unchanged. Rows already
  hidden by an undeclared rename are recovered by declaring the old table in
  `OwnerOptions.PreviousModels` and running `metadata rescope` /
  `translations rescope` (`InspectStale`/`Rescope`), which verify each row, adopt
  only rows whose recorded scope and identity name a declared model, skip rows
  whose subject no longer exists, move rows in bounded locked pages only with
  `--apply`, and never overwrite an existing current-scope row; skipped rows are
  reported as `undeclared`, `missing` or `conflict`. Natural-key cleanup after bulk deletes is documented.
- An incompatible stored setting version no longer boots successfully and then
  fails every `Get`. Keys declare conversions with `settings.UpgradeFrom` in
  `RegistrationWith(settings.Options[V]{Upgrades: ...})`; reads convert older rows
  in memory, and `settings.Reconcile` persists upgrades at startup or fails with
  `fault.Conflict`, naming each incompatible setting without writing anything.
- Setting presentation no longer drifts from declarations. A presentation written
  from a declaration is refreshed by `Ensure` and `Reconcile`; `Configure` takes
  explicit ownership (`Record.Configured`) and `ResetPresentation` hands it back.
  The `000002_add_presentation_ownership` migration treats existing rows as
  configured, so no stored presentation changes without an explicit reset.
- Settings listings no longer fail above 4 MiB. `settings.ListPage` returns keyset
  pages that end early at the byte budget; `List` reads consecutive pages up to
  `MaxLoadBytes` (64 MiB); `Groups` reads presentation columns only.
- At most one default country can exist: the `000002_single_default_country`
  migration adds a partial unique index and refuses to guess when existing data
  has several defaults. `countries.Default` and `countries.SetDefault` read and
  atomically move the default.

#### Changed

- Updates, soft deletions and restorations now audit only fields the write
  assigned or changed, plus the subject key; unchanged columns are neither
  encoded nor stored. Creation and deletion keep complete snapshots. Generated
  models call the new `record.Capture`; previously generated adapters still
  compile and receive the same filtering.
- Sensitive-name redaction (policy 2) splits letter/digit boundaries, ignores
  digit suffixes and simple plurals, recognizes joined names such as
  `accesstoken`, and adds passphrase, OTP, PIN, CVV/CVC, SSN, card number,
  cookie, session and recovery-code conventions. Short abbreviations match whole
  words only.

- Datatable export capacity has two levels: `MaxExports` bounds concurrent
  generation and is released when the artifact is complete; the new
  `MaxArtifacts` (default 16, at least `MaxExports`) bounds completed artifacts
  still open for delivery. Exhausted capacity waits briefly and then reports
  `fault.Overloaded` (HTTP 503) instead of `fault.Conflict`.
- `Manager.Close` closes completed artifacts that are still open (their reads
  report `fault.Closed`, their files are removed) instead of waiting for their
  owners, so module shutdown waits only for callbacks that use borrowed
  providers. Export-job delivery contexts end at manager shutdown and still
  reject closing their own manager as a cycle.
- The default datatable `MaxOffset` is 10,000 rows instead of 1,000,000.
- XLSX exports write integers and decimals with at most 15 significant digits,
  floats, booleans, dates and date-times as typed spreadsheet cells with ISO
  number formats; date-times use the export's presentation time zone. Longer
  integers (such as 16-digit identifiers) and decimals, enumerations and
  `FormatWith` output remain exact text, so a spreadsheet never rounds them.

- The model extension store admits 64 concurrent operations by default (was 32).
  Settings, metadata and translation bursts during database latency queue for a
  bounded wait before `fault.Overloaded` instead of failing.

- `ExistsAll` now reports each missing value at its index path with the
  collection's label, instead of one issue at the collection path. Valid lists
  still cost one batched observation; rejected lists are bisected with bounded
  extra observations. The `validation.exists_all` English text is now
  "{{attribute}} contains an invalid selection."
- Rule trees without application callbacks run inline instead of in a goroutine
  per `Check`. Panics in selectors and value methods remain internal failures;
  `runtime.Goexit` in those inline calls now ends the caller like any Go call.
  Trees containing `Custom`, `Dynamic`, `Hook`, lookups, `Provide` or image
  measurement still run in one owned goroutine that contains Goexit.

#### Added

- `decimal.Decimal` adds explicit rounding: `Round(scale, mode)` and
  `Div(divisor, scale, mode)` with `HalfUp`, `HalfEven`, `Down`, `Up`, `Floor` and
  `Ceiling` modes (the zero mode is invalid), plus `Sign`, `Neg`, `Abs`,
  `decimal.Min`/`Max`/`Sum`, exact `decimal.Scaled(coefficient, scale)` and
  `Fixed(scale)` presentation, which fails instead of rounding. Division by zero
  and results beyond `MaxDigits` fail.
- The new `decimal/money` package pairs exact amounts with ISO 4217
  `money.Currency` codes and minor units. Constructors never round implicitly;
  arithmetic requires one currency; `Multiply` names its rounding mode;
  `Allocate`/`Split` never create or lose a minor unit. JSON is a strict
  `{"amount":"12.30","currency":"USD"}` object.
- The new `i18n/numberformat` package formats exact decimals, fixed-scale values,
  percentages and money for a locale with CLDR digits, separators, grouping
  (including Indian grouping), signs, percent patterns and currency symbols from
  `golang.org/x/text`, without floating-point conversion. Currency placement
  follows a documented per-language table and can be overridden.
- The new `str` package adds rune-safe `Slug`, `Limit`, `Truncate` and `Mask`,
  English `Plural`/`Singular`/`Pluralize` and IEC `HumanFileSize`.
- `collection` adds `Chunk` (owned, capacity-capped chunks), `Unique`, stable
  key-based `SortBy`/`SortByDesc`, `MinBy`/`MaxBy`, `CountBy`, `Sum`/`SumBy` and
  float64 `Average`/`AverageBy`.

- `i18n.LocaleResolver[S]` selects a locale for a typed subject (HTTP request,
  user, notification recipient) from ordered steps — `ContextLocale`, a named
  stored `Preferred` lookup and `AcceptLanguage` — then the default, and reports
  the selecting `PreferenceSource`. Unsupported stored locales fall back to a
  supported parent or defer; a malformed stored value such as `en_US` is no
  preference and is reported in `Resolution.Ignored` instead of failing every
  request; lookup failures, contained panics and cancellation return errors
  instead of silently choosing the default. `WithResolvedLocale`
  records the selection on the context. `LocaleSet.MatchTag` and
  `LocaleSet.MatchAcceptLanguage` expose the shared matching rules.
- The `000002_index_translation_values` translation migration adds a hash index on
  translation values for `Matching` exact lookups, including 64 KiB values.

- Keyset audit reads: `audit.ModelTimeline`, `Action.Timeline` and
  `audit.ActionTimelineFor`, plus payload-free `audit.Activity` timelines by
  subject, model actor, system identity and correlation
  (`SubjectActivity`, `ActorActivity`, `SystemActivity`, `CorrelationActivity`),
  backed by indexed, database-generated lookup keys. Records expose `Sequence`,
  `Correlation` and `Route`.
- `audit.WithCorrelation`/`audit.NewCorrelation` group the rows of one logical
  operation; rows otherwise correlate by attribution request ID.
- `attribution.Route` carries the matched request method and route name for the
  current request; audit rows store it. Raw URLs and path values are never stored.
- `Scope.PruneRetention`/`Scope.PruneBefore` prune in bounded per-transaction
  batches, and `application.AuditCommand()` declares the explicit
  `audit prune` operator command. It only counts matching entries unless
  `--apply` is given and rejects a `--before` cutoff later than now;
  `Scope.CountBefore` and `Scope.RetentionCutoff` expose the same count and
  cutoff.

- `ExportOptions.ByteOrderMark` prefixes CSV exports with a UTF-8 byte-order
  mark for spreadsheet programs that guess legacy encodings.
- `Table.SimpleQuery` returns a `query.SimplePage` from one lookahead row query
  without counting, for sources where a total is not needed.
- The `datatable/importer` package streams CSV and XLSX uploads into typed row
  structs: declared heading-to-field columns with scalar codecs, per-row
  validation rules, row-numbered failure reports, chunked handler calls and
  bounds on rows, columns, cells, records, input, decompressed XML (128 MiB by
  default), every XML token (text, attribute, comment, CDATA and processing
  instruction, whatever `<` or `>` they contain), shared strings and ZIP
  directory size; document type declarations are rejected. XLSX support covers
  shared, rich and inline strings, formula results, booleans and serial dates
  in a declared zone. A stored number that 15 significant digits cannot
  represent, such as a 16-digit identifier, is a `type` issue in every
  non-float column instead of a silently rounded value, float columns receive
  the stored double exactly, and rows of only error cells are reported as
  failures rather than skipped as blank.

- Settings keys can opt into a per-process, manager-owned read cache with
  `RegistrationWith(settings.Options[V]{Cache: ttl})` (at most one hour). Hot
  `Get`/`GetOr`/`Find`/`Load` calls perform no query; writes through the manager
  invalidate before, after and, for joined transactions, after commit. Other
  processes observe a change within the TTL; `Manager.Invalidate` drops entries.
- `settings.Load(ctx, manager, keys...)` and `settings.LoadGroup(ctx, manager, group)`
  read several typed settings with at most one query; `Key.From`/`FromOr` decode
  them from the batch without I/O.
- `model.Identity.WithModelName`, `extensions.Registry.AdoptSubject`,
  `Registry.DeclaresModel`/`DeclaresScope`, `Owner.RecordedModels`,
  `extensions.OwnerOptions.PreviousModels` and `extensions.Store.Clock` support
  the owner identity and cache features. `datatable.Config.DownloadTimeout` and
  `Manager.DownloadTimeout` give the download route deadline.

- Validation rules can be parameterized at check time. A typed `validation.Slot`
  is filled per check by `validation.Provide` from the context and the input at
  its level, such as an HTTP path key; `slot.Value(ctx)` fails rather than
  returning a zero value outside its provider, and `validation.Requires` makes
  endpoint registration reject a slot reader without one.
  `databasevalidation.UniqueIgnoring` excludes the row being updated, and
  `databasevalidation.Scoped` derives a lookup's model scope (for example a
  tenant filter) at every check, so handlers no longer rebuild rules per request.
- `ExistsEach`/`UniqueEach` validate one selected field of every object in a list
  with batched observations and report at element paths such as
  `/items/3/product_id`; `UniqueAll` checks scalar lists. `databasevalidation`
  provides typed adapters, `databasevalidation.Lookup` exposes the typed lookup,
  and `query.ValueLookup.AnyExist` adds batched `IN` observations.
- Relative temporal rules `AfterNow`, `AfterOrEqualNow`, `BeforeNow`,
  `BeforeOrEqualNow`, `AfterToday`, `AfterOrEqualToday`, `BeforeToday` and
  `BeforeOrEqualToday` read an injected `temporal.Service` clock at every check,
  compare "today" in its timezone and have their own message keys. A zero
  `temporal.Service` is an invalid declaration, never a silent host clock in UTC.
- Decimal field comparisons (`DecimalGreaterThan` and siblings),
  `DecimalMaxPlaces`, exact `DecimalMultipleOf`, map `EachKey`/`EachValue` with
  deterministic entry paths, Go-layout `DateFormat`, `DistinctIgnoringCase`,
  image `Dimensions` (with `validation/imaging` inspecting uploads through
  `imaging.Inspect`), `Hook` reports that add issues at arbitrary relative paths,
  and `Dynamic` rules whose literal or typed translated message is chosen at
  check time.

#### Performance

- `decimal.Decimal.Cmp` compares canonical digits directly and no longer
  allocates `big.Int` values.
- Enum descriptors validate once per `Describe` result, so retained descriptors
  no longer repeat JSON checks on every `LabelKey`, `Label`, `LabelDefinitions` or
  `Definition` call. A validation interrupted by a panicking custom marshaler stays
  invalid instead of being cached as success.
- `sanitize.StripTags` reuses one immutable empty-allowlist policy instead of
  building a bluemonday policy per call.

- `WithLocale` and `SnapshotLocales` read the framework's `LocaleSet` and
  `*Catalog` directly instead of starting an isolation goroutine per call
  (about 530 ns/9 allocations to 50 ns/2 allocations per request); application
  `LocaleCatalog` implementations remain isolated.
- Catalogs parse plural language tags and lookup chains once at construction.
  `PreparedMessage.Format` checks the catalog signature without copying and
  renders its already validated arguments; `WithText` shares the immutable
  definition and fallback. The validation-message path (label substitution and
  rendering) fell from about 1.6 µs/13 allocations to 0.3 µs/4 allocations, and
  `Catalog.FormatDynamic` from 5 allocations to 1.
- Typed `message.Message` resolves its signature and per-parameter wire metadata
  once at definition instead of on every `Format`.
- Translation `Set` writes all assignments with one set-based
  `INSERT ... ON CONFLICT`; `Clear`, `DeleteAll` and `Cleanup` use one set-based
  `DELETE` instead of one statement per row. Existing-row checks and `Matching`
  select ownership columns only, never translation text.

- Audit entries are validated and decoded once when built or read instead of on
  every `Validate`, `Payload`, `RestoreModel` and `Inspect` call, and stored
  snapshots no longer re-parse each value as a separate JSON document.
- Subject history uses a bounded btree lookup key with keyset paging instead of
  a hash index on the whole subject document.

- Datatable counts omit the table's `ORDER BY`.
- Exports no longer JSON-encode every row just to measure it; the formatted
  cells are bounded by `MaxRowBytes` instead. Output is buffered before the
  file, and XLSX rows are encoded into one reused buffer and buffered before
  the compressor instead of many small formatted writes.

- Valid input no longer allocates JSON Pointer paths or issue storage, and
  `Parallel` branches no longer start a second goroutine each. A valid nested
  field/optional/collection check allocates only its execution state.

### Generation, contracts, TypeScript and testing

#### Fixed

- Recursive generation skips cgo packages and platform-only packages that contain
  no Foundry declarations instead of failing the whole run. A cgo package with
  declarations still fails, naming its source file; declarations in a file
  excluded by the host's build constraints fail with an actionable error instead
  of having their owned output deleted as obsolete.
- Generated file headers name the declaration's source file without a line
  number (`// Source: models.go.`), so adding a line above a declaration no
  longer rewrites every generated file below it or fails `generate --check`.
- Enum discovery counts only exported constants declared as values of the enum
  type. `const DefaultStatus = StatusActive` (an alias of a case) and constants
  marked `//foundry:ignore` (on the constant or its const group) no longer
  become duplicate wire values; an unexported value such as a `statusCount`
  sentinel must be marked `//foundry:ignore` or exported (see below).
- Generator diagnostics use module-relative paths (`models/user.go:12:6`) instead
  of bare basenames. `generate --check` lists each stale file with its reason:
  content, comments, formatting, managed field notes or ownership manifest.
- Generated helpers of models, projections, paths, queries, multipart forms and
  DTOs are checked against handwritten declarations and against each other; a
  collision reports both source positions instead of a later "redeclared" error.
- Generation honors vendor mode when the module keeps `vendor/modules.txt`
  instead of forcing `-mod=readonly`.
- `testkit/http` requests are bounded by `DefaultTimeout` and accept
  `WithTimeout` and `WithHeaders`.

- Generation no longer skips declaration checking for files that use the spaced
  directive form (`// foundry:model`), which directive parsing accepts. Such a
  package previously failed with a misleading "Foundry declarations require an
  exported defined type"; build-constraint and cgo detection use the same check.
- An unexported typed constant with its own value is no longer silently dropped
  from an enum's cases after regeneration. Generation fails at its position and
  asks to export it or mark it `//foundry:ignore`; `docs/compatibility.md`
  records the change.
- `testkit/http.WithHeaders` replaces an inherited header instead of adding a
  second value, and `ActingAsSession` replaces only the session pair in a single
  `Cookie` header. Re-authenticating an already-authenticated test client no
  longer sends duplicate credentials that the framework rejects with 401.
- `testkit/factory` runs `AfterCreating` hooks in the same transaction as the
  insert (a savepoint inside the caller's transaction). A failing or panicking
  hook now rolls back its model and, for `CreateMany`, the whole batch, even
  with a pool writer, as the `CreateMany` documentation states.

#### Changed

- `foundry generate` no longer rewrites handwritten model files. Managed "Foundry
  field behavior (generated)" notes are opt-in with `foundry generate
  --field-docs`; existing notes are left intact without it. The repository's own
  `make generate` opts in.
- `foundry generate` and `foundry doctor` compare the tool's framework module
  version (from build information) with the version the consumer's `go.mod`
  selects. A verified mismatch fails generation and the doctor `tool-version`
  check; development builds and local replacements are reported as unverifiable.
  `doctor` also prints the tool's framework module version next to the plugin API
  version. `plugin.FrameworkVersion` remains the declared plugin API contract.
- TypeScript clients decode server output tolerantly by default: responses, error
  envelopes, server events and presence ignore unknown object properties, surface
  unknown enum values as `UnknownEnumValue` (and omit map entries keyed by them)
  instead of failing. `ClientOptions.strictResponses` and
  `RealtimeOptions.strictEvents` restore strict decoding; requests and published
  events stay strict. Received types (`XReceived`, `ReceivedContractTypes`,
  `decodeReceived`) admit `UnknownEnumValue`, and TypeScript requires narrowing
  before such a value is sent back.
- Generated TypeScript and OpenAPI schema names are readable: the Go type's own
  name with generic arguments (`Page_Invoice`, `List_Invoice`), qualified with
  trailing package path elements only on a collision or when it would shadow a
  declaration of the generated module (`Billing_Invoice`, `Api_Map`), with a
  digest suffix only as a last resort. Names no longer change when a package
  moves; select types through `ContractTypes[...]` by identity to be immune to
  renames caused by a new same-named type.
- The TypeScript module parses its embedded manifest lazily on first use rather
  than at import, and the per-object known-property set is built once per schema
  instead of per decoded object. Client artifacts may be up to 48 MiB, enough for
  a module embedding the largest accepted 16 MiB manifest.
- Generated DTO JSON/message descriptors, validation field sets, path, query and
  multipart descriptors, enum descriptors and configuration keys are built once
  per process (`sync.OnceValue`) instead of recompiling schemas on every call.

#### Added

- `//foundry:dto role=response` declares a response-only DTO; its codec and schema
  are unchanged and no request `ValidationFields` are generated.
- `value.List[T]`, an ordinary slice type whose JSON is never null: nil encodes as
  `[]`, decoding rejects `null`, and generated schemas, OpenAPI and TypeScript
  describe a non-nullable array.
- Route and endpoint documentation: `WithDocumentation(http.RouteDocumentation{
  Summary, Description, Tags, Deprecated})` is exported in the manifest, as
  OpenAPI `summary`/`description`/`tags`/`deprecated` (with a top-level tag list)
  and as TSDoc on the TypeScript `API`. `WithBodyExample` and
  `WithResponseExample` take typed values, encode them through the endpoint's own
  contracts at declaration and publish them as OpenAPI examples.
  `openapi.Options.Servers` adds validated server entries.
- `typescript.ExportCommand` declares an application CLI command that builds the
  client contract from the application's own registries and publishes the SDK,
  manifest and OpenAPI (`--dir`, `--prefix`, `--check`), replacing a hand-written
  `manifest.Build` export program.
- `foundry make` scaffolds `endpoint` (request/response DTOs, their generated
  codecs, typed route, endpoint and handler stub), `enum --cases`, `event`,
  `listener --event`, `policy --subject --resource` (denies until implemented),
  `middleware`, `rule` and `notification` (payload DTO, codec and definition), and
  `make migration --create <table>` starts from a reviewed `CREATE TABLE`.
- `testkit/http` assertions: `AssertJSONPath` (JSON Pointer, typed expected
  value), `AssertValidationErrors`, `AssertHeader`, `AssertCookie`,
  `AssertRedirect`, `AssertNoContent`; `ActingAsToken` and `ActingAsSession`
  issue real credentials through the configured token/session bindings.
- `testkit/dbassert`: `AssertExists`, `AssertMissing`, `AssertCount` and
  `AssertSoftDeleted` over typed generated queries.
- `testkit/factory`: per-call overrides (`DraftWith`, `CreateWith`),
  `AfterCreating` hooks, `CreateFor`/`CreateHas` relationships and
  `NewFaker(seed)`, a deterministic standard-library generator of fictional
  names, emails, words, sentences, numbers and times.

#### Performance

- Generation lists the selected packages once without compiling them and requests
  compiled export data only for dependencies outside the selection, reuses the
  recovery walk of the source tree, skips `node_modules`, `vendor`, dot/underscore
  directories and `go.mod` `ignore` entries, and analyzes independent packages
  concurrently with bounded workers while reporting errors in dependency order.
  A warm `generate --recursive --check` of the consumer fixture (134 packages,
  200 generated files, isolated copies, five alternating runs on this
  workstation) took 1.07–1.08 s before and 0.59–0.65 s after.

### Earlier unreleased changes

- Outbox publishers normalize their own SQL timestamps to microseconds, including
  empty eligibility polls and successful completion. Retry deadlines round up
  after adding the full delay to the original clock sample, preventing early
  retries with nanosecond clocks or fractional-microsecond delays. Generic clocks,
  temporal values and strict caller-value SQL codecs retain their contracts.

- Workers log safe structured failure metadata through the configured logger by
  default. Typed `application.JobWith` adds middleware/admission to ordinary
  assembly. Failed-job commands inspect metadata and explicitly retry independent
  failures using a saved concurrency token. Memory/Redis retries retain job IDs,
  envelopes and bounded history, deduplicate repeated requests, and preserve
  custom backend compatibility through the optional `jobs.RetryBackend` interface.
  Lease loss now stops other reservation loops immediately while retaining
  ownership of handlers that are still draining after cancellation.

- Typed pagination now composes with concrete guard bindings through
  `pagination.Authenticated` for numbered, simple and cursor reads. Scope,
  permission and request authorization retain the HTTP lifecycle; page completion,
  links, errors and exported security reuse their existing owners.

- Private configured consumer packages now include the localization declarations
  and catalog assets required by their configured translation tests.

- Browser validation now retains its English fallback for plural arguments with
  more than 20 fractional digits, avoiding incorrect forms caused by JavaScript
  plural rounding. Exact Go plural selection remains unchanged.

- Named database validation now has explicit consumer guidance and PostgreSQL
  coverage for concurrent built-in/custom checks, selected-connection failures,
  cancellation and pool reuse. Prepared translation recipes also have fuzz
  coverage for serialization, bounded rendering and literal fallbacks.

- Validation messages now share typed recipes, English fallbacks, field/comparison
  labels and plural bounds. Configured locale-enabled HTTP applications render
  request-locale messages automatically, including decoder diagnostics, without
  changing response codes or paths. Typed `WithTranslation`, literal overrides,
  explicit `Errors.Localize` and generated client presentation are supported.

- Validation adds common text, identifier, numeric, consent, comparison,
  collection and password-strength rules, including redacted password inputs.
  `Parallel` defaults to four concurrent branches with shared work limits,
  ordered diagnostics and owned cancellation. Typed model `ExistsAll` batches
  scoped database observations without per-item round trips. Existing sequential
  rules and database constraint/authorization responsibilities are preserved.

- Application `TimeZone` defaults to UTC and binds `s.Time()` date helpers,
  `s.Calendar()` schedules, log timestamps/daily rollover and export presentation.
  Typed TOML/environment/override settings and per-service overrides are supported.
  IANA timezone data has an embedded fallback. Calendar helpers preserve strict
  DST errors; database instants and temporal JSON remain UTC.

- File log sinks now rotate automatically on a new configured-zone day or before exceeding
  20 MiB, retaining at most 14 archives for up to 14 days. Typed rotation settings
  support TOML, environment inputs and generated overrides; an explicit disable
  restores externally managed append-only behavior. macOS/Linux file locks reject
  competing rotation owners. Startup/rollover/hourly-on-write cleanup only removes
  recognized archives. The application default remains INFO JSON on stderr.

- Team adoption now documents dependency installation, a module-pinned CLI,
  generation, explicit migrations and application CI. The independent consumer
  pins `go tool foundry` to its runtime dependency and checks real doctor/generation
  commands. Empty-project instructions include the required Go package initialization.
  Stale pending notices now link to delivered acceptance evidence.

- Security hardening adds a shared `no-store` default for cookie authentication,
  optional routes and failures; typed outbound destination policies enforce
  address-checked direct connections; inbound Standard Webhooks/Stripe verification
  preserves signed bytes and typed account/delivery identity before idempotency.
  PostgreSQL migrations can explicitly run nontransactional statements with durable
  checkpoints and locked reconciliation. Existing transactional checksums remain
  compatible. Repository CI/security gates and private-reporting policy are added.
  Final verification and re-audit corrections are accepted; see the
  acceptance report and
  [continuation](https://github.com/weiloon1234/Foundry-Go/blob/54a1ad8f/blueprint/security-hardening/README.md).

- Database cursor codecs and custom model transactors use bounded error inspection.
  Unreadable transaction outcomes retain fully hydrated reconciliation candidates
  without returning a successful write or changing cursor failures into input errors.

- Authentication bounds password-lockout, recovery-issuer and MFA rejection error
  inspection. Cyclic failures release operation capacity, grant no authority and
  preserve recovery codes; admitted recovery requests keep their uniform response.

- Module review: entry-point docs now lead with configured application bootstrap
  and the integrated typed API workflow. Named/default selection errors identify
  the generated setting path without formatting configured values. Error classification
  bounds cyclic/deep/wide chains so observation spans and CLI reporting can finish.
  Outbox publication reuses bounded, isolated inspection and retains retries when
  an error cannot be safely classified. Database callback inspection also rejects
  unbounded graphs before adapter classification so rollback can release its pool.
  Pub/sub cancellation inspection uses the same bounds so failed streams can close.
  TypeScript export/runtime now support valid explicit map schemas without a key
  constraint, retaining their concrete value types and wire bounds.
  Scheduler completion also bounds handler/hook error traversal so capacity and
  overlap leases are released after a cyclic failure. Post-verification audit also
  bounds outbox shutdown/observer errors and scheduler lease-error inspection,
  preserving committed publication and releasing scheduler capacity.
  Worker admission, handler and backend error searches are bounded too, preserving
  retry budgets, reached permanent markers and draining shutdown.
  Email classification also bounds error traversal, preserving conservative retry
  decisions and releasing send capacity after cyclic driver/attachment failures.
  Notification recipient inspection has the same bounds; failed lookups retain
  retryable channel state without rendering or submitting.
  Attachment cleanup and transaction outcome inspection are bounded, preserving
  published replacements, pending cleanup and unknown transaction outcomes.
  Storage outcome inspection is bounded and performed once, preserving reached
  mutation outcomes and cleanup references through late cancellation. Adapter and
  HTTP download inspection is bounded too; malformed upload errors still run
  multipart abort cleanup.
  WebSocket error classification is bounded as well, so cyclic handler, room codec
  and cluster adapter failures cannot trap connection or shutdown ownership.
  HTTP response, authentication and retry searches also use bounded inspection;
  unknown cyclic failures become safe internal errors without retaining requests.
  Cursor and custom asset searches are bounded; asset classification also owns
  panic/Goexit. Compression and ETag diagnostics no longer format custom I/O errors.
  Stale pre-acceptance guide notices now link to the authoritative roadmap.
  The complete module review, post-verification audit fixes, final native gate,
  affected races, typed consumers/clients/editor checks, fuzzing and private
  package/security review passed; see the review record.

- T07 source batch adds an integrated public consumer for nested authenticated
  PATCH, generic/tagged responses, typed pagination, shared input rules and
  transaction-bound submissions with duplicate-safe named receiving effects.
  Native full verification, PostgreSQL/races, strict clients, packaged consumers,
  compiler/editor checks, fuzzing and the complete final audit passed. Audit
  fixes preserve named generic byte-slice base64 schemas, count TypeScript object
  names in JSON node limits and invalidate child acceptance on `.mjs` changes.
  Shared fixture authentication and generated draft presence remove duplication.

- T06 adds typed transaction-bound inbound idempotency, exact HTTP
  outcome capture, current authorization on replay, bounded PostgreSQL admission,
  explicit retention maintenance and manifest v4 client contracts. Native full
  verification, PostgreSQL races, actual process-crash recovery, typed clients,
  compiler/editor checks, bounded fuzzing and repeated cost measurements passed.

- T05: typed PostgreSQL schema scopes restore every pooled checkout; retained
  test namespaces configure named/default/read pools, shared feature migrations
  and complete HTTP applications with real commits. Added a bounded client for
  production test HTTP kernels. Native full verification, PostgreSQL/race,
  compiler/editor acceptance and scoped-checkout cost checks passed.

- T04 implementation: unique alternate-key lookups, typed nested model bundles,
  declared parent relationship scoping and post-binding resource authorization.
  Existing query filters, soft deletion, hooks, eager loading, caller transactions
  and HTTP contracts are retained. Native verification, PostgreSQL/race integration,
  compiler/editor acceptance and deterministic generation passed.

- T03 implementation: typed URL-encoded forms, generated fields, independent form
  limits and request preparation/authorization with concrete guard actors. Manifest
  format 3, OpenAPI and TypeScript retain exact form cardinality/media and defer
  business validation until server preparation. Native verification, races, consumer/
  client/compiler/editor acceptance, fuzzing and hook-cost measurements passed.

- T02: generated closed tagged payload unions with typed constructors, owned
  accessors and complete visitors. Runtime/schema validation, manifest format 2,
  OpenAPI and TypeScript share variant declarations. Native verification, races,
  compiler/editor/client acceptance, fuzzing and cost measurements passed. Nested
  codec failures retain safe internal classification and payload byte bounds.

- T01: generated generic DTO contracts and typed validation fields, preserving
  concrete handler/client types, collections, presence and nullability. Native
  verification, races, compiler/TypeScript/gopls acceptance and cost measurements
  passed. Native byte-slice composition now preserves its base64 wire shape and
  rejects incompatible element restrictions.

- Added the Go source audit and T01–T07 typed API continuation blueprints for
  generic DTOs, payload unions, forms/request hooks, nested binding, isolated HTTP
  tests and inbound idempotency, with integrated acceptance and final re-audit.
  These are planned contracts; no new runtime behavior is delivered by this entry.
  New work uses Foundry-Go source and tests without sibling-repository references.

- Performance/security review fixes: persistent cache expiry is evaluated after
  lock acquisition, full memory caches skip expiry scans until an expiry can be
  due, and outbound streams reject repeated empty reads through the shared
  progress guard. Full native verification, broad races, 52 fuzz targets, same-host
  benchmarks, independent consumer measurements and the completion audit passed.

- Consumer startup audit aligns both serve commands with graceful interruption and configured shutdown waits while retaining cleanup failures.

- Fixed model-extension module startup rejecting its own shutdown resource name. Configured consumer acceptance now exercises the module lifecycle.

- Consumer startup C05: compact executable consumer, config-only cache/storage switching proofs, configured native measurement profile and private format-2 packaging. The post-audit native gate, packaged consumers, repeated runtime/editor measurements and security review passed.
- Audit scopes now resolve as concrete `audit.Scope` handles through `services.AuditScope()`, so domain constructors can retain them and call `Within` after their resolver seals.
- Consumer startup C04: named mail/jobs/HTTP/logging/pub-sub/realtime, typed worker/scheduler/channel declarations, persistent actor helpers, configured feature managers and explicit migration targets. The final native gate and targeted races passed; final consumer/audit acceptance also passed in C05.

- Consumer startup C03: configured application/HTTP assembly, owned JSON sinks, request completion observations, typed guard bindings and executable web acceptance fixture (verification status is owned by the master blueprint).

- Consumer startup continuation: detailed blueprint contracts and C01 source for
  generated typed configuration keys/schemas, nested groups, scalar/enum/text
  codecs and bounded TOML file loading. C01 passed its full native gate, races,
  independent consumers, compiler rejection and real editor acceptance. Configured
  service assembly remains subsequent continuation work.

- Documented the clarified Laravel-like, fully typed consumer direction and a
  source audit of configured assembly, named services and automatic defaults.
  The audit separates proposed improvements from accepted component delivery;
  PostgreSQL remains the only database adapter in scope. Corrected reviewed
  guides and README statements that still described accepted features as pending.

- Final audit fixes verified: owned inspection of database,
  storage, worker and pub/sub errors; worker backend panic/Goexit isolation;
  lifecycle cancellation inspection outside the application mutex; conservative
  lease cleanup; checked route-factory transport types and signing; and repeatable
  field-documentation recovery after a second interruption. Regression sources
  cover ownership, rollback, redaction and factory/recovery boundaries.

- Milestone 24 accepted: generated binary fields with owned draft/query/change
  buffers; optional PostgreSQL read routing with explicit primary reads, endpoint
  health, combined connection bounds and coordinated shutdown; shared bounded
  observations, trace/error exporters, protected diagnostics, readiness and
  maintenance across kernels; native HTTP connection/request ceilings and
  explicit versioned queued/outbound trace propagation. The source batch also
  includes independent module packaging, controlled consumer/editor measurements,
  agent timing metadata, compatibility/runbooks and the approved MIT license.
  Consolidated native verification, PostgreSQL/Redis, compiler/editor/TypeScript
  gates, races/fuzz, independent packaged consumers, vulnerability/license review
  and the final complete-framework audit passed. Measured ordinary/full cold
  builds took 3.30/60.24 seconds on the recorded 64 GiB native Mac.

- Milestone 23 accepted: typed application
  commands, artifact scaffolds, offline doctor and metadata inspection; owned
  HTTP/realtime clients, typed factories and explicit local capability helpers;
  typed PostgreSQL planning/execution analysis. Compiler cases share bounded Go
  batches and each editor scenario shares one fresh server. External-child test
  inputs receive a source/tool fingerprint while ordinary caching remains enabled.
  Native full verification, independent consumer/plugin modules, PostgreSQL/Redis,
  compiler/editor/TypeScript checks, relevant races and bounded plan fuzzing passed.
  Verification corrected an expected compiler diagnostic and a race-test process
  timeout; review added consistent group help and complete child-cache tracking.

- Milestone 22 accepted: typed plugin manifests and dependency lifecycle, direct
  contributions and explicit overrides, namespaced configuration, historical
  migrations and owned asset/scaffold distribution through shared recovery.
  Native full verification, independent plugin/consumer modules, PostgreSQL
  migration history, worker/event/route use, compiler/editor checks, races and
  bounded manifest/path fuzzing passed.

- Milestone 21 accepted: shared versioned contracts, OpenAPI 3.1.1 export and
  typed HTTP/realtime TypeScript clients with lossless wide numeric codecs,
  declared validation, multipart/download ownership and bounded protocol handling.
  Publication shares generator ownership/check/recovery. Native full verification,
  strict TypeScript, real HTTP/WebSocket interoperability, consumer/compiler/editor,
  races, bounded fuzz and additive older-client compatibility passed. Verification
  corrected embedded metadata inspection, empty transport lists, macOS publication
  paths, cleanup error preservation and synchronous/asynchronous callback isolation.
- Milestone 20 accepted: immutable localization catalogs, generated typed message
  arguments, exact cardinal/ordinal operands and shared enum/validation/permission
  labels. Named outbound HTTP clients add bounded pooling, operation ownership,
  explicit safe retries, callback-scoped streams, generated DTO codecs and fakes.
  Existing credential entropy and email transports share their implementations;
  focused collection/temporal helpers and established HTML sanitization complete
  the supporting APIs. Native full verification, consumer/compiler/editor,
  generation, race and bounded fuzz checks passed. Verification corrected large
  plural operands and fresh message-generation dependency discovery.

- Milestone 19 accepted: typed datatables with generated projection/DTO contracts,
  scoped list/count/export pipelines, joined/grouped and relation filters, literal
  case-insensitive query comparisons, bounded CSV/XLSX artifacts and existing
  HTTP/jobs/storage composition. Native full verification, public consumer,
  compiler/editor/generation, race, fuzz and streaming-memory checks passed.
  Verification corrected immediate shutdown cancellation observation and an
  XLSX escape-prefix/carriage-return text corruption found by fuzzing.
  Queued delivery retains the export deadline/ownership context and propagates
  cancellation while preserving the job execution identity.

- Milestone 18 accepted: bounded immutable image plans, eight output formats,
  typed attachment collections, durable publication/cleanup recovery, deliberate
  retention, localized batches and existing jobs/outbox reconciliation. Shared
  typed owners support metadata, translated fields, settings and explicit
  versioned country seeding. Native full verification, focused races, public
  consumer, compiler/editor/generation and image fuzz checks passed. Review
  hardened embedded image/intermediate limits, large translation cleanup,
  UUID orphan pagination, shared borrowed-reader progress handling, and
  same-file generator source locations after managed field notices.

- Milestone 17 accepted: typed notification/recipient declarations, persistent
  per-channel delivery, scoped inbox/read operations, frozen email output,
  private realtime rooms and existing jobs/outbox composition. Provider lookup,
  eligibility and shared transaction scoping remain single sources of truth.
  Native full verification, focused races, PostgreSQL rollback/deduplication,
  WebSocket ownership, consumer/compiler/editor/generation and snapshot fuzzing
  passed. Review fixed render-time revocation, concurrent preparation rejection
  and stable provenance across repeated outbox publication. No new dependency.

- Milestone 16 accepted with real-provider smoke gap: typed email
  templates/messages, bounded storage attachments/MIME, SMTP and Mailgun,
  Postmark, Resend and SES adapters, borrowed transport lifecycle, safe notices,
  memory/log drivers and existing jobs/outbox integration. Added terminal job
  failures, accepted-side-effect retry prevention and owned error classification.
  Native full verification, root/consumer races, local SMTP/TLS/STARTTLS, provider
  HTTP fixtures, real PostgreSQL rollback/commit, compiler/editor/generation and
  bounded address fuzzing passed. No new dependency; real-account email smokes
  remain unverified.

- Milestone 15 accepted: Redis WebSocket fan-out,
  bounded replay/live deduplication, typed relay/acceptance, TTL presence, cluster
  limits, typed revocation, heartbeat/fresh authorization, bounded shutdown drain
  and protected per-channel diagnostics. Native full verification, root/consumer
  races, real Redis two-server acceptance, 832 compiler rejections, 319 catalogued
  editor scenarios and parser fuzzing passed. Review fixed backend/stream-cleanup
  callback self-wait protection and made replay/live overlap testing deterministic.
  No new dependency.

- Milestone 14 accepted: typed WebSocket channels,
  room/event/payload ownership, strict versioned frames, local publication,
  per-operation authentication, owned user rooms, safe presence DTOs and native
  HTTP/WebSocket kernel integration. Native acceptance, races, 42,636 parser fuzz
  executions, 827 compiler-rejection cases, 319 real-gopls probes and generation
  passed. Review strengthened unsubscribe/disconnect and blocked codec ownership
  regressions.

- Milestone 13 accepted: parsed cron/anchored intervals with
  explicit timezone/DST behavior, bounded catch-up/concurrency/history, shared
  lease leadership/overlap protection, owned hooks/shutdown, typed job targets
  and Scheduler module. Native acceptance, races, real Redis failover/overlap,
  821 compiler-rejection cases, 316 real-gopls probes and generation passed.
  Review also isolated abnormal custom error inspection and kept domain errors
  out of lease coordination classification.

- Milestone 12 accepted: typed job dispatch/capture, bounded memory and
  atomic Redis queues, owned workers, middleware, shared rate limiting, uniqueness,
  chains/batches and bounded operational history. Transactional job enqueue and
  shared outbox publication use stable execution IDs; existing durable events can
  deliver through workers with typed outbox identities. Application modules,
  consumer examples and failure tests passed native acceptance, required local
  PostgreSQL/Redis, races, 818 compiler-rejection cases, 313 real-gopls probes and
  current generation. Review fixes preserve batch ownership during cancellation,
  retired-workflow capacity and scheduled timestamp boundaries.


- Milestone 11 accepted: native checks plus live local/AWS S3/R2 storage behavior,
  consumer contracts and cleanup verified. Live AWS testing found and fixed
  form-encoded listing keys: spaces, literal plus signs, percent sequences and
  Unicode now retain exact identity through object/upload pagination and version
  cleanup. AWS historical-version reads and conditional deletion passed; public
  AWS URL testing remains optional for private buckets.

- Storage reader close now cancels the backend context before interrupting an
  active read, preserving cancellation reliably during reader or disk shutdown.

- Live R2 storage checks passed, including multipart abort cleanup and signed/public
  URL payload integrity. Fixed R2 upload-generation headers being mistaken for
  historical versions. Added explicit NFC key/prefix restrictions to prevent R2's
  provider normalization from making distinct spellings address the same object.
  Local/AWS preserve byte-exact names. Separate AWS certification remains pending.

- Milestone 11 native checks passed: typed storage/lifecycle, managed local
  publication/cleanup, official SDK S3/R2 streaming/multipart/signing and HTTP
  file integration. Storage/consumer races, typed compiler/editor checks, fuzzing
  and generation passed. Review fixes preserve known sizes for conditional
  file/copy helpers and classify provider metadata failures accurately. Real AWS/R2
  certification remains pending; see the [storage guide](docs/guides/storage.md).

- Milestone 10 accepted: typed authentication, scopes/permissions, session/token security, password recovery, MFA, attribution, signed/model-bound/native HTTP, security-event outbox and retirement. Complete native checks passed, including local PostgreSQL/Redis, race tests, 805 invalid API cases, actual gopls, current generation and parser fuzzing. Earlier unverified entries below are historical implementation notes.

- Added typed MFA transactional/rejection observations, event-outbox consumer composition, administrative retirement in the caller's transaction, and credential maintenance guidance. Hardened recovery callback ownership against suppressed failures. Source parity review is complete; consolidated milestone 10 verification/fixes are next, and these additions remain unverified.

- Added unverified required/optional authentication composition for signed DTO
  endpoints, model-bound resources and native HTTP handlers. Shared admission
  retains model types, permission/scope checks, attribution and scope cleanup;
  signatures reuse existing transport validation. New acceptance sources await
  milestone 10 verification.

- Added unverified `testkit/auth` helpers for test-owned production scopes and
  concrete guard assertions, preserving normal verifier/provider/policy behavior.

- Added unverified typed recovery-state revisions, using the existing UUID codec.
  Reset/verification bind the stored email generation; consumer model hooks rotate
  it on address changes and clear verification, including restored old addresses.
- Added unverified `Guard.Origin`/`WithAttribution` and automatic attribution in
  typed HTTP authentication, reusing the verified identity and request model cache.
- Added unverified model-owned `Permission` declarations through the existing policy
  runtime, HTTP permission requirements and owned route metadata. Runtime,
  PostgreSQL, consumer, compiler and editor test sources await the milestone gate.

- Added the first model-first authentication slice: typed providers/strategies/guards,
  request-owned resolution, optional authentication, concrete policies and guarded
  HTTP adapters. Focused race, consumer, compiler and gopls checks and full native
  regression passed; the concrete consumer experience was reviewed. Session/token stores and password/MFA flows remain ahead.

- Added an explicit scoped Redis command/script API with immutable arguments, typed decoders, heterogeneous pipeline results, shared reply bounds and no mutation retries. Typed data handles can explicitly export their resolved adapter key. Focused behavior/races, consumer/compiler/editor checks and full native verification passed. Milestone 09 passed its source/parity closure review.

- Added typed Redis hash/set declarations, owned JSON results, cardinality limits, explicit expiry retention and bounded atomic data deletion. Native behavior, race and consumer/compiler/editor checks and full native verification passed.

- Typed cache and counter handles now provide `Exists`, `Expire` and bounded atomic `ForgetMany`. Memory and Redis share namespace/tag protection, validate the complete batch before deletion and preserve payloads during TTL changes. Focused native races, consumer/compiler/editor checks and full native verification pass.

- Cache `Store.Invalidate(ctx)` invalidates the complete typed-cache namespace through automatic reserved snapshots, including tags, counters and local/distributed fills. Native memory/Redis reuse stable addresses and existing atomic version checks. Callback ownership, complete milestone 09 races, consumer/editor checks, affected compiler cases and full native verification with local PostgreSQL/Redis pass.

- [Typed pub/sub](docs/guides/pubsub.md) adds model-owned resource keys, versioned JSON payloads, bounded subscriptions, explicit loss, and memory/Redis adapters. Redis owns acknowledged setup, dedicated connection limits, heartbeat and draining shutdown. Focused native races, consumer/compiler/editor checks, bounded queue fuzzing and full native verification with local PostgreSQL/Redis pass.

- [Typed rate limiting](docs/guides/rate-limiting.md) adds model-owned quotas, explicit memory and atomic Redis authorities, and HTTP 429/503 integration. Focused native races, consumer/compiler/editor checks, timestamp fuzzing and full native verification with local PostgreSQL/Redis pass.

- [Distributed Remember](docs/guides/distributed-cache.md) retains typed cache APIs while sharing renewable fill ownership across instances. Atomic proof/tag checks prevent stale publication; errors do not cause fallback or mutation retries. Focused native races, consumer/compiler/editor checks and full native verification with local PostgreSQL/Redis pass.

- [Typed leases](docs/guides/leases.md) preserve resource key types and own bounded acquisition, heartbeat, cancellation on ownership loss, conditional cleanup and reverse shutdown. Memory and Redis adapters, consumer/compiler/editor checks, focused races and full native verification pass. Release preserves a manager cancellation that occurred before explicit cleanup. Shared keyspace primitives preserve existing cache APIs and physical addresses.

### Changed

- Redis now implements typed cache tags and tagged counters with atomic metadata batches, stable payload addresses, fresh versions after metadata loss, and stale-writer protection across clients. Shared contracts, native failure tests, consumer/editor checks and full native verification with local PostgreSQL/Redis passed.

- The approved go-redis adapter now owns bounded standalone connections and application lifecycle, and supplies the existing typed cache and exact counter APIs. Shared memory/Redis contracts, transport failure fixtures and full native verification with local PostgreSQL/Redis passed. Redis tags and distributed coordination remain required.

- Independent editor acceptance probes now run with a maximum of four concurrent gopls sessions, retaining their completion, hover, definition and source-integrity assertions.

- Local framework development now uses native macOS Go tools with the repository-selected toolchain. Historical VM verification records are retained; Go commands no longer require a VM or SSH bridge.

### Verification

- Milestone 08 is complete. The full canonical regression including gzip/Brotli compression passed with required PostgreSQL, complete actual-gopls coverage, all 641 compiler-rejection cases, current generated output and documentation checks. Independent consumer examples were reviewed, and older HTTP guides now describe the delivered APIs. Remaining framework milestones and the final framework audit are still required.

- The full canonical regression through static/SPA passed with required PostgreSQL, complete gopls, all 638 compiler-rejection cases, three generation-freshness targets and matching source fingerprints. Automatic ETags subsequently passed focused and full canonical acceptance with all 639 compiler-rejection cases. Compression and milestone 08 completion remain required.

- Typed downloads passed canonical HTTP/consumer races, six compiler cases, three real-gopls probes, vet, formatting, generation freshness and documentation checks. Combined regression including subsequent stream integration also passed.

- The combined transport `make verify` gate passed with real PostgreSQL and gopls, 614 compiler-rejection cases, vet, formatting, three generation-freshness targets and documentation checks. Multipart/download drafts were outside that snapshot; milestone 08 and the rest of the framework remain in progress.

### Fixed

- Cancellation protocol tests retain immediate framework-ownership checks and verify background SQL connection cleanup within a bounded deadline. Both affected scenarios passed 100 race-enabled repetitions; native PostgreSQL and database runtime race suites also passed.

- Generator fixtures now use canonical temporary paths and inherit approved dependency requirements/checksums from the framework module. This fixes macOS path-alias checks and fresh HTTP fixture loading after the Brotli dependency was added.

- Language tooling drains final server output during shutdown, preventing a responsive gopls from blocking on a full pipe. A reproducing protocol regression, race checks and real-gopls probes passed; the existing shutdown bound and caller cancellation remain unchanged.

- Formatting commands share a source scan that excludes private caches and dependency trees while retaining consumer fixtures and paths containing spaces; a disposable fixture verified exclusion, rejection and write/check behavior.

- Optional and nullable JSON fields preserve exact dynamic numbers through nested wrappers, HTTP DTO decoding and stored JSON snapshots. Regression tests reproduce the previous rounding; runtime/consumer races and affected vet passed.

- SQL snapshots and custom codec binding preserve nil byte slices as SQL NULL, keep empty bytes non-null, and reject NULL model identities; audit snapshots and change tracking retain the same distinction.

- Stored model-reference codec errors retain their causes for `errors.Is` while keeping key/value details out of ordinary diagnostic messages.

- Generated draft defaults avoid shadowing handwritten field types and imported input packages by using the existing identifier allocator.

- Test gates share an explicit per-package timeout, allowing the complete serial gopls suite to finish while preserving individual operation deadlines and failed-batch stopping.

- Constructor `runtime.Goexit` now reports a build failure and expires retained resolvers, including typed contribution lookup, through the existing callback-isolation helper.

- Upsert conflict literals use the destination field's automatic mutator and final codec validation. Mutated fields reject SQL calculations/cross-field copies that would bypass that behavior; their own proposed values are copied without a second transformation.

- Language tooling allows a bounded grace for slow gopls shutdown, preserves caller cancellation, and identifies cleanup failures separately from inspection responses.

- Generator rollback/recovery fixtures snapshot actual file permissions, preserving their intended failure checks under restrictive creation masks and verifying restored permissions.

- Row-lock validation finds window functions nested in calculations, CASE conditions and ordering, while preserving independent scalar-subquery SELECT scopes.

- Make verification stops after the first failed package batch, preserving complete package coverage on successful runs and avoiding further builds after resource or test failures.

- Consumer compiler-rejection tests cancel their owned process group on POSIX systems, preventing timeout-driven compiler leaks; inherited output pipes are bounded on other platforms.

- Verification runs all discovered packages in bounded batches, reducing temporary build disk requirements while rejecting failed or empty package discovery.

- Nested Unix-millisecond conversions compile the input once through exact PostgreSQL integer interval parsing; scalar SQL expansion has a bounded compilation-work budget.

- Database codecs preserve the difference between a non-nil empty byte buffer and nil while copying custom encoder output.

- Empty `In()` predicates discard bindings belonging to their omitted operand while still validating it, preserving surrounding placeholder numbers for computed expressions and filtered aggregates.

### Added

- Added unverified typed password-reset/email-verification JSON requests, protected HTTP completion, and framework-owned recovery link requests with recipient quotas, bounded callbacks, stored-address delivery and generic public acknowledgements. Canonical named-generic contracts preserve model/purpose types in imported and executable consumers. Credential request protection reuses the secret-response HTTPS/POST boundary. Consumer generation succeeded; new behavior, security, compiler and editor tests await the milestone gate.
- Added unverified model-bound MFA completion for sessions/tokens: one current-model lock, provisional challenge consumption, factor replay state and full credential creation share a transaction. Browser completion preserves cookie/CSRF response ownership; typed enrollment/recovery response adapters share secure POST/no-store handling with token delivery. Generated input contracts preserve enrollment model ownership. New behavior, PostgreSQL, compiler and editor tests are written for the milestone gate.
- Implemented typed [MFA factor management](docs/guides/mfa.md), encrypted PostgreSQL persistence and explicit migrations. Enrollment/confirmation, disable, recovery regeneration and key rotation share model-first locking; confirmation and security changes join credential revocation. Lockout finishes before protected writes. Consumer, rollback/concurrency/security and compiler/editor tests are written but unrun. Single-use pending credential completion and typed HTTP delivery are now written; milestone acceptance remains open.

- Added shared authenticated encryption and typed TOTP/recovery primitives with generated input contracts. Password model rechecks reuse issuance validation while preserving the original provider and model types. Consumer, security and compiler/editor tests are written and unrun; transactional MFA flows remain in progress. See [MFA](docs/guides/mfa.md) and [encryption](docs/guides/encryption.md).

- Added the unverified `auth/password` core with distinct redacted plaintext/hash values, bounded Argon2id work, canonical PHC parsing, constant-time checking, rehash policy and generated login DTO support. The approved Go x/crypto dependency and required indirect updates are installed; tests await the milestone gate.

- Typed token HTTP delivery and refresh bodies now preserve model/key ownership, use generated wire metadata, enforce secure POST/no-store delivery and keep ordinary credential serialization redacted. Consumer, security and compiler/editor tests are written; execution remains deferred to milestone 10 completion.

- Implemented [typed token persistence](docs/guides/tokens.md), bounded refresh families, replay revocation and generated PostgreSQL storage. Shared credential hashing/address/callback ownership with sessions. Tests and consumer fixtures are written; verification is deferred to milestone 10 completion under the updated cadence.
- Added [model-owned access scopes](docs/guides/access-scopes.md), immutable scoped proofs and guard/HTTP requirements sharing one model lookup. Session issuance rejects scoped proofs to prevent discarding restrictions. Focused checks passed; full regression will run at milestone 10 completion. Token persistence and refresh remain.
- Added [typed browser sessions](docs/guides/browser-sessions.md): login/rotation/logout in ordinary DTO handlers, staged cookies, native CSRF protection and strict origin fallback. Public auth errors now share HTTP 401/403 contracts while explicit domain errors retain their declarations. Focused native races and full regression passed in 503.3 seconds, including 721 compiler cases and 271 editor probes.


- Added [typed session persistence](docs/guides/sessions.md) with PostgreSQL authority, hashed credentials, atomic rotation, idle/absolute expiry, model-owned listing/revocation and bounded maintenance. Focused native races and full regression passed, including all 717 compiler cases and 269 editor probes. HTTP session/CSRF integration is recorded above.


- Typed cache tags preserve key ownership through references and invalidation. Stable data keys and version fingerprints prevent stale-writer replacement and metadata-loss resurrection; tagged CRUD, Remember and counters share the existing cache runtime and bounded memory storage. Redis integration remains required.
- Approved go-redis v9.22.0 is installed for the upcoming native Redis adapter; existing dependency versions and the Go requirement were preserved.
- Typed atomic cache counters preserve model-owned keys and exact int64 values, share declaration/storage ownership, retain initial expiry and reject overflow or corrupt data without replacing the existing entry. The memory implementation passed focused races, consumer/compiler/editor checks, 619,028 arbitrary-precision arithmetic fuzz cases and full native verification; Redis acceptance remains required.
- Typed cache `Remember` coalesces misses within a store, preserves key/loader/result types, bounds active fills and waiters, isolates snapshots, and handles cancellation and callback failures without detached work. Focused races, compiler/editor checks and full native verification passed. Distributed coalescing remains in milestone 09.
- [Typed caching](docs/guides/caching.md) binds model-owned keys and concrete payloads to reusable declarations, with explicit TTLs, miss/error separation and a bounded memory adapter. Focused races and full native verification passed for the first slice, including consumer/compiler/editor acceptance; Redis and the rest of milestone 09 remain required.

- [Response compression](docs/guides/http-compression.md) provides typed gzip/Brotli configuration, bounded streaming and encoder concurrency, negotiated errors, conditional metadata, and shared native response controls. Interrupted sources cannot become successful encoded responses. Focused runtime/consumer races, compiler and actual-gopls checks, fuzzing, allocation samples, vet, current generation and docs passed. Subsequent full canonical regression completed milestone 08.

- Automatic ETags use typed configuration, bounded capture, native conditions and shared response controls around native handlers and typed DTOs. Field getters remain explicit in DTO mapping; stored models are preserved. Overflow, flush, source failures and full-duplex transfers retain documented ownership. Focused and full canonical acceptance passed, including all 639 compiler-rejection cases and current generation. Compression integration subsequently passed full regression.

- [Static assets and SPA routing](docs/guides/http-assets.md) provide framework-owned local/embedded sources, typed mounts and URLs, native conditions/ranges, confined local paths and bounded streaming. SPA fallbacks preserve API errors, method handling and separate application prefixes. Focused runtime/consumer races, five compiler cases, three real-gopls probes, fuzzing, benchmarks, vet, formatting, generation freshness and documentation checks passed. Full canonical regression also passed.

- [Typed unseekable stream responses](docs/guides/http-streams.md) retain concrete handler/source contracts, optional exact lengths, shared media metadata and bounded output. EOF is checked before sending the final declared chunk; interrupted transfers abort without exposing internal errors. Runtime/consumer races, six compiler cases, three new actual-gopls probes, fuzzing and resource checks passed. Complete combined regression also passed.

- Typed download responses retain concrete file results and declared media, use confined local sources, support native HEAD/conditions/ranges, share 412/416 error contracts, and own cleanup after cancellation or failed transfers. Root/consumer races, six compiler cases, three real-gopls probes, range fuzzing, streaming benchmarks and freshness checks passed. Canonical acceptance and combined full regression also passed.
- Typed multipart uploads generate concrete form fields and validation selectors, retain exact text/file/JSON types, stream to request-owned temporary files, and clean up retained readers after response writing. Runtime/race, generator, consumer, seven compiler-rejection cases, three actual-gopls probes, fuzzing, bounded allocation benchmarks and freshness checks passed. Canonical acceptance and combined full regression also passed, with real PostgreSQL/gopls, all 621 compiler cases, current generated output and matching source fingerprints.

- Typed route-model binding passed focused runtime, generated-consumer, compiler and real-gopls acceptance, plus isolated PostgreSQL tests. Generated primary-key queries retain exact key/model types, query scopes, soft-delete visibility, eager loading and retrieval hooks. The adapter resolves once per request and preserves explicit transport DTOs. Combined transport full regression passed.

- Typed cursor HTTP pagination passed focused runtime, consumer, compiler, real-gopls and freshness acceptance. It preserves source-owned cursor positions through explicit DTO mapping and reuses the shared endpoint, validation, codec and URL contracts. Invalid cursor input remains distinct from server/codec failures. Combined transport full regression passed.

- Typed numbered/simple HTTP pagination reuses ORM page requests, generated filters, explicit getter-to-DTO mapping and shared endpoint contracts. Framework-owned metadata and approved-origin navigation reject inconsistent results before success output. Cursor HTTP adapters and combined transport acceptance remain in milestone 08.

- Typed query composition and defaults passed focused runtime, consumer, compiler and actual-gopls acceptance. Generated filters can be embedded and combined without duplicating parsing or scalar metadata. Typed defaults preserve omission, explicit zero/false/empty values and owned per-request results; canonical default URL metadata shares runtime declarations. Combined transport full regression passed.

- Typed application HTTP errors passed focused runtime, consumer, compiler and actual-gopls acceptance. Immutable declarations own public code, status and message metadata; typed endpoints share those declarations with response classification and contract inspection. Private causes retain ordinary Go error identity. Invalid declarations, undeclared failures and conflicting catalog entries are covered. Combined transport full regression passed.

- Native streaming JSON value contracts passed focused runtime, generation, consumer, compiler and actual-gopls acceptance. Typed JSONContract methods now admit native JSONTo/JSONFrom codecs through shared capability checks. Native precedence, fallback, singular consumption, exact numbers, callback ownership and partial-value rejection are covered. Combined transport full regression passed.

- Generated URL source identities passed focused runtime, executable, consumer, compiler and actual-gopls acceptance. A real main executable reproduced the previous URL/DTO identity mismatch before the fix. Generated URL, JSON value and map-key metadata now share source type names, including model-ID type arguments, while preserving native codecs and scalar shape. Combined transport full regression passed.

- Typed JSON map-key contracts passed focused runtime, fresh-generation, consumer, compiler and actual-gopls acceptance. Generated maps retain native key types, integer widths, enum membership, model ownership and custom text contracts. Canonicality and identity checks precede DTO hydration; response output follows the same rules. Combined transport full regression passed.

- Native custom JSON value contracts passed focused runtime, fresh-generation, consumer, compiler and actual-gopls acceptance. Generated DTOs reuse typed JSONContract methods, shared scalar declarations and owned normalized schemas. Incompatible types, conflicting definitions and factory failures reject construction. Combined transport full regression passed.

- Typed path/query scalar metadata passed focused runtime, fresh-generation, consumer, compiler and actual-gopls acceptance. Native widths, UUID identities, shared decimal/temporal formats, enum membership and copied metadata use the same typed codecs as runtime execution. Custom codec descriptions retain their concrete Go value type. Combined transport full regression passed.

- JSON/query presence acceptance passed through real HTTP endpoints using generated DTOs and typed rules. Omission, nullable input, blank text, collections, zero and false preserve domain values; invalid representations, conditional triggers and source-specific errors are covered. Multipart presence remains with file transport.

- Typed signed routes and endpoints passed focused runtime/consumer/compiler/editor acceptance and bounded verification fuzzing. Temporary URLs bind exact escaped input, actual approved origin, route and method; key rotation, expiry, duplicate rejection and verification before domain decoding are covered. Their combined transport full regression passed.

- Typed cookies and signed cookies passed focused runtime/consumer/compiler/editor acceptance and bounded cookie-input fuzzing. Scalar codecs preserve named values, model IDs and enums; scoped deletion, duplicate detection, expiry, key rotation and verification before domain decoding are covered. Combined transport full regression passed.

- Approved public origins, typed proxy origin sources and canonical link generation passed focused runtime/consumer/compiler/editor acceptance and bounded URL fuzzing. HSTS now recognizes explicitly trusted public HTTPS without confusing a configured URL base or internal TLS with the incoming public scheme. Combined transport full regression passed.

- Security-header core supplies typed frame/referrer policies, explicit native-TLS HSTS, bounded custom header values and copied response defaults while preserving native writer capabilities. HTTP/TLS consumer and runtime races, two compiler rejections, two actual-gopls probes, vet, formatting, freshness and documentation checks passed. Typed CSP, request nonces, source/hash/sandbox declarations and reporting policies also passed focused runtime/consumer/compiler/editor acceptance and bounded source-parser fuzzing. Combined security-header full regression also passed.

- Trusted proxy middleware uses explicit typed peer networks and ordered header sources. Bounded IPv4/IPv6 forwarding chains stop at untrusted or unknown hops and enrich shared client attribution without rewriting native transport state. HTTP/consumer races, targeted parser fuzzing, two compiler rejections, two actual-gopls probes, vet, formatting, freshness and documentation checks passed. Trusted-proxy full regression also passed.

- Typed CORS configuration snapshots origin, method and header policies into shared middleware assembly. Bounded preflights, credential rules, cache variation, shared errors and native writer capabilities passed HTTP/consumer races, targeted header fuzzing, two compiler rejections, one actual-gopls probe, vet, formatting, freshness and documentation checks. CORS full regression also passed.

- Typed middleware declarations compose native HTTP wrappers in explicit parent/child/route order, retain matched-route metadata before decoding and preserve native writer capabilities. Duplicate IDs and constructor failures reject assembly. HTTP/consumer races, one compiler rejection, one actual-gopls probe, vet, formatting, freshness and documentation checks passed. Combined full regression also passed.

- Advisory model validation reuses typed stored fields, query scopes and parameterized existence execution. It preserves exact decimals, natural keys and explicit soft-deletion visibility; typed update exclusions do not reserve values or replace constraints. Focused runtime/consumer races, real PostgreSQL, four compiler rejections, one actual-gopls probe, vet, formatting, freshness and documentation checks passed. Combined full regression also passed.

- Typed required/prohibited rules and empty-content checks preserve omitted, null, blank, zero and false states. Field display labels retain exact wire paths and share runtime/contract metadata. Focused runtime and consumer races, four compiler rejections, two actual-gopls probes, vet, formatting, freshness and documentation checks passed. Combined full regression also passed.

- Typed validation rules retain request and field value types, exact numeric bounds, optional/null semantics and owned public metadata. DTO generation supplies field selectors from existing JSON discovery. Typed endpoints validate before handlers and export safe shared issues and truncation metadata. Focused runtime/consumer races, generator/freshness checks, ten compiler rejections and vet passed; all fourteen new compiler cases and three actual-gopls probes now pass. Full regression verification also passed.
- Additional validation rules preserve conditional budgets, native membership values, enum wire cases, collection bounds, pointer/absence states, text formats and temporal comparison precision. Timezone loading is shared with query validation. Metadata distinguishes custom wire transforms from native values. Focused races, consumer generation, eleven additional compiler rejections and four actual-gopls probes passed; combined full regression also passed.

- Typed endpoint descriptors bind generated path/query/body inputs and concrete
  response DTOs, with bounded decoding, safe field issues, schema-checked response
  preparation and owned inspection metadata. Request-context deadlines preserve
  parent constraints and active handler ownership. Focused runtime/consumer races,
  generation/freshness, six compiler-rejection cases and vet passed; canonical
  consumer/editor acceptance also passed. Full regression verification also passed.

- Native/named float path and query bindings retain concrete widths, rounding and custom text-codec precedence. Path callbacks and HTTP error classification now own panic/Goexit recovery and wait for completion. Focused race, generator, consumer, fuzz and compiler-rejection checks passed. Canonical generation, consumer and actual editor checks also passed; full regression verification also passed.
- Typed query descriptors and generated query bindings preserve required/optional/repeated field types, model identities, enum validation and text codecs. Shared bounded parsing/encoding rejects malformed input and ambiguous scalar duplicates. Focused runtime/generator/consumer checks, query fuzzing and six additional compiler-rejection cases passed; canonical generation, consumer checks and actual-workspace editor probes also passed. Full regression verification also passed with real PostgreSQL, actual gopls and current generated output.

- Typed JSON response encoding and slice/nullable descriptor composition reuse generated schemas, preserve concrete DTO owners, and return no body on failure. Shared input inspection and output limits, codec cancellation/panic handling, native omission behavior and new compiler-rejection checks passed focused acceptance. Canonical consumer/language checks and full repository regression verification also passed.

- Generated typed JSON DTO descriptors with exact field names, required/null semantics, shared enum cases, scalar formats and bounded decoding. Persistence models require explicit response DTOs. Full repository acceptance, focused runtime/generator/consumer checks, canonical generation and actual-workspace language probes passed.

- Generated typed HTTP path descriptors from handwritten structs, with shared runtime/generator grammar, automatic codec selection, enum validation and existing text-codec support. Full repository acceptance, focused generator/runtime/consumer races, fresh-checkout and stale-generation tests, and four additional compiler-rejection cases passed.

- Typed route/path descriptors, native route conflict detection, immutable scopes, named URLs, concrete model-ID/natural-key codecs and route inspection. Runtime/consumer races, compiler-rejection tests and bounded URL fuzzing passed. Ambiguous encoded slash-only segments reject before dispatch; internal path failures retain safe request/route diagnostics through the injected kernel logger.

- Streaming HTTP body limits, generated request IDs through shared attribution, and a typed built-in error catalog with safe JSON responses. Full repository verification passed; focused runtime/consumer races cover chunked uploads, early rejection, error identity, header preservation and correlation.

- Initial HTTP kernel with explicit native I/O bounds, pure handler construction, application logger injection and dependency-preserving handler draining. Runtime/consumer race checks passed; typed transport features and full milestone acceptance remain in progress.

- Typed model and domain auditing with generated field policies/history, transaction-bound observers, sensitive-value redaction, explicit migrations and bounded retention through the shared query compiler. Runtime/consumer races, all compiler-rejection and gopls checks, complete normal repository coverage and the full generator race suite passed.

- Generated `FoundryReference` and `FoundryIdentity` reuse stored primary-key codecs, preserve concrete model/key types and avoid presentation getters. Immutable model/system attribution captures provenance without copying credentials or resolving another model. Full repository acceptance and the generator race follow-up passed.
- Transactional event outbox with payload-owned message IDs, explicit migrations and generated typed storage. PostgreSQL and consumer races, fresh-checkout generation/compilation, compiler-rejection, real-gopls and full repository acceptance passed.
- Typed event topics/listeners, bounded ordered dispatch, explicit provider registration and transaction-aware after-commit publication. Payload and attribution snapshots preserve ownership across listeners and commits. Runtime and consumer races, compiler and gopls checks, and full repository acceptance passed.
- Generated `Update<Model>From` and `Delete<Model>Using` builders preserve typed source/model ownership, fixed setters, timestamps and deletion visibility. SQL-mapped updates reject ambiguous source matches and roll back. PostgreSQL, compiler-rejection, real-gopls, full repository and generator race acceptance passed.
- Generated `Insert<Model>From` builders select typed SQL values into models, preserve literal draft setters and database defaults, and expose affected counts or bounded complete-model results. Per-model observers remain an explicit `CreateEach` alternative.

- Typed `FirstOrCreate` and `UpdateOrCreate` reuse ordinary model writes, prepare only the chosen branch, lock existing models before callbacks, and validate created models against lookup scopes. Concurrent insert conflicts retain ordinary errors without hidden retries.

- Typed `CreateEach`, `UpdateEach`, `DeleteEach`, `RestoreEach` and `ForceDeleteEach` run ordinary model behavior in bounded atomic batches. Selected rows are locked and checked before callbacks; later failures roll back earlier writes and after-commit work. Relation detachment shares the same selection runtime.

- Typed relation attach/detach derives pivot keys from existing descriptors, preserves explicit draft inputs and ordinary lifecycle, validates stored links, and bounds atomic removals. Endpoint locks and database uniqueness retain explicit concurrency behavior.

- Convention-based soft deletion, typed restoration/force deletion, independent target/pivot visibility, managed deletion field notices and operation-aware lifecycle changes share the model query/write pipeline.

- Managed model timestamps recognize `CreatedAt`/`UpdatedAt`, document their behavior beside fields, and use the actual transaction owner's application clock. Typed overrides, strict explicit-value precision, hook ordering, change tracking, immutable bulk inputs and normalized upsert timestamps share the existing write runtime.

- Field mutators accept distinct concrete input and stored types. Generated drafts, before hooks and conflict setters retain the input type; stored comparisons, codecs, keys and change snapshots retain the output type. Automatic field notices document both types, and draft formatting omits captured values.

- Generated typed retrieval hooks and provider observers run after complete-model hydration and row closure. Model/result metadata carries them through aliases, CTEs, sets, locks, pagination and relations; callback-capable iteration uses bounded batches. Getters remain explicit, and write hydration, scalar reads and DTO projections skip retrieval dispatch.

- `Rows.WithObserverScope` retains callback work independently of its SQL stream, permitting callback I/O after row closure while preserving query/owner cancellation and shutdown draining. Generated retrieval adapters use this runtime boundary.

- The immutable observer registry accepts separate typed retrieval factories through existing database registration, with pool-wide name uniqueness and independent write/retrieval lookup.

- Row streams retain the actual database owner's immutable observer metadata through executor wrappers and after stream closure. Metadata inspection does not invoke hooks or extend connection ownership.

- Explicit `Access<Field>() (Result, error)` model getters retain stored fields. Generation automatically documents getters and persistence mutators beside handwritten fields and in query/draft APIs, with source-preserving publication, stale checks and recovery. Readable agent completion retains the language server's field documentation.

- Typed observer declarations, dependency construction and immutable pool binding retain model/hook types, provider order and session/transaction/savepoint ownership. Generated model-owned registration helpers dispatch normal writes by callback stage, sharing one draft, once-only mutators and captured changes. Models without local factories and writes through transactor wrappers retain their registered observers; bulk writes still skip them.

- Typed `foundation.ResolveAll[T]` collects explicit service contributions in provider/registration order through the existing constructor graph, retaining once-only construction, cycle detection, frozen resolution scopes and independent result slices.

- Explicit model hooks factories generate concrete create/update/delete callbacks, mutable access to immutable drafts, and automatic stored change capture. Normal writes lock existing rows, run callbacks in their transaction/savepoint, and defer after-commit callbacks to the outer commit; bulk operations retain separate semantics.

- Generated model change sets and field sets compare complete persisted snapshots through shared codecs, preserve model-owned drafts and field types, exclude transient/relation state, and reject mixed primary identities.

- Typed lifecycle field-change primitives preserve before/after values, assignment state, model absence and NULL. Comparisons reuse codec representations, retain interval calendar components and omit values from routine diagnostics.

- Automatic `Mutate<Field>` discovery with exact field signatures, fresh-checkout validation and generated registrations. Normal writes and explicit bulk/upsert draft inputs transform assigned values once inside their transaction, preserve omission/NULL, validate transformed values and retain caller drafts.

- Transaction-required CTEs, derived records and joins with SELECT-owned locks, complete generated projection builders, shared compiler/decoder paths and protection against conversion into unrestricted query sources.

- Transaction-required scalar, membership and EXISTS subqueries with exact nullable codecs, immutable value locks and shared computed membership traversal, binding and qualification.

- Transaction-required correlated records/values and lateral joins with explicit parent ownership, generated correlated projections, per-parent locks and nested nullable scopes. Ordinary and transaction queries share correlation binding, scope helpers, predicate derivation and lateral input construction.

- Typed per-input row-lock clauses with independent strengths and wait policies, immutable scope-owned descriptors, bounded validation and transaction-required result execution.

- Typed expression and partial-index conflict targets through `OnConflictKeys` and `TargetWhere`, with codec-validated schema constants, independent execution bindings and shared expression compilation.

- Typed conflict calculations with separate stored/proposed record scopes, exact and nullable field assignments, conditional updates and scalar/correlated subqueries through the shared AST and transaction runtime.

- Generated JSON property, array and typed map paths with nullable scalar filters, recursive payloads, snapshot selection and explicit missing/null predicates. Runtime validation and generation share JSON field/tag promotion; custom serializer signatures are discovered on fresh checkouts.

- Typed JSON model/projection fields, immutable payload snapshots, strict bounded decoding and PostgreSQL JSONB codecs. Whole-document predicates, containment and kind inspection retain payload types, model ownership, nullability and query phases through the shared AST.

- Interval model/projection codecs preserve signed months, days and elapsed time across PostgreSQL output styles. Generated interval fields supply typed summaries, predicates and drafts; query expressions add interval arithmetic, differences, components and dynamic temporal shifts. Relation grouping follows SQL interval equality without normalizing stored model values.

- Typed temporal extraction, truncation, timezone conversion, calendar/elapsed arithmetic and exact Unix-millisecond conversion through the shared expression AST. Explicit units, zones, DST resolution, nullable results and row/selected phases preserve compiler-visible contracts.

- Typed inner/left/cross lateral joins with non-executable correlated records, generated fluent report selectors, per-parent windows, preserved nullable scopes and shared query compilation/decoding.

- Typed row/selected value comparisons, computed and non-equality join conditions, explicit NULL-aware comparisons and Cartesian joins. Scalar row-subquery helpers preserve inner SELECT phases, correlation ownership and existing cardinality errors; PostgreSQL FULL JOIN planner limits remain explicit.

- Typed arithmetic and text calculations with scope-owned row/selected APIs, exact numeric conversions, nullable results and typed comparisons. Computed model orders share normal reads, pagination, chunking, locks and relation loading; computed cursor identities require declared projection fields.

- Typed numeric/temporal RANGE frames with scope-owned distance boundaries, exact/nullable values and separate calendar versus elapsed intervals. Reusable named windows share definitions and bindings while enforcing PostgreSQL inheritance, grouping and SELECT-local scope rules.

- Computed row grouping, window partition and DISTINCT ON keys, plus selected aggregate/window keys through `ProjectionKey`. Shared key matching preserves bound parameter identities, grouped subexpressions, scope ownership and existing field descriptor APIs.

- Typed row and selected conditional expressions for CASE, COALESCE and NULLIF, with explicit nullable promotion, row-predicate boundaries and shared grouping/window/correlation analysis. Standalone parameters retain codec-owned SQL types and immutable encoded values, including exact decimals, model IDs and temporal values.

- Typed aggregate `Filter` predicates for independent grouped measures, windows and relation slots, preserving field ownership, exact/nullable results, CTE/correlation composition and unfiltered cardinality checks.

- Typed `CursorFor` and `ValueCursorFor` pagination for complete projection/model, CTE, set and scalar results. Output scopes and explicit `UniqueBy` keys share generated codecs, nullable bidirectional boundaries and bounded tokens; source grouping, windows and distinct selection remain intact. Result items remain native Go slices.

- Transaction-scoped typed row locking for models, projections and selected values, with four PostgreSQL strengths, waiting/`NoWait`/`SkipLocked`, generated natural/model-key lookup and typed `Of` join scopes. Locked reads preserve complete results and eager parent loading while preventing execution through a pool or composition into unrestricted query sources.

- Typed model `Upsert`, `CreateMany` and `UpsertMany`, with composite/named conflict targets, incoming/constant/NULL assignments, stored-row conditions and explicit skipped results. One insert compiler preserves per-row omission/defaults, bounded atomic batches and complete returning results; transaction outcome errors retain the terminal's typed candidate.

- Typed `Chunk`, `ChunkByID`, `EachChunked` and `EachByID` model iteration, with preserved total windows, natural-key traversal, closed rows before callbacks and eager-load budgets per batch. `Each` now supports eager relations through bounded batches.

- Count-free simple model pagination and numbered/simple pages for typed projections, sets and selected values, with shared metadata/failure handling and preserved nested-query semantics. Simple/cursor eager loading now excludes the hidden lookahead row and releases its retained references.

- Typed window expressions with scoped partitions/orderings, ranking/distribution/navigation functions, aggregate windows, row/peer frames and exclusions; nullable results, exact codecs, CTE/correlation/recursive composition and typed projection boundaries share the query runtime.

- Typed `Distinct` and PostgreSQL `DistinctOn` read queries for complete models, projections and values; shared SELECT compilation preserves selected-row counting, scoped keys, parameter-aware ordering, CTE/set/correlation composition and ordinary typed slice results.

- Typed recursive CTEs for complete model and projection hierarchies, with UNION/UNION ALL semantics, owned working-table references, shared dependency/compiler infrastructure and PostgreSQL recursion validation.

- `SelectRecord` for complete typed models or declared reports from preserved model/alias/join/set scopes, reusing generated decoders and read-only query terminals while rejecting nullable or incomplete source scopes.

- Typed union/intersection/difference operations and their duplicate-preserving forms for complete records and single values, with output-owned fields, independent input/result windows, CTE/correlation composition and shared projection/set execution.

- Typed read-only CTE descriptors for complete model/projection records, shared dependency ordering and materialization options; joins, nested filters, model writes and relation loading use the existing compiler, codecs and result types.

- Generated `WhereHas`/`WhereDoesntHave` and parent-owned relationship existence predicates for direct and many-to-many relations, with deterministic nested aliases, target/pivot filters, reusable eager descriptors and typed model query results.

- Explicit typed correlated EXISTS, IN and scalar subqueries, nested outer scopes, nullable join scope adapters and column comparisons; the shared compiler preserves grouping rules, source isolation, parameter bounds and related-model qualification.

- Projection queries as typed derived sources, generated record field sets and nullable outer-join fields; single-value queries, typed IN/nullable-IN, EXISTS and scalar subqueries reuse the shared SELECT compiler and projection execution.

- Typed model aliases and inner/left/right/full joins, preserving source filters/windows, scoped operators, composite ON conditions and outer-row nullability; generated fluent projection builders infer complex joined scopes.

- Typed HAVING predicates and aggregate/expression ordering for projections, with count/numeric/null-aware comparison capabilities, explicit grouped-column predicates, shared SQL binding and compile-time row/group scope separation.

- Generated projection records, scope-owned selection structs and complete decoders for partial reads, grouped reports and scalar aggregates; typed nullability, explicit nullable promotion, pre-execution mapping validation and result-window counting share the common SELECT compiler.

- Generated typed relation aggregate slots with row/field/distinct counts, existence, extrema and nullable numeric summaries; exact integer/decimal arithmetic, pivot inputs, nested loading and shared budgets use the common grouped SELECT compiler.

- Generated many-to-many descriptors and loaded collections with concrete pivot models, separate typed scopes, combined database ordering, nested target/pivot loading and shared resource bounds through the common SELECT compiler.

- Numbered framework blueprints covering architecture, Rust module parity, typed persistence, model-first authentication, storage, five kernels, realtime, contracts, plugins and release gates.
- Initial Go module and documented public package boundary.
- Independent consumer import fixture, standard-library repository checks, and Make verification commands.
- Contributor and agent guidance for milestone-by-milestone framework development inside the project microVM.
- Shared application lifecycle with deterministic providers, typed constructor injection, five kernel contracts, managed critical tasks, and partial-startup/reverse-order cleanup.
- Typed layered configuration, source-only diagnostics, safe secrets, application-owned structured loggers, and controllable application clocks.
- Model-owned UUIDv7 identities, omitted/null/present value types, and immutable temporal values with explicit timezone/DST behavior.
- Public consumer lifecycle/value tests, negative compilation assertions, and targeted foundation race/fuzz coverage.
- Model/enum generation from handwritten Go declarations, complete-package overlay checking, deterministic owned outputs, stale-generation checks, and rollback for ordinary publication failures.
- Model-owned query predicates/orderings, type-specific field operators, generated mutation drafts, and validated string/integer enum serialization.
- Consumer tests for generated APIs and compile failures for wrong owners, values, IDs, operators, and nullable mutations.
- Agent completion, hover, and definition commands over standard LSP with unsaved consumer buffers, Unicode-aware positions, bounded process lifetime, protocol fixture coverage, and passing real-gopls consumer acceptance.
- Typed enum descriptors, exact serialized contract values, validated standard SQL codecs, and scalar-only operators for imported generated enums.
- Journaled generation recovery with active-process exclusion, restored deletions/creations, preserved permissions, and refusal to overwrite concurrent edits.
- Fresh-checkout declaration analysis supporting generated aliases, ignored fields, inherited enum constants, and generated import-name collisions.
- Recursive package-graph generation with checked in-memory dependencies, validation before publication, one recovery decision across packages, module/workspace input checks, and confined filesystem operations.
- Bounded TOML configuration loading through the existing typed schema, strict JSON collection keys, namespace ownership checks, value-free provenance, and consumer precedence tests.
- An explicitly invoked development-tool installation target with a separate gopls version pin; the tool adds no framework runtime dependency.
- Database runtime contracts for bounded pool acquisition, draining shutdown, parameterized execution, streaming rows, callback-scoped transactions, savepoints, and explicit commit/after-commit outcomes.
- Prepared pool construction and typed application modules, sequential connection sessions, uncertain-transaction disposal, and classifier failure isolation.
- Immutable migration registries, canonical checksums, drift inspection, a PostgreSQL session-lock/history runner, and transactional seeders with shared deterministic dependency ordering.
- Consumer migration/seeder commands with typed resources, service-free argument parsing, JSON/text reports, and confirmed progress retained on failures.
- Migration/seeder scaffolding with consumer-package compilation, explicit stable identities, exclusive file creation, shared journal recovery, and consumer-owned implementations.
- Approved pgx PostgreSQL adapter with explicit typed endpoint/TLS settings, bounded statement caching and protocol messages, SQLSTATE classification, and application-owned pools.
- Non-destructive PostgreSQL acceptance and public testing helpers covering streaming, cancellation, constraints, transaction outcomes, serialization/deadlocks, concurrent migrations, drift and seeding; a required race-enabled command also verifies the independent consumer against the database.
- Typed SQL codecs for named scalars, model IDs, nullable values, generated enums, exact decimals and temporal types, with overflow/precision checks and assignment only after successful decoding.
- Immutable exact decimal values with canonical equality, bounded arithmetic and exact string JSON; generated decimal fields/drafts and consumer compilation-failure coverage.
- Generated enum codec functions shared by standard SQL interfaces and consumer persistence, verified with valid and malformed values against PostgreSQL.
- Shared PostgreSQL model-query compiler with parameterized predicates, quoted identifiers, literal substring escaping, declaration checks and resource bounds.
- Generated complete-model hydration and typed fluent queries supporting collection/streaming reads, optional/required lookup, concrete primary keys and selected-window aggregates; compiler and real PostgreSQL consumer coverage verify their behavior.
- Generated typed create/update/delete methods, immutable draft assignments, database-default markers and automatic omitted UUID keys; a shared compiler and transaction pipeline provide scoped single-row writes with complete returning hydration.
- Composable model-write savepoints, validation before transaction acquisition, rollback on returning-row failure, and typed reconciliation candidates preserving uncertain or committed transaction outcomes.
- Numbered model pages with checked offsets and totals, plus bounded model-owned cursor pagination with generated typed getters/codecs, stable primary-key tie-breaking, nullable/mixed-direction sorting, backward navigation and query-scoped versioned tokens.
- Explicit singular/collection relation states, generated typed relation sets and ordinary Go key declarations, supporting direct belongs-to/has-one/has-many, self/natural keys and imported targets.
- Batched scoped/nested eager loading, explicit Load/LoadMissing, singular-cardinality failures and shared limits for fetched rows, nesting and attached-model expansion.
- Generalized generated field metadata to `ModelField`/`NewModelField`, shared by cursor and relation loading; this replaces the earlier cursor-specific declaration names.

- Added unverified typed `password.Hash` model/projection support, shared sensitive
  codec metadata, automatic field notices, hash-aware audit redaction and rejection
  of sensitive cursor/identity keys. Typed writes reject strings and plaintext.
- Added unverified `auth.PasswordLogin` and model-owned results: one login lookup,
  shared provider eligibility, bounded dummy verification, conditional rehash with
  no uncertain-write retries, and explicit pending/full MFA assurance. Consumer,
  failure, compiler and editor coverage is written for the milestone gate.

- Added unverified typed login lockout with atomic Redis/local authorities,
  generation/revision checks, bounded callbacks, explicit reset and typed lock
  observations. Password login composes it through `WithLockout`; shared HTTP
  errors include 429 Retry-After and protection-store failure responses. Existing
  request-rate limits remain separate. Tests are written for the milestone gate.

- Added unverified typed account-recovery flows: model/purpose-owned reset and
  verification tokens, shared hashed PostgreSQL storage, current-state binding,
  atomic model mutation/consumption and bounded pruning. Provider.CheckModel
  validates a locked model without a second lookup. Tests and consumer fixtures
  are written for the milestone gate; session/token invalidation integration,
  recovery HTTP composition and MFA remain required.

- Added unverified transactional session/token revocation and typed multi-guard
  invalidation, with exact pool ownership and scoped schema restoration. Password
  proofs now recheck a locked current model during issuance to close reset races;
  scope narrowing preserves that check. Consumer and failure/race/type/editor
  coverage is written for the milestone gate, including foundation regression.

- Consumer startup C02: typed named/default database, Redis, storage and cache assembly; nested schema-decoded tables; shared cloud credentials; bounded file/PostgreSQL caches. Acceptance is tracked in the master blueprint.
