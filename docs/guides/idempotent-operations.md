# Idempotent operations

<a id="agent-entry"></a>
## Agent entry

- [Adapt an authenticated operation](#recipe-idempotent-endpoint)
- [Declare endpoint validation](http-endpoints.md#recipe-compose-endpoint)
- [Bind and authorize a resource](http-model-binding.md#recipe-scoped-resource-policy)

<a id="recipe-idempotent-endpoint"></a>
## Adapt an authenticated operation

Enable `settings.Features.Idempotency.Enabled`. The feature uses the configured
application/environment namespace and its named database, or the database default
when its name is omitted. `services.Idempotency()` resolves the owned store.
Its migrations join `app.Migrations()` and the existing explicit migration runner.
`000002_index_retained_outcomes` replaces the caller index with
`(namespace, scope_digest, expires_at)` using [nontransactional](migrations-and-seeding.md#concurrent-indexes-and-nontransactional-statements)
`CREATE/DROP INDEX CONCURRENTLY`, so it does not block writes to a large table.
The build waits for transactions older than itself, so the migration raises its
session `lock_timeout` to 300 seconds for these statements and then restores the
runner's value. It first runs `DROP INDEX CONCURRENTLY IF EXISTS
foundry_idempotency_retained`, so an index that already has that name is dropped
and rebuilt, and it drops the old caller index only `IF EXISTS`. If the build itself
fails (for example a lock timeout behind a long transaction), PostgreSQL can leave
an INVALID `foundry_idempotency_retained` and the runner records an uncertain
statement: drop the index with `DROP INDEX CONCURRENTLY IF EXISTS
<schema>.foundry_idempotency_retained`, reconcile that statement as
`migrate.StatementNotApplied`, then run `Up` again. That run starts at the failed
statement and repeats neither the drop nor the raised `lock_timeout`: the build
waits at most the runner's `StatementLockTimeout` (10 seconds with the
application's database commands), so end long transactions before running it.
`Settings.WithDatabaseScopes` also scopes this feature for complete HTTP tests.
A store never migrates automatically. The application module starts its expiry
pruner (see [Atomicity and bounds](#atomicity-and-bounds)); a standalone
`idempotency.New` store prunes automatically only after an explicit `Start`.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `database`, `database/orm`, `events`, `idempotency`, `http/modelbinding`, `value`; the framework's `http` package is imported as `foundryhttp`.

These are the application's own declarations: `Workspace` (model with `ID int64`, `Tenant string` and `Enabled bool`) and `Order`, with their generated tables `Workspaces` and `Orders`; `Path` (the generated path `/workspaces/{workspace}/orders`, with `Workspace int64`); `Submission` (request DTO with `Name` and an optional `Memo`); `Receipt` (response DTO); and `Actor` (the authenticated actor, with `ID int64` and `Tenant string`). `BoundRequest` and the `Created` topic are:

<!-- compiled-source: tests/fixtures/consumer/idempotenthttp/application.go#order-route-types -->
```go
var Created = events.Define[Receipt]("idempotent.order", 1)

type BoundRequest = modelbinding.Input[Path, foundryhttp.NoQuery, Submission, Workspace]
```

`BoundRequest` carries the typed request as `in.Request` and the resolved workspace as `in.Model`.

Adapt an existing typed endpoint after declaring its decoding, normalization,
validation and authorization:

<!-- compiled-source: tests/fixtures/consumer/idempotenthttp/order_route.go#authenticated-idempotency -->
```go
func OrderRoute(db database.Executor, endpoint foundryhttp.AuthenticatedEndpoint[Path, foundryhttp.NoQuery, Submission, Actor, Receipt], guard auth.Guard[Actor], store *idempotency.Store, create func(context.Context, *database.Tx, Actor, BoundRequest) (Receipt, error)) foundryhttp.RouteRegistration {
	resolver := modelbinding.Define(func(ctx context.Context, path Path) (value.Optional[Workspace], error) {
		actor, err := guard.Require(ctx)
		if err != nil {
			return value.Optional[Workspace]{}, err
		}
		workspaces := Workspaces.Query().Where(orm.Eq(Workspaces.Tenant, actor.Tenant))
		return orm.Keyed(workspaces, Workspaces.Key()).Find(ctx, db, path.Workspace)
	})

	endpointReplay := foundryhttp.IdempotentAuthenticated(endpoint, store, idempotency.Definition{ID: "orders.create", Version: 1})
	operation := modelbinding.BindAuthenticatedIdempotent(endpointReplay, resolver)
	operation = modelbinding.AuthorizeAuthenticatedIdempotentResource(
		operation,
		func(_ context.Context, _ Actor, in BoundRequest) error {
			if !in.Model.Enabled {
				return foundryhttp.Forbidden
			}
			return nil
		},
	)

	operation = modelbinding.AuthenticatedIdempotentHeaders(operation, func(_ context.Context, result Receipt) ([]foundryhttp.ResponseHeader, error) {
		return []foundryhttp.ResponseHeader{{Name: "Location", Value: foundryhttp.HeaderValue("/orders/" + result.ID.String())}}, nil
	})
	return operation.Handle(func(_ context.Context, actor Actor, _ BoundRequest) (idempotency.Scope, error) {
		return idempotency.NewScope(actor.Tenant, strconv.FormatInt(actor.ID, 10))
	}, create)
}
```

The resolver reads the authenticated actor from the same guard that secured the
endpoint. It filters by tenant before looking up the workspace key. Both a foreign
workspace and an absent workspace return 404. The enabled-workspace policy runs
before execution and before every replay.

Supply the transaction callback with the existing outbox producer:

<!-- compiled-source: tests/fixtures/consumer/idempotenthttp/order_route.go#create-order-transaction -->
```go
func CreateOrder(ctx context.Context, tx *database.Tx, actor Actor, in BoundRequest, producer *events.Outbox) (Receipt, error) {
	order, err := orm.Insert(ctx, tx, Orders.Table,
		orm.Set(Orders.WorkspaceID, in.Model.ID),
		orm.Set(Orders.Caller, actor.ID),
		orm.Set(Orders.Name, in.Request.Body.Name),
	)
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{ID: order.ID, Name: order.Name, Memo: in.Request.Body.Memo, Score: 1}
	if _, err := Created.Enqueue(ctx, tx, producer, receipt); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}
```

The complete
[independent consumer](../../tests/fixtures/consumer/idempotenthttp/application.go)
uses these functions with required authentication, a bound workspace, its current resource policy,
typed ORM assignments, typed DTOs and the existing outbox. The authenticated adapter
passes the concrete actor to both callbacks. The model-binding adapter additionally
passes its concrete bound request. `foundryhttp.PrepareIdempotent` (and
`foundryhttp.PrepareAuthenticatedIdempotent`) is the lower-level composition point
for resolving current resources and returning a transaction callback; its
preparation runs on every request, even when the stored success will be replayed.

Use the supplied transaction for **all** business writes and durable dispatch.
The callback never owns outer commit. Captured pools, external provider calls and
process-local callbacks cannot join this guarantee. Long external work belongs in
an existing outbox job; return a typed accepted response after enqueueing it.

## Request and replay contract

Clients send one `Idempotency-Key` containing 16–256 ASCII letters, digits,
periods, colons, underscores or hyphens. A deployment may lower the maximum.
Use a random UUID or stronger random value. Length validation cannot prove entropy.
Create the key once per logical submission, and reuse it across network retries.

Scope comes from trusted tenant/caller identity. Never derive it from an arbitrary
client header. Use [webhook verification](webhooks.md) to authenticate provider signatures and
account/delivery identity before every claim or replay; the
[webhook test](../../tests/fixtures/consumer/idempotenthttp/publication_test.go)
uses the reusable production adapter. A signed URL by itself does not authenticate a
webhook body. The `foundryhttp.VerifyWebhook` middleware sets the key itself: it
replaces any caller-supplied `Idempotency-Key` with a digest of the verified
provider and delivery ID. That key is 64 characters, so a store that serves webhook
routes needs `MaxKeyBytes` of at least 64. Authentication, request policy and
bound-resource policy run again before a stored protected result can be returned.
Their decisions are not cached.

Request validation also runs on every attempt, before the replay lookup. On an
idempotent endpoint, do not declare a rule, such as `Unique` or `Exists`, whose
answer the successful execution changes: the retry of a committed submission
would be refused with 422 and the stored success would never be replayed. Enforce
such a rule with a database constraint or a check inside the transaction
callback, and map its error to a declared one.

The fingerprint covers prepared path, query, declared headers and body values through the same
runtime codecs. Object order, whitespace and exact decimal spellings normalize;
array order and omitted/null/zero distinctions remain significant. Path/query/form
values use their existing typed URL codecs. Credentials, request IDs and trace
headers are excluded. Operation-relevant inputs must be declared in those typed
sources; use the core's explicit typed input codec for a non-HTTP adapter with
additional semantic inputs. Do not capture undeclared request state in a callback.

Header-bearing endpoints use `prepared-path-query-headers-body-v2`. Their input
identity includes the sorted header declarations; their fingerprint includes
canonical names, presence bits and formatted prepared values. An absent optional
header differs from an empty value. Different raw inputs that prepare to the same
typed value replay together. Header-free endpoints retain the exact v1 input
identity and bytes (`prepared-path-query-body-v1`). Adding or changing header
declarations changes the input contract: plan an operation-version transition
with the same care as other fingerprint changes. A new version can execute an
old key again.

Replay recomputes additive `Vary` from the current declared request headers,
including absent optional fields. It does not persist `Vary` as a replayable
application response header. See [typed request headers](http-endpoints.md#typed-request-headers)
for CORS configuration and unsigned-header behavior on signed URLs.

POST, PUT, PATCH and DELETE support JSON or empty responses with a single
success status.
Inputs may be JSON, URL-encoded forms or empty. Multipart/files/streams, credential
issuance and session mutation are outside this contract. Optional anonymous identity
has no implicit scope; use required authentication or a verified provider adapter.
The ordinary session adapter may authenticate, but mutation is disabled before
its mutation callback can run.

`IdempotentHeaders` and its authenticated adapters can prepare `Location`,
`Content-Language` and `ETag` inside the transaction. The operation validates the
values and rejects duplicates. Exact response bytes,
status and these application headers are persisted before commit. Compression and
incidental security/request headers are regenerated on delivery. Cookies,
credentials, framing and request/trace headers cannot be stored. Foundry applies
the same middleware requirement at every `ApplyMiddleware` call around an
idempotent router, including around an already wrapped router or a parent that
dispatches to an idempotent router through `DefineFallback`. If your custom
wrapper preserves the contract, call `wrapper.PreservesIdempotentResponses()` on
the middleware declaration you pass to `ApplyMiddleware`, `Use`,
`ActorMiddleware`, or `RegisterMiddleware`. Strict error presentation also
requires audited framework middleware. Foundry admits `http.StatementDetector`
on idempotent routers and on idempotent routes through `Use`. Native wrappers
outside Foundry's assembly remain the caller's responsibility.

| Outcome | Behavior |
| --- | --- |
| Missing/invalid key | Declared 400; no callback or claim |
| Same retained scope/key/input that still passes authorization, binding and validation | Original success representation; no second callback/outbox |
| Different meaningful input | Declared 409 mismatch; stored content stays private |
| Same scoped key still uncommitted after `DuplicateWait` | Declared 409 in progress, bounded `Retry-After`; same key on retry |
| Caller retention quota exhausted | Declared 429; no committed new claim |
| Local admission saturated (`fault.Overloaded`) | Declared 503 unavailable, bounded `Retry-After`; nothing started |
| Callback's own lock timeout | Declared 503 unavailable; everything rolled back; same key on retry. On a route with a [strict error policy](http-application-errors.md#recipe-strict-error-policy) it is the mapped internal 500, unless the callback returns a declared error or an [error translation](http-application-errors.md#recipe-translate-errors) matches |
| Business/encoding/storage failure before commit | Claim, business and outbox roll back together |
| Commit acknowledgment unknown | Reconcile on primary or declared 503; never rerun immediately |
| Known commit with later operational failure | Preserve/publish committed result and report the failure |
| Current authentication, authorization, binding or validation denies replay | Current safe error, such as 401, 403, a bound-resource 404 or a validation 422. The stored response stays private. |
| Changed result contract accepts stored bytes | Original success representation (compatible evolution) |
| Stored hash/representation invalid or incompatible | Declared 503; no automatic re-execution |

The core `Operation[I,R].Run` returns `Result[R]` plus error. A result with
`Committed()==true` can accompany an operational error after commit or successful
reconciliation; report that error while preserving the outcome. `Value` retains R,
`Encoded` returns owned stored bytes, and diagnostics redact keys/scopes/results.
`Result.FailureSource()` returns the idempotency `Code` (`BadKey`, `Mismatch`,
`InProgress`, `Capacity` or `Unavailable`) and `true` for a classified
idempotency rejection. It returns `("", false)` when no source is recorded,
including for handler errors. Strict HTTP presentation uses the source to map
uncommitted failures.
Raw request input is never persisted, only its domain-separated digest. Stored
response content still requires ordinary database access control and retention.

## Atomicity and bounds

The runner explicitly uses the primary at Read Committed. One transaction inserts
the unique claim, executes the callback and stores the complete result. A duplicate
uses `INSERT ... ON CONFLICT DO NOTHING`, then a **fresh statement** to load the
committed winner. There is no committed in-progress lease or live-transaction
takeover. Process death before commit rolls back; process death after commit leaves
the complete result. A failed socket write cannot undo that commit.

Defaults are 32 active operations per store instance, 1,000 retained records per
trusted caller across operations, 256 KiB semantic input/result envelopes, a
15-second transaction deadline, a 1-second duplicate wait and seven-day retention.
The database and HTTP kernel add their existing independent bounds. Local admission
queues in FIFO order for at most five seconds (and the request deadline), then
returns a retryable 503 without starting the operation.

`DuplicateWait` bounds only the claim's wait for an uncommitted winner of the same
scoped key. The runner restores the caller's `lock_timeout` before the callback
runs, so application lock waits are bounded by that setting (if the connection has
one), the transaction's statement timeout and the context instead; a lock timeout
inside the callback rolls back and returns `Unavailable` (over HTTP, as in the
table above), never 409 in progress. Nothing serializes one caller's operations
with each other, across keys or instances.

The caller quota counts **unexpired** committed outcomes after the new claim, using
a bounded indexed read of at most `MaxRetainedPerCaller` rows. It takes no lock:
concurrently executing new operations of one caller cannot see each other's
uncommitted claims, so retained outcomes can exceed the quota by at most that
caller's concurrently executing new operations (each instance admits at most
`MaxActive`). Existing replays do not need quota. Callbacks must honor cancellation;
Go cannot forcibly stop application code while safely releasing resources it still owns.

Infrastructure statements run inside the runner-owned transaction with
transaction-local settings rather than savepoint scopes: one statement captures
the caller's `search_path`/`lock_timeout` and applies the store schema and bounds,
one restores them before the callback, and completion selects the store schema
and writes the result as the transaction's last statements. Any failure rolls the
whole transaction back.

The result envelope contains the exact body as bytes, so its storage budget includes
base64/envelope overhead in HTTP mode. Large-response workloads should choose
explicit limits and measure their shape. Input canonicalization uses the shared
bounded JSON parser, its decimal limit, depth 64 and 10,000-node ceiling.

Expiry establishes when a completed result may be removed. `store.Prune(ctx, limit)`
targets at most 1,000 completed, expired rows in this application namespace and
skips locked rows. It never removes a live uncommitted claim. `Config.PruneInterval`
(default ten minutes) schedules the store-owned pruner that `Start` and the
application module run: each sweep deletes up to `PruneBatch` (default 500) rows
per statement, at most 16 statements, using an ordinary admission slot. A failure
is logged once with a redacted diagnostic (a standalone store logs only when built
with `idempotency.WithLogger`) and retried at the next interval; it never
stops the application. `Close` stops the pruner and waits for a running sweep. Set
`PruneInterval` to zero to disable automatic pruning and schedule `Prune` yourself,
for example through the configured [housekeeping schedule](production-operations.md#housekeeping-schedule), which prunes on the scheduler
leader only while the store-owned pruner is disabled.
Expired records still replay until pruned, but no longer count toward the caller
quota. Repository tests use isolated schemas and namespaces.
After removal, the same key can execute again; this is one committed local outcome
per **retained scoped key**, not exactly-once network delivery or external effects.

The request identity covers the declared request contract, not only its wire
shape: the path, query, header and body declarations with their presentation
hints (kind, label and help), the Go names and package paths of JSON body types
and enum types, the `BodyExample`, and whether the endpoint declares request
preparation. A deployment that changes one of them and keeps the operation
version answers an unchanged retry of a retained key with the 409 mismatch. A
retained key means a submission committed, so the client must not send it again
under a new key: it reads the affected resource instead.

Changing normalization or wire schemas requires an operation-version decision.
A changed input schema/fingerprint conflicts with an old key. A changed **result**
contract (encoding identity) does not make retained outcomes unavailable by itself:
replay decodes the exact stored representation with the current codec (and, over
HTTP, the current status and header policy) and returns it when that succeeds, so
compatible evolution such as an added optional field keeps working. An outcome the
current codec rejects remains unavailable until it expires and is pruned; Foundry
never treats it as expired or re-executes it early, because the committed callback
may already have written data or enqueued durable work. Use strict codecs (the
generated JSON descriptors validate required fields) so an incompatible outcome is
rejected rather than coerced. Changing operation version creates a new address and
can execute an old key again, so coordinate rollout and clients deliberately.
The core supports explicit versioned encoding for non-HTTP operations using
`JSONInput`, `JSONEncoding`, or a bounded adapter of existing codecs.

## Generated clients and verification

The client manifest carries replay policy, required key bounds, allowed headers
and declared outcomes. OpenAPI exports the required header and `Retry-After`.
Generated TypeScript requests require a branded `IdempotencyKey`. Create it once
for a submission and retain it with the request object, as the `idempotencyKey`
property of an operation your contract declares idempotent. `sdk` is the generated
client module. If delivery is uncertain, reconcile or retry the same request with
the same key; never generate another key for the same submission:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#submission-key -->
```typescript
export function submissionKey(): sdk.IdempotencyKey {
  return sdk.idempotencyKey(crypto.randomUUID());
}
```

Pass a function that calls your generated operation as `send`. The generated
client exposes no flag that marks a failure as safe to retry, so the recipe retries
only a network failure (the
`TypeError` that `fetch` rejects with) or a response timeout (`TimeoutError`), sending
the unchanged request with the same key. A server answer (`APIError`, or a response
that breaks the contract) and an abort are thrown as they are; adapt the test to your
transport:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#idempotent-retry -->
```typescript
export async function submitWithRetry<Request extends { idempotencyKey: sdk.IdempotencyKey }, Response>(
  send: (request: Request) => Promise<Response>,
  request: Request,
): Promise<Response> {
  try {
    return await send(request);
  } catch (error) {
    // fetch rejects with a TypeError on a network failure and the transport raises a
    // TimeoutError when no response headers arrive: delivery is uncertain, so send
    // the same request unchanged, with the same key.
    if (error instanceof TypeError || (error instanceof DOMException && error.name === "TimeoutError")) {
      return send(request);
    }
    // An APIError or contract error means the server answered; an abort was requested.
    throw error;
  }
}
```

`APIError` exposes the safe code/status and bounded retry delay. The client owns the
header and rejects conflicting raw-header overrides. Each generated operation also
exposes its declared `errorCode` union; JavaScript exceptions remain ordinary errors.

Acceptance sources cover independent app instances, real commits/outbox delivery,
current auth/resource policy, failures before response publication, lost commit
acknowledgments, process termination/restart, typed compiler/editor/client contracts,
bounded fuzzing and native costs. The cost harness reports fresh/replayed/contended
requests, SQL driver commands, scoped checkouts, outer transaction residence time,
stored bytes and allocations. Warm command/checkouts explain expected round trips;
these counts are not packet-level network measurements. Outer transaction residence
bounds the claim row's lock lifetime and includes waiting and callback work; it is
not an isolated PostgreSQL lock timer.

`BenchmarkIdempotentPostgres` (`idempotency/benchmark_postgres_test.go`, needs the
private PostgreSQL test configuration) is a runner microbenchmark of the new,
replay and contended modes for one business INSERT and a 15-byte core result.
Compare its deterministic command counts and allocations rather than wall time.

The contended iteration contains two requests and a deliberate one-millisecond
winner hold. Samples use fresh key namespaces so repeats never mislabel replays
as new work. The remaining savepoint pairs belong to the typed model writes for
the claim and completion; applications should measure their own DTO and callback sizes.
