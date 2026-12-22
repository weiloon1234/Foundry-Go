# Typed model history and domain auditing

<a id="agent-entry"></a>
## Agent entry

- Register: [Typed audit policy](#recipe-register-audit)

## Overview

Further reading: [Ignore and exclude](#transaction-and-lifecycle-behavior).

Audit is opt-in. Foundry records stored model changes through the actual write transaction, using `orm.Auditing` observers and the same field codecs as persistence. Application code selects model policies and maps history into its own response DTOs.

<a id="recipe-register-audit"></a>
## Register models and storage

Framework imports from `github.com/weiloon1234/Foundry-Go`: `audit`, `audit/record`, `database`, `database/orm`, `foundation`, `value`.

`hooks.Member` is the application's model and `hooks.Members` its generated table. `registerAudit` registers the recorder alongside the application's database provider. `pool` and `history` are the typed service keys of the database pool and the recorder:

<!-- compiled-source: tests/fixtures/goway/migration/guide_examples.go#audit-registration -->
```go
func registerAudit(r *foundation.Registrar, pool foundation.Key[*database.DB], history foundation.Key[*audit.Recorder]) error {
	f := hooks.Members
	policy := orm.AuditPolicyOf(f.Table, orm.AuditField(f.Note, record.Exclude))
	return audit.Register(r, pool, history,
		audit.Config{Area: "accounts", RetentionDays: 90}, orm.Auditing(f.Table, policy))
}
```

The pool and recorder keys retain their concrete service types. `orm.AuditPolicyOf` accepts typed `orm.AuditField` rules and retains its model and declaration owner. The zero `orm.AuditPolicy[M]` uses `record.Automatic` for every field. A policy for another model fails compilation. Duplicate auditing declarations for one model fail application construction through the ordinary observer registry. Recorder construction performs no I/O, owns no second database pool, and shares no global registration state between applications.

Every column that the policy does not `record.Exclude` or `record.Ignore` needs a codec with an SQL representation, also under `record.Redact`; a custom codec declares it with `WithParameterType`. Otherwise `orm.Auditing` fails application construction.

Register `audit.Migrations()` with the application's ordinary migration definitions and run the migration command explicitly. It creates `foundry_audit` in the selected database schema. Migrations and model writes must use the same schema. Missing audit storage fails an enabled model write; Foundry never treats missing storage as permission to discard history.

Configured assembly (`features.audit.enabled`) registers the recorder under `application.AuditKey`, the audit scope and the migrations. It adds no model observers: an application provider adds them with `audit.Register` under its own recorder key, or with each declaration's `Register` method and a writer that resolves `application.AuditKey`.

The second migration, `000002_add_history_keys`, rewrites the table once. It gives every existing row an insertion `sequence` in its previous `(created_at, id)` order, records that existing rows used redaction policy 1, copies each row's attribution request ID into `correlation`, and adds database-generated subject/actor lookup keys with their history indexes. Rows written by an older binary during a rollout still receive a sequence and lookup keys from the database. The lookup keys hash UTF-8 text, so the migration requires a `UTF8` (or `SQL_ASCII`) database encoding and fails otherwise. Run it during a maintenance window for large audit tables.

## Transaction and lifecycle behavior

Normal create, update, physical delete, soft delete, restoration and force deletion record their existing captured changes. No additional subject lookup, getter evaluation, model JSON serialization or second mutation comparison occurs. Field mutators have already run, so audit values describe stored data.

Creation and deletion records contain every field that the policy includes. Updates, soft deletions and restorations contain only fields that the write assigned or changed, plus the subject key; untouched columns never invoke their codec and do not enlarge the row.

Automatic auditing preserves a row for changes to `record.Exclude` fields, even though their values are omitted: the row retains evidence of who wrote the model and when. `record.Ignore` explicitly opts out of that evidence for selected fields, such as frequently updated counters whose changes do not require history. It omits the field just like `Exclude`, but skips an update only when at least one ignored field was assigned or changed and every other assigned or changed field is either ignored or the managed `updated_at`. A timestamp-only update still records. `created_at` is not exempt: backdating it records unless that field itself is explicitly ignored. An assigned but unchanged non-ignored field, including an excluded or redacted field, keeps the row. Creates, physical/soft/force deletes and restores always record, with ignored fields omitted. Other hooks and observers still run on ignored updates. Use `Exclude` or `Redact` when a change needs evidence, including secret rotation; use `Ignore` only when losing the entire update record is intentional.

All hooked or observed models use `FOR NO KEY UPDATE` for update before-images, including soft deletes and restores, and `FOR UPDATE` for physical and force deletes. Batch candidate reads, `UpdateOrCreate` lookups and bound-rejected adjustment reads follow the same SQL-kind rule. Primary-key assignments are rejected. `NO KEY UPDATE` permits concurrent `KEY SHARE` holders while still serializing writers. There is a trade-off: a hooked update of a UNIQUE column can later upgrade its lock and deadlock with a transaction that inserted a child and then updates the same parent; PostgreSQL aborts one transaction with `40P01`. The ORM cannot infer which columns are unique. Acquire explicit `FOR UPDATE` on that row first, in the same transaction, before changing such a column. The model API spells this `orm.RequireLocked(ctx, tx, orm.Lock(query))`; see [row locks and unique columns](model-writes.md#row-locks-and-unique-columns) for the ordering and example.

A large value never fails or rolls back the business write. A value larger than `Config.MaxValueBytes` (zero selects `audit.DefaultMaxValueBytes`, 64 KiB; explicit values are bounded by `audit.ValueBytesFloor` and `audit.ValueBytesCeiling`) is stored as a `record.Oversized` marker. `Snapshot().Digest()` returns its byte size and the SHA-256 of the stored bytes: UTF-8 text, raw binary bytes or the already-redacted canonical JSON. JSON keeps only its size if it exceeds the JSON size limit before or after redaction. When the complete record would still exceed its representation bound, the largest remaining values are digested until it fits. `FieldValue.Get` on a digested value returns a `fault.Missing` error; it never fabricates the value.

Auditing runs in the operation's transaction at `Created`, `Updated`, `Deleted` or `Restored`. `ForceDelete` records once through `Deleted`, using its distinct operation value. A later `Saved`/observer failure rolls back the audit row and model write together. Outer transaction and savepoint rollback retain the existing database semantics. A returned audit ID is not confirmation of outer commit.

Explicit set-based writes skip per-model observers and audit. Use the existing `orm.CreateEach`, `orm.UpdateEach`, `orm.DeleteEach`, `orm.RestoreEach` and `orm.ForceDeleteEach` alternatives when every affected model requires lifecycle history. An explicit domain audit action can record the intent/result of a bulk operation without claiming to contain every model's before/after values.

## Read typed history

`memberHistoryPage` reads the first page of 20 history records of a member and returns any error:

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#audit-page -->
```go
func memberHistoryPage(ctx context.Context, db database.Executor, recorder *audit.Recorder, member hooks.Member) error {
	identity := orm.IdentityOf(hooks.Members.Table, hooks.Members.Key())
	_, err := audit.ModelHistory(ctx, db, recorder, identity.ReferenceOf(member),
		orm.PageRequest{Number: 1, Size: 20})
	return err
}
```

The page retains `audit.ModelRecord[M, K]`, including the concrete model and stored key type. The example uses `hooks.Member` with an `int64` key. `Items` is a native slice; numbered pagination retains the shared page bounds and count/rows consistency rules. Use an appropriate transaction isolation level when both queries must observe one snapshot.

History is newest first by the database-assigned insertion `Sequence`. Rows written in one transaction share its `created_at` timestamp; the sequence keeps a creation and a later update in that same transaction in their actual order.

For long histories, `audit.ModelTimeline` reads one indexed keyset page without a count query:

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#audit-timeline -->
```go
func memberHistory(ctx context.Context, db database.Executor, recorder *audit.Recorder, member hooks.Member) error {
	identity := orm.IdentityOf(hooks.Members.Table, hooks.Members.Key())
	subject := identity.ReferenceOf(member)
	page, err := audit.ModelTimeline(ctx, db, recorder, subject, audit.TimelineRequest{Size: 20})
	if err != nil {
		return err
	}
	if next, more := page.Next.Get(); more {
		_, err = audit.ModelTimeline(ctx, db, recorder, subject,
			audit.TimelineRequest{Size: 20, Before: value.Set(next)})
	}
	return err
}
```

`Size` is 1–1,000. `Next` is a position hint, not a snapshot across concurrent writes.

Each result exposes `ID`, `Changes`, `Sequence`, `Area`, `Origin`, `Correlation`, `Route` and `CreatedAt`. `Changes` is a model-owned audit representation. It is never an incompletely hydrated application model. The historical subject may already have been physically deleted.

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#audit-find -->
```go
func findHistory(ctx context.Context, db database.Executor, recorder *audit.Recorder, id audit.ModelID[hooks.Member]) error {
	identity := orm.IdentityOf(hooks.Members.Table, hooks.Members.Key())
	_, err := audit.FindModel(ctx, db, recorder, identity.ReferenceOf(hooks.Member{}), id)
	return err
}
```

`id` has type `audit.ModelID[hooks.Member]`; another model's ID fails compilation. `model.ParseID[audit.ModelEntry[hooks.Member]](text)` supplies the explicit string/transport boundary. A foreign model or area is absent. A malformed persisted snapshot fails validation. Neither lookup authenticates the caller nor fetches the original model.

`orm.AuditRead` and `orm.AuditReadNullable` read historical fields through current typed columns. Encrypted columns use the same two functions, and their values are redacted. They preserve the historical stored type without hydrating a partial application model.

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#audit-field -->
```go
func historicalName(history record.Model[hooks.Member, int64]) (value.Optional[record.FieldChange[string]], error) {
	return orm.AuditRead(history, hooks.Members.Name)
}
```

The result is optional because a historical record can omit the field. Its `Before` and `After` return typed `record.FieldValue[V]`; `Get` returns an optional stored value and an error. The [audit consumer](../../tests/fixtures/consumer/auditqueries/history.go) demonstrates explicit domain recording with an ORM identity declaration.

The layers preserve different meanings:

- An absent field means policy exclusion, a field absent from that historical schema, or a field that an update, soft deletion or restoration neither assigned nor changed.
- `record.Absent` means no model snapshot existed, as before creation or after physical deletion.
- A disclosed SQL NULL remains a concrete nullable value; it is not a missing model or scalar zero.
- `Assigned` and `Changed` remain separate. An email normalized to its existing value is assigned but unchanged.
- Exact decimals, interval components and temporal instants use their existing database codecs.

## Redaction and presentation

The zero policy applies automatic sensitive-name redaction. Names are split at snake, kebab, dotted and camel-case boundaries and at letter/digit boundaries; digit suffixes and simple plurals are ignored (`apiKeys2` matches `api key`). Secret, token, password, passphrase, credential, authorization, API/private key, OTP, PIN, CVV/CVC, SSN, card number, cookie, session and recovery-code conventions are recognized, including joined names such as `accesstoken`. Short abbreviations such as `pin` and `otp` match only whole words, so `spinner` is not redacted. Nested JSON objects and arrays use the same rule. `record.Redact` hides a particular field's values; `record.Exclude` and `record.Ignore` remove the field entirely, with the different update-record behavior described above. Sensitive stored types and encrypted fields are redacted automatically, even under `Automatic`. Neither explicit hiding nor automatic sensitive-field redaction binds the hidden plaintext. Nested JSON redaction happens before audit bytes are stored.

Every row stores the redaction policy that wrote it (`record.Redaction`; new rows use `record.CurrentRedaction`). Reads require the current redaction policy (2) and model snapshot version 2. Retired policy-1 rows and model version 1 are rejected; reads do not upgrade or mask them into the current format. A history page, timeline or lookup that reaches such a row returns an error. The payload-free `Activity` timelines still list it. Applied migrations remain unchanged. `Entry().Redaction()` and `Document().Redaction()` report the policy.

Convention matching cannot identify a secret with an unrelated name. Declare its typed field policy explicitly. An audit subject still stores its primary identity: policies that attempt to exclude, ignore or redact that same primary field fail rather than imply the identity was hidden. A model whose primary column has a sensitive name cannot be audited.

Redacted fields keep assignment/change metadata and explicit redaction states. `FieldValue.Get` returns a `fault.Missing` error for redacted data. Partially redacted JSON is available as an audit snapshot, but cannot be decoded into a fabricated partial instance of its original Go type. Persisted redaction flags are checked against the representation on reload.

`Changes().Entry().Payload()` and snapshot JSON are deliberate audit export boundaries. Routine formatting hides stored contents. They contain stored audit data, not automatically computed getter values. History readers use the generated column declaration; accessor evaluation remains an explicit DTO-mapping choice.

## Explicit domain events

Declare one reusable descriptor for a concrete audit DTO:

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#audit-action -->
```go
type Approval struct {
	Reason string `json:"reason"`
}

var Approved = audit.Define[Approval]("member.approved", 1)

func approve(ctx context.Context, tx *database.Tx, recorder *audit.Recorder, member hooks.Member) error {
	identity := orm.IdentityOf(hooks.Members.Table, hooks.Members.Key())
	_, err := audit.RecordFor(ctx, tx, recorder, Approved,
		identity.ReferenceOf(member), Approval{Reason: "review completed"})
	return err
}
```

`MaxValueBytes` does not apply to action payloads, and they are never stored as digests: a payload above the JSON limits (1 MiB, 64 levels, 10,000 nodes) makes recording return an error.

Use `Approved.Record(ctx, tx, recorder, payload)` for an event without a model subject. Both paths require the actual `*database.Tx` and preserve its outcome. They do not deliver notifications or publish events. Payloads and subject references retain their concrete types; the serialized identity is confined to the persisted audit metadata boundary.

`Approved.Find(ctx, db, recorder, id)` returns optional `ActionRecord[Approval]`, restricted to the descriptor's name/version and selected area. `id` is `audit.ActionID[Approval]`; `ParseActionID[Approval]` is its transport parser. `Approved.Timeline(ctx, db, recorder, request)` lists that action newest first, and `audit.ActionTimelineFor(ctx, db, recorder, Approved, identity.ReferenceOf(member), request)` lists it for one subject. Both use the keyset `TimelineRequest`. `Document().Decode()` returns a fresh DTO only when complete and unredacted. `Document().Payload()` exposes the sanitized audit representation when a sensitive JSON key was redacted. Explicit domain DTOs should omit fields that must not appear even as markers. Custom JSON callbacks run under the framework's existing fault isolation and must remain pure and deterministic.

## Origin, areas and retention

`audit.ModelRecord`, `audit.ActionRecord` and `audit.Activity` embed
`audit.Metadata`. Its documented methods are `Sequence`, `Area`, `Origin`,
`Correlation`, `Route` and `CreatedAt`; calls such as `row.Sequence()`
work on any of the three types. History readers populate the metadata from validated stored rows.
The zero value describes no stored row and returns zero or absent values.

`attribution.WithContext` supplies immutable human/system and request provenance. Audit does not store authentication credentials or depend on an Actor wrapper. `audit.WithArea(ctx, area)` selects an area for subsequent history reads and writes; the recorder's configured area is the default. Areas are metadata/scoping, not an authorization mechanism. Applications must authorize access to audit history.

Inside a routed HTTP request, the router attaches `attribution.Route` (method and declared route name) to the request context, and audit rows store it; `Route()` returns it. Raw URLs, query strings and path values are never stored because they can carry credentials or personal data. The route is request-local and does not travel with queued work.

Each row also stores a `Correlation`. `audit.WithCorrelation(ctx, id)` groups the rows of one logical operation, such as a bulk change or import batch; `audit.NewCorrelation()` generates a UUIDv7 identifier. Without it, rows use the attribution request ID, so everything one request wrote can be read together.

Heterogeneous timelines return payload-free `audit.Activity` summaries, newest first, through indexed keyset reads:

- `audit.SubjectActivity(ctx, db, recorder, subject, request)` — model changes and domain actions for one subject.
- `audit.ActorActivity(ctx, db, recorder, actorReference, request)` — rows attributed to one model actor.
- `audit.SystemActivity(ctx, db, recorder, systemID, request)` — rows attributed to one system identity.
- `audit.CorrelationActivity(ctx, db, recorder, correlation, request)` — rows written under one correlation.

`Activity` exposes the operation or action name/version, subject identity and the shared metadata. `audit.ModelActivityID(activity, template)` and `audit.ActionActivityID(activity, action)` convert a row into its typed ID when it belongs to that model or action; load details with `FindModel` or `Find`. None of these reads authorizes the caller.

`Recorder.PruneBefore(ctx, tx, cutoff, limit)` removes at most the requested number of old rows from the selected area. `PruneRetention(ctx, tx, now, limit)` derives its cutoff from configured retention days, each 24 hours. Both use the shared typed query compiler, preserve transaction rollback, avoid loading payloads and perform one bounded batch. The maximum batch size is 1,000; concurrent pruning may remove fewer rows than requested.

`Scope.PruneRetention(ctx, now, batch)` and `Scope.PruneBefore(ctx, cutoff, batch)` loop over bounded batches, each in its own transaction in the configured schema, until a batch removes fewer rows than requested. They return the rows removed by batches whose commit was confirmed, also when a later batch fails or the context ends. A batch that committed and then returned an error is counted when that error confirms the commit; a rolled-back batch, an unknown commit outcome, or an error that cannot be inspected completely is not. The count is never higher than the rows removed, and rerunning is safe. `PruneRetention` derives its cutoff once, before the first batch.

`application.AuditCommand()` declares the operator command `audit prune [--before RFC3339] [--area name] [--batch 500] [--format text|json] [--apply]`. Register it in the application's CLI registry. Without `--before` it uses the configured retention and fails when retention is disabled. The command rejects a cutoff later than the current time. Omitting `--area` selects the recorder's default area. The dry run prints `area=<name> matching=N (dry run; rerun with --apply to remove)`. With `--apply`, the command removes matching entries in bounded transactions and prints `area=<name> removed=N`. `Scope.CountBefore` and `Scope.RetentionCutoff` expose the same count and cutoff to application code.

No pruning runs automatically unless a configured application enables the [housekeeping schedule](production-operations.md#housekeeping-schedule), which applies `Scope.PruneRetention` to the configured area when retention is set. Zero `RetentionDays` disables the configured helpers; `DefaultConfig()` uses that setting. Otherwise a maintenance command or scheduler must explicitly invoke retention. These APIs remove audit history deliberately; they do not reset tables or databases.
