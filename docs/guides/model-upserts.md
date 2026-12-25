# Typed conflicts and batch inserts

`orm.Upsert` and `orm.UpsertMany` combine insertion with an explicit conflict policy. `orm.InsertMany` inserts a batch without a conflict action. All use typed assignments, codecs, complete returned models and ordinary transaction outcomes.

## Select conflict behavior

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`, `database/orm/expr`, `database/orm/rows`, `decimal`, `value`. `models` is the application's own package of declared models.

`upsertUser` inserts a user, or on an email conflict takes the incoming age:

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#upsert-user -->
```go
func upsertUser(ctx context.Context, tx *database.Tx) (value.Optional[models.User], error) {
	f := models.Users
	policy := orm.OnConflict(orm.ConflictKey(f.Email)).DoUpdate(orm.ConflictIncoming(f.Age))
	return orm.Upsert(ctx, tx, f.Query(), policy,
		orm.Set(f.Email, "ada@example.test"), orm.Set(f.Age, 30),
		orm.Set(f.Status, models.StatusActive), orm.Set(f.Level, models.LevelBasic))
}
```

The migration must provide a matching unique index. `orm.ConflictKey` retains model ownership, including composite targets with different value types. `DoUpdate` takes `ConflictIncoming` to copy the proposed stored column, `ConflictSet` for a fresh typed input or `ConflictNull` for NULL. Primary-key updates are rejected.

`orm.OnConflict[Model]().DoNothing()` skips any eligible unique conflict. A field target's `DoNothing` skips only that target. `orm.OnConflictConstraint[Model](name)` is an identifier-validated named-constraint boundary; PostgreSQL checks its existence. Empty targets cannot request an update.

A single upsert returns `value.Optional[M]`. Absence means `DO NOTHING` or a false update condition skipped the result. It never invents the existing row or identifies insertion versus update. Explicit query predicates are invalid on an insert destination; put update conditions on the policy's `Where` or `rows.ConflictWhereRows`.

The conflict update condition includes registered destination scopes and soft-delete visibility. By default, only active rows are eligible for update. On a soft-deletable model, `WithTrashed()` allows updates to both active and trashed conflict rows, while `OnlyTrashed()` allows updates only to trashed conflict rows. Both modes preserve registered scopes and apply to the conflict update. When an unconditional conflict update has effective visibility predicates, fewer returned rows than inputs causes `fault.Conflict` and rolls back the write. This rule applies to registered scopes and implicit soft-delete filters. Any row PostgreSQL declines to update counts as skipped, including a row suppressed by a trigger. An update with a user-supplied condition retains its ordinary skipped-result meaning. Applications still authorize supplied insert values.

## Update every assigned column

`DoUpdateAssigned` updates a conflicting row with every column that the rows assign. Use it when the insert and the update write the same values: a column added to the rows is then updated too, and cannot be forgotten in a second list. Use `DoUpdate` with a list to update only a part of the columns or to calculate a value.

<!-- compiled-source: tests/fixtures/consumer/upsertqueries/assigned.go#upsert-assigned -->
```go
func SaveAmounts(ctx context.Context, db database.Transactor, amounts map[string]decimal.Decimal) ([]models.WriteRecord, error) {
	f := models.WriteRecords
	rows := make([][]orm.Assignment[models.WriteRecord], 0, len(amounts))
	for _, name := range slices.Sorted(maps.Keys(amounts)) {
		rows = append(rows, []orm.Assignment[models.WriteRecord]{
			orm.Set(f.Name, name), orm.Set(f.Amount, amounts[name]), orm.Set(f.Enabled, true)})
	}
	policy := orm.OnConflict(orm.ConflictKey(f.Name)).DoUpdateAssigned()
	return orm.UpsertMany(ctx, db, f.Query(), policy, rows)
}
```

The `ConflictKey` columns, the primary key and the creation time of the stored row stay as they are, and a managed update time is set as with `DoUpdate`. A constraint name or an expression target names no column, so the columns behind it are updated too. With an expression target the stored value can change: with a unique index on `lower(email)`, saving `ADA@example.test` replaces a stored `ada@example.test`. List the columns with `DoUpdate` to keep the stored spelling.

Every row of a batch must assign the same columns; otherwise the call is refused before any SQL, because one statement would write the default of a missing column over the stored value. The example sorts its rows because [the order of a batch](#atomic-batches-and-outcomes) matters.

## Calculating conflict updates

`excluded` builds a conflict update that adds the proposed age to the stored age:

<!-- compiled-source: tests/fixtures/goway/migration/sql_test.go#conflict-stored-plus-proposed -->
```go
func excluded() orm.Conflict[models.User] {
	r := rows.ConflictRowsOf(models.Users.Query())
	stored := expr.At(r.Stored(), models.Users.Age)
	proposed := expr.At(r.Proposed(), models.Users.Age)
	return orm.OnConflict(orm.ConflictKey(models.Users.Email)).DoUpdate(
		rows.SetConflictValue(models.Users.Age, expr.Add(stored, proposed)))
}
```

`rows.ConflictRowsOf` supplies stored and proposed scopes. `expr.At` binds columns to those scopes; `rows.SetConflictValue` requires the destination's exact stored type. The proposed row includes database defaults and `BEFORE INSERT` trigger changes. All calculations see the same records, independent of assignment order.

An explicitly selected incoming column copies its proposed default or NULL even when omitted from inputs. Managed update time copies its proposed value automatically. Creation time changes on conflict only when selected. Input columns accept literal transformations and own-field incoming values, but reject arbitrary SQL calculations that would bypass their Go mutator. Encrypted conflict-update targets are rejected.

`rows.ConflictWhereRows` can compare stored and proposed values. `ConflictScalarRowQuery` and `ConflictScalarNullableRowQuery` adapt independent scalar queries; missing scalar rows remain NULL. Correlated expressions retain their own typed scopes and shared CTE/alias planner. Multiple scalar rows fail through PostgreSQL's cardinality rules.

## Expression and partial-index targets

`rows.OnConflictKeys` accepts model-owned `expr.Group` keys, including expressions such as lowercase text. `TargetWhere` accepts model predicates; `rows.ConflictTargetWhere` accepts expression predicates. These describe index inference, not a filter on input rows. Update conditions belong to `Where` or `ConflictWhereRows`.

Target constants are fixed schema values rendered as escaped SQL literals after codec validation. Never put request secrets in index declarations: explicit SQL inspection can reveal those constants. Insert values and update conditions remain bound parameters. Named constraints and catch-all targets cannot have partial-index predicates. Aggregates, windows, subqueries, hidden EXISTS, duplicate keys and foreign fields are rejected as targets.

## Atomic batches and outcomes

`InsertMany` and `UpsertMany` accept `[][]orm.Assignment[M]`. One call is bounded by `orm.MaxInsertRows` and the statement-wide `orm.MaxParameters` parameter/cell limit; wide rows can require smaller batches. See the [consumer resource limits](../../database/orm/README.md#consumer-resource-limits). It is atomic; a failed row, malformed return, codec error or duplicate conflict target rolls back the batch. Empty batches still validate declarations and policies without executing SQL or mutators.

Rows are written in the order you pass them. Two processes that upsert the same keys in a different order can deadlock; PostgreSQL then ends one whole batch with `database.Deadlock`. Sort the rows by their conflict key before the call (rows collected from a map have a random order), or run the call through [`database.Retry`](database-runtime.md). This also applies to `DoNothing` when both insert the same new keys.

Batches return only complete inserted/updated rows. Skipped rows are absent, and PostgreSQL return order is not an input mapping. Do not zip results to inputs. Use stable domain keys to associate results.

These insert/upsert operations explicitly skip per-model write hooks, observers, audit and retrieval hooks. They do not require a separate hook acknowledgement. Mutators and managed conventions still run. Choose `CreateEach` for per-model behavior.

No automatic retries occur. An uncertain commit or committed callback failure can retain typed results through `orm.WriteError[R]`; a candidate is not proof of persistence. See [write outcomes](model-writes.md#transaction-ownership-and-failures).
