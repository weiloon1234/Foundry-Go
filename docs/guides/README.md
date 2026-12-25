# Guides

Read the sections in order when you are new; otherwise open the one line that matches your task.
Each guide is listed once, as a list item that starts with its link; `make docs-check` refuses a guide the index leaves out or lists twice, and an entry whose guide does not exist.

## Start here

- [Using Foundry-Go in a team project](team-adoption.md) - open when starting an application: module layout, pinned tool and what you own.
- [A complete typed API workflow](typed-api-workflow.md) - open when seeing one feature end to end, from model to HTTP endpoint to client.
- [Names you might guess](names-you-might-guess.md) - open when a name you expected from Laravel or Go does not compile.
- [Application bootstrap](application-bootstrap.md) - open when assembling an application with `application.New`.
- [Application console](application-console.md) - open when writing `cmd/artisan`, adding a command, or replacing a copied console.
- [Configured consumer profile](consumer-startup-acceptance.md) - open when you want the smallest runnable application, with no external service.
- [Application foundation](foundation.md) - open when you compose providers, lifetimes and cleanup yourself.
- [Named services and defaults](named-services.md) - open when you need more than one database, cache, disk or other named service.
- [Generated typed deployment configuration](generated-configuration.md) - open when declaring your own typed configuration.
- [Configured supporting services](supporting-services.md) - open when assembling jobs, events and other services on one builder.
- [Supporting APIs](supporting-apis.md) - open when looking for the small helper packages before writing your own.
- [Typed foundational values](typed-values.md) - open when handling omitted, null and supplied values.
- [Application timezone and date helpers](application-timezone.md) - open when setting the time zone and using the date helpers.

## Which one do I need?

To tell other code something happened:

- **Events** ([events](events.md)): typed listeners in this application; a listener can be queued, and publication can wait for commit.
- **Outbox** ([outbox](outbox.md)): the message is stored in the same transaction as the write and published later, so a crash does not lose it.
- **Pub/sub** ([pubsub](pubsub.md)): short-lived fan-out between instances; a subscriber that is not listening misses it.
- **Notifications** ([notifications](notifications.md)): a message for a recipient, delivered through channels such as email, inbox and WebSocket, with stored progress.

To store a value that is not a column:

- **Metadata** ([model extensions](model-extensions.md#typed-metadata)): a typed value attached to one model record.
- **Settings** ([settings](settings.md)): a typed value of the application as a whole, editable at run time; not deployment configuration or secrets.

To see what the application did:

- **Audit** ([audit](audit.md)): a transactional history of model changes and domain actions.
- **Telemetry** ([persisted telemetry](persisted-telemetry.md)): best-effort recent operational history; not an audit log.
- **Diagnostics** ([production diagnostics](production-diagnostics.md)): protected endpoints for the current health and state; [observability](observability.md) exports traces.

To get related data:

- **Find** ([model queries](model-queries.md)): one model by its key.
- **Relation** ([model relations](model-relations.md)): related models loaded in batches and kept as typed fields.
- **Join** ([joins](model-joins.md)): one statement that filters or selects across several inputs.

## First endpoint

- [Typed routes and named URLs](http-routing.md) - open when declaring routes and generating their URLs.
- [Staged route declarations](flat-routes.md) - open when a route declaration is nesting or growing hard to read.
- [Typed HTTP endpoints](http-endpoints.md) - open when binding a typed handler to a route.
- [Generated JSON DTO contracts](http-dtos.md) - open when declaring request and response bodies.
- [Generic DTO contracts](generic-dtos.md) - open when a DTO has type parameters.
- [Tagged payload unions](tagged-unions.md) - open when a body field can be one of several shapes.
- [HTTP request limits, attribution and errors](http-requests.md) - open when you need request identity, body limits or the shared error response.
- [Typed JSON response preparation](http-responses.md) - open when preparing a JSON response body.
- [Presence through JSON and query transport](http-presence.md) - open when an update must tell omitted from null.
- [Typed query parameters](http-queries.md) - open when reading typed query parameters.
- [Typed query composition and defaults](http-query-composition.md) - open when reusing filter bindings inside a larger query.
- [Typed path and query contracts](http-parameter-contracts.md) - open when inspecting how path and query values are parsed.
- [Generated typed path bindings](http-path-generation.md) - open when generating path bindings from a parameter struct.
- [Native URL floats and callback ownership](http-url-scalars.md) - open when using custom scalar types in URLs.
- [Typed route-model binding](http-model-binding.md) - open when turning a path key into a model before the handler runs.
- [Alternate keys and nested model binding](scoped-model-binding.md) - open when binding nested resources that must belong to their parent.
- [Typed validation](validation.md) - open when validating request fields.
- [Expanded rules and concurrent validation](validation-expanded.md) - open when looking for the equivalent of a Laravel validation rule.
- [Request-aware validation messages](validation-messages.md) - open when translating or overriding validation messages.
- [Typed forms and request lifecycle](forms-request-lifecycle.md) - open when accepting URL-encoded forms or preparing and authorizing a request.
- [Application HTTP errors](http-application-errors.md) - open when returning your own typed error codes.
- [Typed HTTP pagination](http-pagination.md) - open when returning numbered or simple pages.
- [Typed HTTP cursor pagination](http-cursor-pagination.md) - open when returning cursor pages.
- [Typed multipart uploads](http-uploads.md) - open when accepting file uploads.
- [Typed file downloads](http-downloads.md) - open when returning a file or other seekable download.
- [Typed stream responses](http-streams.md) - open when streaming a response from a source.
- [Native streaming JSON value contracts](http-streaming-json.md) - open when a custom value reads or writes its own JSON stream.
- [Native custom JSON value contracts](http-custom-json.md) - open when a custom type has its own JSON form and needs a contract.
- [Typed JSON object keys](http-json-map-keys.md) - open when a DTO map uses typed keys.
- [Shared source identities for transport contracts](http-source-identities.md) - open when generated contract names differ between packages or `main`.
- [HTTP middleware](http-middleware.md) - open when adding middleware to a router or route.
- [HTTP kernel](http-kernel.md) - open when configuring the server, its limits and shutdown.
- [Static assets and SPA routing](http-assets.md) - open when serving static files or single-page applications.
- [Public URLs and HTTPS behind proxies](http-public-urls.md) - open when building absolute URLs, inside a request or outside one.
- [Typed temporary URLs](http-signed-urls.md) - open when issuing URLs that expire or cannot be altered.
- [Typed cookies and cookie signing](http-cookies.md) - open when reading and writing signed or encrypted cookies.
- [Browser response sharing](http-cors.md) - open when a browser on another origin calls your API.
- [Typed security-header defaults](http-security-headers.md) - open when setting security response headers.
- [Typed Content Security Policy](http-content-security-policy.md) - open when declaring a Content Security Policy.
- [HTTP response compression](http-compression.md) - open when compressing responses.
- [Automatic ETags](http-etags.md) - open when answering conditional requests.
- [Trusted proxy client addresses](http-trusted-proxy.md) - open when running behind a proxy or load balancer.
- [Idempotent operations](idempotent-operations.md) - open when a repeated request must not run the work twice.
- [Typed rate limiting](rate-limiting.md) - open when limiting how often a key may act.
- [Inbound webhook verification](webhooks.md) - open when receiving signed calls from another provider.
- [Localization](localization.md) - open when translating application messages.
- [Countries](countries.md) - open when you need country reference data.
- [Normalize and validate phone numbers](phone.md) - open when parsing and validating phone numbers.

## Models and queries

- [PostgreSQL](postgresql.md) - open when connecting to PostgreSQL.
- [Database runtime](database-runtime.md) - open when using pooling, transactions or parameterized SQL directly.
- [Primary and read database pools](database-routing.md) - open when splitting reads and writes across connections.
- [Typed database values](database-codecs.md) - open when storing a custom Go type in a column.
- [Binary model values](binary-models.md) - open when storing bytes.
- [Typed JSON models and queries](json-models.md) - open when storing a typed JSON payload in a column.
- [Migrations and seeding](migrations-and-seeding.md) - open when changing the schema or seeding data.
- [Declare a model once](model-declarations.md) - open when declaring a model.
- [Model, enum and transport generation](model-generation.md) - open when generating tables and identities from declarations.
- [Start a model declaration](model-scaffolding.md) - open when creating a new model file.
- [Stored model references and attribution](model-references.md) - open when using model identities and references.
- [Typed model queries](model-queries.md) - open when reading models with typed predicates.
- [Typed model retrieval events](model-retrieval.md) - open when running code as models are read.
- [Explicit model accessors](model-accessors.md) - open when mapping stored values into response values.
- [Typed model field mutators](model-mutators.md) - open when the written value differs from the stored value.
- [Managed model timestamps](model-timestamps.md) - open when maintaining created and updated times.
- [Soft deletion and restoration](model-soft-deletes.md) - open when hiding rows instead of removing them.
- [Model global scopes](model-global-scopes.md) - open when a tenant or visibility rule must apply to every query.
- [Typed model writes](model-writes.md) - open when creating, updating and deleting one model.
- [Typed model field changes](model-changes.md) - open when inspecting what a write changed.
- [Typed model hooks](model-hooks.md) - open when running code around model writes.
- [Lifecycle-aware lookup writes](model-lookup-writes.md) - open when find-or-create and update-or-create writes.
- [Typed conflicts and batch inserts](model-upserts.md) - open when inserting with a conflict rule.
- [Bounded per-model batch writes](model-batch-writes.md) - open when writing many models with each one's lifecycle.
- [Update and delete using typed sources](model-source-writes.md) - open when updating from another query's rows.
- [Insert models from a typed query](model-insert-from-query.md) - open when inserting the result of a query.
- [Typed query pagination](model-pagination.md) - open when paging a model query.
- [Cursor pagination for complete results](result-cursor-pagination.md) - open when cursor paging over projected results.
- [Bounded model iteration](model-chunks.md) - open when processing more rows than fit in memory.
- [Model pruning](model-pruning.md) - open when deleting old rows on a policy.
- [Typed model relations](model-relations.md) - open when declaring and loading related models.
- [Typed relation writes](model-relation-writes.md) - open when attaching, detaching and writing related rows.
- [Filter models through relationships](model-relationship-filters.md) - open when filtering by whether related rows exist.
- [Typed relation aggregates](model-aggregates.md) - open when counting or summing, also per parent.
- [Typed aggregate filters](model-aggregate-filters.md) - open when filtering on aggregate results.
- [Declared query projections](model-projections.md) - open when selecting a record that is not a whole model.
- [Typed joins and scoped fields](model-joins.md) - open when joining typed inputs in one statement.
- [Typed value comparisons and join conditions](value-comparisons-and-joins.md) - open when comparing two SQL operands.
- [Typed lateral joins](lateral-joins.md) - open when the joined rows depend on each outer row.
- [Typed subqueries and derived records](model-subqueries.md) - open when putting a query inside another query.
- [Typed correlated subqueries](model-correlations.md) - open when an inner query refers to the outer row.
- [Typed common table expressions](model-ctes.md) - open when naming a subquery with a common table expression.
- [Typed recursive common table expressions](model-recursive-ctes.md) - open when walking a tree or graph.
- [Typed set operations](model-set-operations.md) - open when combining queries with union, intersect or except.
- [Typed distinct reads](model-distinct.md) - open when removing duplicate rows.
- [Typed window functions](model-windows.md) - open when ranking or running totals.
- [Typed RANGE frames and named windows](window-ranges-and-names.md) - open when named windows and range frames.
- [Typed query recipes](query-recipes.md) - open when you know the query shape but not which API writes it.
- [Typed conditional expressions](conditional-expressions.md) - open when choosing a value per row with CASE.
- [Typed arithmetic and text calculations](scalar-calculations.md) - open when calculating values per row.
- [Typed field computations](typed-field-computations.md) - open when computing from declared fields.
- [Typed temporal queries](temporal-calculations.md) - open when calculating with dates and times.
- [Typed interval models and calculations](interval-queries.md) - open when storing and querying intervals.
- [Computed query keys](computed-query-keys.md) - open when grouping or partitioning by a computed value.
- [Geographic distance](geographic-distance.md) - open when ordering or filtering by distance.
- [Trigram search](trigram-search.md) - open when fuzzy text search.
- [Transaction-scoped row locking](row-locking.md) - open when reading a row and locking it against writers.
- [Transaction-required correlation and lateral joins](transaction-correlations.md) - open when a correlated query must keep its locks.
- [Transaction-required query composition](transaction-query-composition.md) - open when composing subqueries or CTEs that lock rows.
- [Typed PostgreSQL query plans](query-plans.md) - open when inspecting how PostgreSQL will run a query.
- [Query build resources](query-build-resources.md) - open when compile memory or time grows with your queries.
- [ORM performance](orm-performance.md) - open when measuring query cost.
- [Model extensions](model-extensions.md) - open when attaching translations, files or metadata to a model.
- [Model extension slots](model-extension-slots.md) - open when declaring those extensions as model fields.
- [Model attachments](attachments.md) - open when managing files that belong to a model.
- [Typed datatables and exports](datatable.md) - open when building a filterable, sortable, exportable table.
- [Settings](settings.md) - open when letting the application store its own typed settings.

## Authentication and security

- [Model-first authentication](authentication.md) - open when declaring guards, requiring a signed-in model, or deciding what it may do (policies and permissions).
- [Typed password hashing](password-hashing.md) - open when storing and checking passwords.
- [Typed persistent sessions](sessions.md) - open when signing in with server-side sessions.
- [Browser sessions and CSRF](browser-sessions.md) - open when serving a browser with cookies and CSRF protection.
- [Typed personal and renewable tokens](tokens.md) - open when issuing bearer tokens.
- [Typed credential access scopes](access-scopes.md) - open when limiting what a token may do.
- [Typed MFA factors](mfa.md) - open when adding TOTP and recovery codes.
- [Typed login lockout](login-lockout.md) - open when locking out repeated failed sign-ins.
- [Typed account recovery](account-recovery.md) - open when password reset and email verification.
- [Credential changes and transactional revocation](credential-changes.md) - open when revoking sessions and tokens after a credential change.
- [Authentication events and maintenance](auth-operations.md) - open when observing security events and retiring accounts.
- [Social login with OAuth 2.0 and OpenID Connect](social-login.md) - open when signing in with an external provider.
- [Authenticated encryption](encryption.md) - open when encrypting values at rest or in cookies.

## Background work

- [Typed events and transaction-aware dispatch](events.md) - open when telling other code that something happened.
- [Transactional outbox](outbox.md) - open when a message must be stored with the business write.
- [Jobs and the worker kernel](jobs.md) - open when running work later with retries.
- [Worker operations and failed jobs](jobs-operations.md) - open when inspecting, retrying or cancelling jobs.
- [Job trace envelopes](job-trace-rollout.md) - open when checking the job envelope format workers accept, or carrying traces into jobs.
- [Scheduler kernel](scheduler.md) - open when running work on a calendar.
- [Typed caching](caching.md) - open when caching typed values.
- [Distributed cache Remember](distributed-cache.md) - open when coordinating a cache between instances.
- [Typed leases](leases.md) - open when only one holder may act on a resource at a time.
- [Redis connections and typed caching](redis.md) - open when connecting to Redis.
- [Typed Redis hashes, sets, sorted sets and lists](redis-data.md) - open when using hashes, sets, sorted sets and lists.
- [Scoped Redis commands, pipelines and scripts](redis-commands.md) - open when you need a Redis command the typed APIs do not cover.

## Files and mail

- [Typed storage](storage.md) - open when storing and reading objects on local disk or S3-compatible services.
- [Imaging](imaging.md) - open when resizing and converting images.
- [Email](email.md) - open when sending mail.
- [Notifications](notifications.md) - open when notifying a recipient through several channels.

## Realtime

- [WebSocket channels and protocol](websocket.md) - open when declaring channels and pushing messages to browsers.
- [Distributed WebSocket runtime](websocket-distributed.md) - open when running more than one instance.
- [Plain WebSocket endpoints](websocket-plain.md) - open when a client speaks plain WebSocket, not the channel protocol.
- [Typed pub/sub](pubsub.md) - open when fanning short-lived messages out between processes.

## Frontend client

- [Client contracts and TypeScript](client-contracts.md) - open when exporting OpenAPI and the TypeScript client.
- [Typed client descriptors and presentation](client-descriptors.md) - open when inspecting operations and schemas at run time in the client.
- [Forms bound to the generated SDK](client-forms.md) - open when building forms from the generated fields.

## Testing

- [Developer tooling and testing](developer-tooling-and-testing.md) - open when writing application tests (fakes for jobs, events, email and storage, factories, the test clock) or using the CLI checks.
- [Isolated PostgreSQL HTTP tests](isolated-http-tests.md) - open when running HTTP tests against isolated data.

## Debugging and observability

- [Configured logging](logging.md) - open when configuring application logs.
- [Typed model history and domain auditing](audit.md) - open when keeping a history of who changed what.
- [Shared observations and trace context](observability.md) - open when exporting traces and error reports.
- [Persisted telemetry](persisted-telemetry.md) - open when keeping recent metrics and errors in PostgreSQL.
- [Protected production diagnostics](production-diagnostics.md) - open when exposing protected health and status endpoints.
- [Outbound HTTP clients](http-client.md) - open when calling other services and inspecting those calls.
- [Go language tooling for agents](agent-language-tooling.md) - open when using Go language tooling from an agent.

## Operations

- [Production operations](production-operations.md) - open when binding operational routes and owning the lifecycle.
- [Readiness and maintenance](readiness-and-maintenance.md) - open when readiness checks and maintenance mode.
- [Native developer resource measurements](developer-resource-measurements.md) - open when judging how much memory and time builds take.

## Deployment

- [Deployment operator contract](deployment.md) - open when learning what the deployment tools do; start here.
- [Deployment declarations and offline validation](deployment-declarations.md) - open when writing the files an application commits for deployment.
- [Bootstrap secrets and credential replacement](deployment-credentials.md) - open when preparing or replacing the private inputs of a host.
- [Host layout, shared services and certificates](deployment-host-services.md) - open when understanding what the tool installs on a host.
- [Release lifecycle, configuration and tool upgrades](deployment-releases.md) - open when releasing, rolling back or upgrading the host tools.
- [Release storage probe and R2 attachment disks](deployment-storage.md) - open when an instance uses private cloud storage.
- [Large-upload ingress](deployment-uploads.md) - open when enabling large uploads.
- [Backups, restore drills and point-in-time recovery](deployment-backups.md) - open when configuring backups and restore drills.
- [Recovering onto a replacement host](deployment-recovery.md) - open when replacing a lost server or proving a backup.
- [Deployment acceptance for framework contributors](deployment-acceptance.md) - open when changing the deployment tools themselves.

## Host capabilities

- [Host capabilities](host-capabilities.md) - open when running custom services beside the application; start here.
- [Host capabilities: declaring services and loading bindings](host-capabilities-declarations.md) - open when adding a custom service declaration.
- [Host capabilities: topology and profile field reference](host-capabilities-reference.md) - open when looking up a topology or profile field.
- [Host capabilities: secret configuration templates and release-carried artifacts](host-capabilities-service-files.md) - open when rendering secrets into a daemon's files or shipping an artifact.
- [Host capabilities: numbered copies](host-capabilities-copies.md) - open when a role runs in more than one copy.
- [Host capabilities: shared file directories](host-capabilities-shared-directories.md) - open when roles exchange files.
- [Host capabilities: Unix sockets and loopback-confined roles](host-capabilities-private-listeners.md) - open when connecting a daemon over a private socket or loopback.
- [Host capabilities: public listeners, PROXY protocol and DNS](host-capabilities-public-listeners.md) - open when exposing a raw TCP port.
- [Host capabilities: rehearsing locally](host-capabilities-rehearsal.md) - open when trying a release on a disposable host first.
- [Host capabilities: support, commands and operation](host-capabilities-operations.md) - open when preparing and operating a feature instance.
- [Host capabilities: backup and replacement-host recovery](host-capabilities-recovery.md) - open when backing up or recovering a feature instance.
- [Host capabilities: troubleshooting a feature instance](host-capabilities-troubleshooting.md) - open when a feature deploy or start was refused.

## Contributing

- [Contributing to Foundry-Go](contributing.md) - open when changing the framework itself.
- [Plugins](plugins.md) - open when packaging reusable code for several applications.
