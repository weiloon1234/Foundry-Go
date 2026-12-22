# 07 — Model lifecycle, events, and audit

## Purpose and prerequisites

Prerequisites: [05](05-typed-model-and-query-core.md), [06](06-relations-and-advanced-queries.md). Deliver Laravel-style model behavior with typed models, drafts and change sets.

## Typed public contracts

Native writes use typed `orm.Assignment[M]` values and `orm.Write[M]` drafts.
Attach a package-local factory returning `orm.Hooks[M]` with `hooks=name` on the
model directive. Hooks receive the concrete draft or stored model and the
transaction; post-write hooks receive `orm.Changes[M]`. Provider observers use
`orm.NewObserver` and `orm.RegisterObserver` for the same typed database pool.

`orm.WriteSet` supplies an assignment, nullable assignment constructors supply
explicit NULL, and `orm.WriteUnset` restores omission. Regular model structs retain
exported Go fields. Domain getters are ordinary typed methods; field reads and
in-memory assignment do not perform hidden database I/O.

Change sets must distinguish assigned fields from changed stored values. Compare the locked pre-write snapshot with the fully hydrated write result after mutators and database defaults/triggers; assigning an email that normalizes to its existing value is assigned but unchanged. A missing model snapshot on creation/deletion is distinct from a present model's NULL field. Keep stored snapshots separate from read-accessor output. Reuse codec canonical representations for comparison, preserving interval months, days and elapsed components instead of reusing the SQL-equivalence key used by relation grouping. Cover equivalent JSON/decimal/instant representations, interval component changes, omitted defaults and explicit zero/NULL in the change-tracking consumer tests.

Read accessors are explicit typed getter methods. Hydration preserves stored fields;
DTO mapping chooses whether to call a getter. Stored IDs, relation keys, pagination
keys, credential hashes and lifecycle snapshots never become accessor results.

Input-column declarations bind concrete mutation input and stored types. An explicit
transform or a matching `Mutate<Field>` method runs once for each assigned input
after before-write hooks and before SQL. Omitted fields skip transformation; nullable
NULL assignments retain NULL. Binding a pending input before its mutator runs fails
without formatting its contents. Startup validation rejects incompatible declarations.
Neither normal writes nor hooks need string field dispatch or untyped records.
See [mutators](../docs/guides/model-mutators.md) and [hooks](../docs/guides/model-hooks.md)
for compiling examples, including typed default assignments inside a creation hook.

Typed event descriptors retain payload type through registration and dispatch. Event keys are declared once and carry a schema version for durable serialization. Audit and origin contracts live below auth integration so events/database do not import the auth implementation.

<a id="automatic-field-documentation-for-getters-and-setters"></a>
## Handwritten field documentation

Applications document stored fields, explicit getters and input mutators in ordinary
Go comments. The [getter guide](../docs/guides/model-accessors.md) describes choosing
stored or accessed values when mapping DTOs. Comments must make that choice clear;
a getter is not automatically suitable for every DTO. Write documentation states
that assignments retain inputs until persistence and preserves omission/NULL semantics.

Generation leaves handwritten model files unchanged. Retained DTO and transport
emitters reuse source help for their generated symbols. Editor probes cover native
model comments and declarations. The former automatic managed notices and their
source-edit recovery are retired; old source-edit journals fail explicitly and retain
staging for reconciliation with their creating generator.

## Lifecycle order and transactions

For create: `saving -> creating -> write mutators -> INSERT -> created -> saved`.

For update: `saving -> updating -> write mutators -> UPDATE -> updated -> saved`.

The pre-hooks can inspect and modify typed drafts or return errors. Revalidate final values after hooks/mutators. Post-write hooks run inside the same transaction and can still fail the unit of work. `retrieved` runs after stored-model hydration, outside a write transaction unless the read used one. Retrieval does not invoke custom getters or replace stored fields; getter evaluation is a separate explicit call.

Soft deletion uses `deleting -> soft-delete write -> deleted`; restoration uses `restoring -> restore write -> restored`; force deletion uses `forceDeleting -> deleting -> DELETE -> deleted -> forceDeleted`. Each event distinguishes the operation kind. These special operations do not implicitly emit saving/updating events as well.

After-commit observers run only after the outer transaction commits. Savepoint rollback discards callbacks/outbox entries created within that savepoint. Callback errors cannot roll back committed data and must be reported as post-commit errors, not ordinary write failures.

## Observer registration integration

