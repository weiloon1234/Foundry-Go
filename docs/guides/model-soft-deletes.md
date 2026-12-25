# Soft deletion and restoration

Declare `value.Nullable[time.Time]` or `value.Nullable[temporal.DateTime]` with `foundry:"role=soft-delete"`. Generation emits the deletion handle and the `Soft` capability. For an `Article` model with a `DeletedAt` field these are `Articles.DeletedAt` and `Articles.Soft`; see the [soft-delete capability](model-declarations.md#recipe-soft-delete).

The column must be non-primary. Migrations own its nullable SQL column. `softdeletes=none` on the directive leaves an ordinary deletion field under application control and conflicts with `role=soft-delete`. A nullable timestamp declaration alone does not supply the force-delete capability.

## Typed writes and visibility

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`.

`orm.Delete` soft-deletes configured models, returning the stored post-write model. `orm.Restore` clears the deletion time on one deleted key. `orm.RestoreEach` restores a bounded set and requires the soft token. Ordinary models retain physical deletion.

<!-- compiled-source: tests/fixtures/goway/migration/examples_test.go#force-delete -->
```go
func forceDelete(ctx context.Context, tx *database.Tx, id int64) error {
	_, err := orm.ForceDelete(ctx, tx, Users.Query().WithTrashed(), Users.Soft, Users.Key(), id)
	return err
}
```

Package `orm.ForceDelete` accepts a query, soft token, typed key handle and stored key. It physically removes the model and returns its pre-write snapshot. No match returns `database.NotFound`. Zero and foreign-declaration tokens fail before SQL.

Default queries select active rows. `WithTrashed()` includes both active and deleted rows, `OnlyTrashed()` selects deleted rows and `WithoutTrashed()` restores default visibility. These immutable choices preserve explicit predicates and global scopes.

No foreign key refuses a soft delete. To delete a model only when nothing refers to it, [lock it, then check related rows](row-locking.md#recipe-lock-then-check).

Ordinary delete always selects active rows. Restore selects deleted rows. Force deletion preserves the current query visibility: include trashed rows explicitly when removing already deleted models. Visibility applies to reads, counts, aggregates, relations, source queries and writes. Insert rejects non-default destination visibility.

## Relations and query composition

Targets and pivots each retain their own visibility. A parent's `WithTrashed` does not expose deleted children. Relation descriptors support target `WithTrashed`, `OnlyTrashed` and `WithoutTrashed`; through descriptors separately support the pivot variants ending in `Pivot`.

Joins, subqueries and CTEs keep visibility inside each model source. An INNER join to a hidden row drops the other side’s row too. A LEFT join to a hidden row retains the unmatched outer row with empty joined fields. See [history belonging to a deleted parent](query-recipes.md#recipe-history-of-deleted) for the joined form using `WithTrashed()` on the parent source. Soft deletion does not cascade, release a unique key or change foreign-key semantics. Migrations must declare any partial unique index needed by the domain.

## Lifecycle, time and failures

| Operation | Callback order around SQL |
| --- | --- |
| Soft delete | `Deleting`, conventions, preparation, `UPDATE`, `Deleted` |
| Restore | `Restoring`, conventions, preparation, `UPDATE`, `Restored` |
| Force delete | `ForceDeleting`, `Deleting`, `DELETE`, `Deleted`, `ForceDeleted` |

Local hooks precede observers within each stage. These operations do not also emit saving/updating stages. Before callbacks receive the locked stored model; after callbacks receive `orm.Changes[M]` with the operation kind. Soft deletion/restoration retain both snapshots; physical deletion has no after-model.

Soft deletion and managed update time share one clock sample. Restoration clears deletion time and updates managed update time. Without managed update time, restoration needs no sample. Force deletion updates neither timestamp.

Ordinary assignments to the deletion field remain create/update operations. They do not dispatch deletion or restoration callbacks. Hook errors, cancellation, invalid values and SQL failures roll back the operation or savepoint. A unique-conflict restore leaves the model deleted. After-commit callbacks follow the [normal transaction contract](model-hooks.md#transactions-and-ownership).

[Per-model batches](model-batch-writes.md) preserve lifecycle and audit. Set-based operations skip those callbacks, and upsert visibility does not silently become a restoration action.
