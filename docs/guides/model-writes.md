# Typed model writes

<a id="agent-entry"></a>
## Agent entry

- Write: [Create and update](#recipe-write-models)
- Lock: [Unique columns](#recipe-lock-write)

## Overview

Further reading: [Transaction outcomes](#transaction-ownership-and-failures).

`orm.Table[M, K]` creates, updates and deletes complete models with concrete key and assignment types. `orm.Set`, `orm.SetNull` and `orm.SetNullable` construct `orm.Assignment[M]` values; `orm.SetIfPresent` and `orm.SetNullableIfPresent` append one only for a supplied value. Writes use the shared mutation compiler, codecs and complete `RETURNING` hydration.

<a id="recipe-write-models"></a>
## Create and update

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`.

`hooks.Member` is the application's model in its `hooks` package, with an `int64` key `ID`, a `Name`, a nullable `Note` and a `Body` of bytes; `hooks.Members` is its generated table. `insertMember` creates one member with explicit key and name:

<!-- compiled-source: tests/fixtures/goway/migration/guide_examples.go#insert-member -->
```go
func insertMember(ctx context.Context, tx *database.Tx, id int64) (hooks.Member, error) {
	f := hooks.Members
	return orm.Insert(ctx, tx, f.Table, orm.Set(f.Key(), id), orm.Set(f.Name, "Ada"), orm.Set(f.Body, []byte{}))
}
```

`updateMember` renames a member by key and writes SQL NULL to its note:

<!-- compiled-source: tests/fixtures/goway/migration/guide_examples.go#update-member-write -->
```go
func updateMember(ctx context.Context, tx *database.Tx, id int64) (hooks.Member, error) {
	return orm.Update(ctx, tx, hooks.Members.Table.Query(), hooks.Members.Table.Key(), id, orm.Set(hooks.Members.Name, "Ada"), orm.SetNull(hooks.Members.Note))
}
```

`foundry models check` reports an insert whose source shows that it omits a required field, because it fails each time it runs:

```text
[insert-incomplete] orm.Insert of Employee: omits the required fields Salary and HiredAt, so it fails each time it runs; add orm.Set for each, or declare default=database for a field that the database fills. Foundry guide: model-writes#recipe-write-models
```

It reads `orm.Insert`, `InsertMany`, `InsertEach`, `CreateEach`, `Upsert` and `UpsertMany` outside test files, with lists written at the call or built in local variables of the same function. It compares each row of a batch on its own, also one that is added only in some runs, and says that an insert with this row fails. It does not compare a list that comes from elsewhere, rows that a deferred or stored function inserts while more are added after it, or a model with hooks, observers or a second table declaration, and the lookup writes such as `FirstOrCreate` are not read. It reads the files that `go build` would compile: when an observer stands behind a build tag, set the same `GOFLAGS`, such as `-tags=production`. The success line says how many inserts were compared.

The examples use the [compiled member declaration](../../tests/fixtures/goway/models/hooks/models.go). `orm.Insert` takes the concrete table. `orm.Update` and `orm.Delete` take its query and key handle, retaining the declared key type and any tenant or authorization predicates. No match returns `database.NotFound`, discoverable through `errors.Is`.

Assignments leave the caller's inputs unchanged. Omission emits no assignment: on insert PostgreSQL supplies its default or NULL; on update the stored value stays unchanged. `orm.Set(column, 0)`, `orm.Set(column, false)` and `orm.Set(column, "")` supply values. Nullable family functions such as `orm.SetNull(column)` write SQL NULL. Inside a before-write hook, `orm.WriteUnset` removes an assignment and restores omission.

When the source value is a `value.Nullable`, as in another model or a DTO, write it with `orm.SetNullable(column, v)` instead of branching: a value is assigned like `orm.Set` and null is written like `orm.SetNull`. It compiles only for nullable columns, encrypted ones included. A `value.Optional` is written with `orm.SetNullable(column, value.ToNullable(x))`, which writes null for an omitted value. For a partial update carrying `value.Optional[value.Nullable[T]]`, `sets = orm.SetNullableIfPresent(sets, column, v)` leaves an omitted field unchanged.

A column may be assigned once per write. A repeated or undeclared assignment is refused before SQL, naming the `table.column` and never the value.

Required fields without defaults must be supplied. `foundry:"default=database"` permits omission but neither creates nor verifies the SQL default. Migrations own the schema. An omitted `model.ID[M]` primary receives a UUIDv7 unless it has a database default or a distinct mutation input. Natural keys require a supplied value or a database default. An explicitly supplied key is never replaced.

Before hooks can supply missing fields. Managed conventions follow those hooks. Foundry revalidates the effective assignment shape before mutators or encryption, then validates stored values before SQL. Primary-key patches, duplicate/foreign assignments and final empty updates fail. Database defaults and trigger changes are decoded from the returned row; they do not run through Go mutators.

## Visibility and result contracts

`orm.Update` and `orm.Delete` add primary-key equality without removing existing predicates, global scopes or soft-delete visibility. A deletion returns the pre-deletion model for physical deletion, or the stored post-write model for soft deletion. See [soft deletion](model-soft-deletes.md).

Writes reject read ordering, limits, offsets and eager-load options rather than silently dropping them. Inserts also reject explicit query predicates and non-default visibility. A single-model write must return exactly one complete model. Missing, multiple or malformed rows and row-closure errors fail the operation.

[Source writes](model-source-writes.md), [insert-select](model-insert-from-query.md), [upserts](model-upserts.md) and [batch writes](model-batch-writes.md) have explicit result bounds and lifecycle contracts.

<a id="recipe-lock-write"></a>
## Row locks and unique columns

For all hooked or observed models, the before-image read uses `FOR NO KEY UPDATE` for SQL updates, including soft deletes and restores. Physical and force deletes use `FOR UPDATE`. Batch candidate reads, `UpdateOrCreate` lookups and bound-rejected adjustment reads follow the same rule, including on models without hooks or observers. Primary-key assignments are rejected. `NO KEY UPDATE` serializes writers while allowing a concurrent foreign-key check to hold `KEY SHARE`.

The ORM cannot infer which other columns are unique. When an update changes a UNIQUE column after reading the row with `NO KEY UPDATE`, PostgreSQL may upgrade its row lock during the UPDATE. This applies to hooked or observed updates and to `UpdateEach` and `UpdateOrCreate` on models without hooks or observers. If another transaction inserted a child referencing that parent and then tries to update it, the two can deadlock: PostgreSQL aborts one with SQLSTATE `40P01`. No retry is automatic.

When changing such a column, acquire `FOR UPDATE` first, in the same transaction, before the operation reads candidates or the before-image. The model API uses `orm.Lock` for `FOR UPDATE`. `changeUniqueColumn` locks the member, then updates it in the same transaction:

<!-- compiled-source: tests/fixtures/goway/migration/guide_examples.go#unique-column-lock -->
```go
func changeUniqueColumn(ctx context.Context, db *database.DB, id int64) error {
	return db.Transaction(ctx, func(tx *database.Tx) error {
		selected := hooks.Members.Table.Query().Where(orm.Eq(hooks.Members.Table.Key(), id))
		if _, err := orm.RequireLocked(ctx, tx, orm.Lock(selected)); err != nil {
			return err
		}
		_, err := orm.Update(ctx, tx, selected, hooks.Members.Table.Key(), id, orm.Set(hooks.Members.Name, "guest"))
		return err
	})
}
```

Take the stronger lock before acquiring weaker locks on that parent, including locks from child inserts in the same transaction. It may wait for a concurrent child inserter to finish; it avoids holding `NO KEY UPDATE` while waiting to upgrade. For multi-row operations, lock the affected parents in a consistent order. This addresses the row-lock upgrade cycle, not every possible application deadlock.

## Transaction ownership and failures

Writers implement `database.Transactor`. A normal write owns a transaction, or a savepoint inside the caller's `*database.Tx`. Savepoint success remains contingent on the outer commit. Failure rolls back the write and related transactional hook effects without discarding earlier parent work.

An eligible single insert on a concrete framework pool can use one autocommit `INSERT … RETURNING` when no lifecycle work can run. Complete hydration and clean row closure are required to confirm success. If decoding fails, Foundry closes the stream to collect the final server result. A confirmed server rejection produces `RolledBack`. Otherwise, the decoding failure produces `Unknown` with code `CommitUnknown`. In either case the error retains the decoder failure as a cause. Wrappers retain their transaction ownership. Updates and deletes keep the transaction needed to validate their returned cardinality.

Ordinary failures return no model. If commit confirmation is uncertain, or after-commit work fails, `errors.As` can recover `*orm.WriteError[M]`. Its `Candidate()` retains the hydrated model for reconciliation. Inspect the wrapped `*database.Error` outcome: `Unknown` is not a confirmed rollback; `Committed` means persistence succeeded despite a later failure. Neither a candidate nor an incomplete error inspection proves success. No write is automatically retried.

Framework outcome inspection is bounded to **256 error nodes and 64 wrapping levels**. A custom transaction wrapper can make that inspection incomplete or fail. In that case, a fully hydrated reconciliation candidate may remain available even when its cause has no readable `database.Error` metadata. Callers must never infer rollback, success or permission to retry from the candidate. Reconcile using retained identity and independently established persistence state.

Routine error formatting omits model values and application error text. Use `errors.Is` and `errors.As` for identity and cause inspection. Candidate access is deliberate and can reveal sensitive stored data. When you own the outer transaction, retain reconciliation identity in caller scope and inspect that transaction's final error.

Use the transaction supplied to hooks for durable [outbox](outbox.md) or [audit](audit.md) writes. In-process after-commit callbacks are not crash durable.