`orm.WithHooks` supplies the model-local factory. Registered provider observers compose concrete `orm.Hooks[M]` values by stage and construct the typed draft/change set once for an operation. Composing individual complete write pipelines would produce the wrong callback order.

Preserve these boundaries when adding retrieval and soft-delete events:

- Declarations retain the model owner, observer identifier and concrete hook-factory result type at the public boundary. A model's registration helper must reject another model's hooks at compile time. Type erasure used to hold heterogeneous model declarations stays inside the framework.
- Providers contribute observer declarations during registration. Reuse the foundation's registration, service construction, dependency ordering and frozen-state rules; do not introduce a second application service container or request-time service locator. Any foundational support for typed contribution lists belongs to `foundation`, below features, and needs its own consumer/race/cycle/duplicate tests.
- Resolve injected dependencies during application construction. A second private service binds the collected declarations before any provider boots, allowing observer dependencies to include the prepared pool without a constructor cycle. Freeze an immutable observer set before database resources start. The database owner carries that set into sessions, transactions and child savepoints, so nested model writes cannot silently lose registered observers or depend on a process-global registry.
- Keep callback factories per operation. Model-local hooks run first within each stage, followed by registered observers in deterministic declaration order. All `Saving` callbacks precede all `Creating`/`Updating` callbacks; field mutators and SQL run once; all `Created`/`Updated` callbacks precede all `Saved` callbacks. Delete retains its separate `Deleting`/`Deleted` stages. Stop at the first failure inside a transaction; later post-commit failures retain the existing callback collection semantics.
- Preserve the same typed mutation draft across each before stage and the same captured stored changes across each after stage. Effective assignment information is produced by the write pipeline, not recomputed independently by every observer. No additional SQL compiler, metadata declaration or codec-selection path is introduced.
- Query metadata construction and reads must not instantiate write observers. Ordinary unannotated models may still have registered observers; the execution pipeline must resolve that case without bypassing registration. Custom `Transactor` wrappers must preserve the supplied child transaction's observer ownership, not be mistaken for proof that no observers exist. A prepared pool cannot prove its observer snapshot is frozen until it is ready, so use before readiness fails.

Acceptance must compile an independent consumer with contributions from two providers, injected observer dependencies and a model-local hook. Verify complete stage ordering, duplicate identifiers, incompatible models/factories, registration after freeze, missing/cyclic constructor dependencies, separate applications without shared observer state, concurrent writes, nested/savepoint inheritance, wrapper transactors, one factory invocation per operation, bulk skipping, rollback and after-commit behavior. `orm.NewObserver[M]` and `orm.RegisterObserver` provide that typed declaration boundary.

## Bulk writes and durable effects

Normal model mutations run hooks. Explicit set-based bulk APIs skip per-model observers and advertise that behavior. Hook-aware per-row variants execute the ordinary mutation pipeline with bounded batches. Do not silently switch semantics based on affected-row count.

`InsertMany`, `UpsertMany` and `Upsert` use this explicit set-based contract, including a one-input upsert. Hook-aware find/create/update alternatives must use the ordinary lifecycle pipeline and state their concurrency behavior; they must not pretend to provide the same single-statement conflict semantics while discovering an operation through extra reads.

Field mutators still apply once to explicitly supplied bulk/upsert draft inputs and literal conflict assignments, preserving Rust's tested transformation behavior without dispatching per-model observers. Copying the destination's own normalized proposed field must not run its mutator again. Other SQL expressions targeting a field with a Go mutator must fail explicitly before SQL rather than bypass that field behavior. Database defaults do not pass through Go field functions. Fields without mutators retain their full typed conflict-expression support.

Mutation-source behavior accompanies these bulk APIs: typed `INSERT ... SELECT`, joined `UPDATE ... FROM` assignments and `DELETE ... USING` filters. Ordinary single-model writes and upserts do not establish this parity. Reuse the existing SELECT AST and model/destination metadata, preserve assignment value types and source scopes, and keep complete model results separate from affected-row counts. State duplicate-source-match, NULL, required-field/default, cancellation and lifecycle behavior explicitly. Compiler-rejection and PostgreSQL fixtures must cover incompatible source/destination fields, scoped writes and rollback. Applications must not need raw SQL to reproduce the supported reference scenarios.

The native builders are `rows.UpdateFrom`, `rows.DeleteUsing` and `rows.ForceDeleteUsing`. Required typed primary matches, nullable source keys, SQL mappings and fixed drafts preserve source/model ownership. A materialized source and destination-key match count make SQL-mapped ambiguity an error with rollback; fixed updates and removals affect each matched model once. See the [source-write guide](../docs/guides/model-source-writes.md).

`rows.InsertFrom` retains source scope and destination field types. Fixed `Values(draft)` inputs reuse normal setter and timestamp preparation; SQL selectors cannot target Go-mutated columns or managed update timestamps. The shared SELECT/CTE compiler owns source expressions and bindings. `Exec` returns affected counts; `Returning` limits retained complete models, fails and rolls back on excess output, and never truncates the source. This is an explicit set-based operation without per-model observers. The [guide](../docs/guides/model-insert-from-query.md) documents defaults, UUIDs, scopes and outcomes.

Integrate relation reads with automatic soft-delete scopes and relation writes with the ordinary lifecycle pipeline. Add typed attach/detach helpers over the existing source/target/pivot declarations, preserving key ownership and explicit per-model versus set-based behavior. Relation descriptors remain the source of key metadata; helpers must not introduce a second string-column configuration.

Typed through-relation `Attach`, `Detach` and `ForceDetach` use the existing descriptors and ordinary pivot write pipeline. The relation derives both pivot endpoint keys from refreshed models and refuses draft assignments to either key. A stored-link postcondition enforces scopes. Bounded detachment locks its selected set before hooks and rolls the operation back on failure. The [relation-write guide](../docs/guides/model-relation-writes.md) owns consumer semantics.

The ORM exposes typed per-model batch operations through `CreateEach`, `UpdateEach`, `DeleteEach`, `RestoreEach` and `ForceDeleteEach`. Creation shares UUID/input preparation with set-based creation but invokes ordinary writes per input. Existing-row operations require a positive maximum, lock the complete primary-ordered set, close rows and validate bounds/identities before callbacks. They reuse ordinary hooks, mutators, timestamps, changes and transaction ownership; relation detachment shares the selection runtime. The [batch-write guide](../docs/guides/model-batch-writes.md) describes result order, scopes, concurrency and atomic rollback.

`orm.FirstOrCreate` and `orm.UpdateOrCreate` select the first primary-ordered model within one transaction or savepoint and lazily prepare only the chosen branch. Existing updates receive concrete drafts and the actual transaction, with row locks held before callbacks. Creation uses explicit inputs and must satisfy original predicates/visibility after normal persistence. Internal lookup skips retrieval callbacks; physical uniqueness governs concurrent absence without hidden retry. Callback conversion and recursion checks are shared with per-model batch updates. The [lookup-write guide](../docs/guides/model-lookup-writes.md) owns these contracts.

Build the durable outbox schema and enqueue contract here. The jobs milestone supplies its polling/delivery runtime. Outbox rows are committed with business writes; consumers must be idempotent under at-least-once delivery. Ordinary in-memory `AfterCommit` callbacks retain best-effort semantics.

## Audit and implementation slices

1. Typed drafts/change sets, field assignment states, defaults and once-per-write mutators.
2. Deterministic hook registration/order, model events, soft deletion/restoration and recursion diagnostics.
3. Transaction/savepoint integration, typed event bus and after-commit callbacks.
4. Outbox persistence contract and typed serialization registry.
5. Audit entries from the same snapshots, with explicit sensitive-field exclusion and optional human/system origin.

Password mutators distinguish plaintext input from stored hashes; avoid accidental double hashing. Do not serialize credentials into audit records or durable event payloads. Store provenance as attribution, not reusable authorization credentials.

### Managed timestamps and application time

Managed timestamps use the framework's existing write pipeline. The [consumer guide](../docs/guides/model-timestamps.md) documents these contracts:

- Recognize the persisted Go fields `CreatedAt` and `UpdatedAt` as a pair. Each must use non-null `time.Time` or `temporal.DateTime`; column tags keep their existing mapping. Declare the pair with `role=created-at` and `role=updated-at`; a conventionally named pair without those roles is rejected unless the directive sets `timestamps=none` or one of the fields is tagged `role=column` or with a codec. A lone field does not enable the pair implicitly.
- Creation supplies `CreatedAt` only when omitted and always sets `UpdatedAt`. Updates always set `UpdatedAt`, including an otherwise empty draft. Apply these conventions after before-write hooks and before field mutators, then validate final stored values. An explicit creation time remains subject to its ordinary codec and mutator. Automatic time fields require the same input and stored type when a custom mutator exists; Foundry cannot invent a distinct custom input.
- Sample the owning application clock once for an executed write attempt, normalize UTC and truncate that framework-produced instant to PostgreSQL microsecond precision. Manually supplied values retain ordinary strict codec validation. Creation/update timestamps from one attempt use the same sampled instant. Do not sample during query/draft construction, reads, invalid declaration handling or an empty bulk operation.
- Database modules inherit `foundation.Runtime.Clock()` before startup. Standalone pools default to `clock.System`; a database construction option can explicitly override the source. Keep clock dependencies separate from connection bounds and adapter credentials. Sessions, transactions, savepoints and custom transactor wrappers retain the actual owner's source. Real cancellation/acquisition/cleanup deadlines remain independent of application time. No process-global clock or new application service registry is introduced.
- Explicit bulk inserts apply the same conventions without per-model observers and share one clock sample per statement. An upsert's update action copies the destination's already-normalized proposed `UpdatedAt`, including database trigger effects; it does not run that field's Go mutator twice. Preserve policy validation, duplicate/foreign assignment rejection, reusable inputs and `DO NOTHING` semantics. Empty or invalid conflict policies do not become valid merely because an automatic timestamp could be added.
- Effective assignments from these conventions feed the existing change-set capture. Preserve original caller drafts. A veto, failed codec or invalid clock instant rolls back its transaction/savepoint. Database defaults and returned trigger values remain reflected in stored snapshots. Physical deletion does not run timestamp assignments. Soft deletion and restoration reuse this clock/assignment path while retaining their separately specified event order.

### Soft deletion and visibility

The [soft-delete guide](../docs/guides/model-soft-deletes.md) defines the native ORM APIs. Persisted nullable `DeletedAt` declared with `role=soft-delete` enables managed deletion; `softdeletes=none` keeps a conventionally named `DeletedAt` ordinary. `Delete` changes one active model; `Restore` selects one deleted model while retaining explicit predicates; `ForceDelete` physically removes one model within its selected visibility. Special operations retain the separately specified callback stages and share automatic assignment/clock handling with managed timestamps. Captured changes expose an optional typed operation; standalone comparison does not invent an event.

One effective-predicate path applies automatic visibility to model SELECT and mutation compilation. Immutable visibility options preserve explicit predicates. Relation targets and pivots have independent scopes, which follow eager loading, aggregates and existence predicates. Record aliases, projections and advanced query sources retain their model filters; outer joins preserve unmatched rows. The ORM's special write helpers require the model's soft-delete metadata.

## Acceptance

Test exact ordering, changed fields, absent/null/zero, hook veto, rollback, nested savepoints, read accessors, mutator execution count, soft-delete scope, restore conflicts, force delete, bulk semantics, callback failure after commit, durable outbox persistence, and audit redaction. Prove a typed hook can reproduce the starter's default-introducer behavior with no field-name strings. Apply the [common gate](README.md#common-completion-gate).

## Implementation status

[Generated model references and attribution](../docs/guides/model-references.md) supply the stored identity foundation for events and audit. `FoundryReference` preserves the concrete model/key owner; `FoundryIdentity` reuses the primary database codec and never invokes a getter or serializes the complete model. Identity restoration requires the expected model/codec and rejects changes to the stored representation. Immutable `attribution.Origin` captures model or system identity and bounded request metadata; it is not authentication state.

[Typed events](../docs/guides/events.md) provide concrete payload descriptors, ordered typed listeners, immutable registration, bounded synchronous dispatch with optional queued listeners, and provider construction. Callback isolation retains active work until actual exit; shutdown keeps dependencies alive. `AfterCommit` captures payload/origin at registration and uses the outer commit callback context; rollback suppresses dispatch and post-commit failures preserve the existing committed outcome.

[Transactional outbox](../docs/guides/outbox.md) supplies explicit framework migrations, typed durable destinations, payload-owned IDs and producer registration through existing foundation services. Enqueue uses the actual business transaction and the framework-generated internal storage model; reload rechecks destination, topic/version and concrete payload schema without dispatch. Polling, leases, retries and delivery belong to milestone 12.

[Typed audit recording](../docs/guides/audit.md) supplies model policies, stored snapshot capture, typed history fields and observer registration. Normal lifecycle events persist through the actual transaction using the framework-generated audit model. Manual domain actions preserve concrete payloads and subject keys; shared redaction rules protect model fields and nested JSON. Explicit migrations, immutable origin/area scoping, paginated model history and bounded retention are provided. Neither registration nor retention performs implicit schema synchronization. Background retention runs only when the application enables the maintenance schedule (`features.maintenance`), sets a retention period and runs a process with the scheduler kernel.
