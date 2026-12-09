# Model pruning

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`, `database/prune`.

`database/prune` removes obsolete models in bounded batches. Register typed selections and run the registry explicitly; nothing prunes during application boot.

<!-- compiled-source: tests/fixtures/goway/migration/lifecycle_test.go#pruning -->
```go
func pruneMembers(ctx context.Context, db database.Transactor, cutoff time.Time) (prune.Result, error) {
	f := hooks.Members
	registry, err := prune.New(prune.ORMSoftModel("app.old_members",
		f.Query().OnlyTrashed().Where(orm.Lt(f.UpdatedAt, cutoff)), f.Soft, prune.Lifecycle))
	if err != nil {
		return prune.Result{}, err
	}
	return registry.Run(ctx, db, prune.DefaultOptions())
}
```

`prune.ORMModel` registers an ordinary model. `prune.ORMSoftModel` additionally takes its `SoftDeletable[M]` token for physical pruning. The selection retains predicates, scopes and visibility. Remove global scopes explicitly only when the maintenance task is authorized to cross them. Select `OnlyTrashed` to remove already deleted models.

`prune.Lifecycle` invokes each model's ordinary deletion or force-deletion lifecycle. `prune.Mass` selects one SQL deletion per batch and acknowledges that hooks, observers and audit are skipped. Each batch locks candidates in primary-key order and owns a transaction. Direct `orm.PruneBatch` and `orm.ForcePruneBatch` expose the same bounded operation.

The registry repeats until fewer than `BatchSize` models are removed or `MaxBatches` is reached. In the latter case `Count.Remaining` is true. Defaults allow 100 batches of 500 models per declaration. A later failure preserves earlier committed batches; `Result` reports `StoppedAt` and counts only batches that returned without error. The failing batch is not counted even when its error confirms the commit, so with a database pool the total is a lower bound of what was removed; inside a caller's transaction every count is provisional until that transaction commits. Unknown commit outcomes are not counted as confirmed removal or retried automatically.

## Command

Pass the registry in `application.DatabaseCommandResources.Prunables` when
calling `app.RunDatabaseCommand`. For direct command assembly, supply
`command.Resources.Prunables` and the appropriate database.
See the [database command setup](migrations-and-seeding.md#consumer-commands).

```text
prune list [--format text|json]
prune run [--database name] [--format text|json] [--name app.sessions ...] [--batch-size N] [--max-batches N]
```

Without `--name`, the command runs declarations in name order. `--database`
selects the configured connection. `RunDatabaseCommand` runs `prune run` on
that connection with its registered model observers. If the application is
already running, the command borrows its services and leaves shutdown to the
app's owner. If it is only built, the command boots with the CLI kernel selected
and shuts down before returning. `prune list` reads the registry without
booting the application or connecting to the database.

## Scheduled pruning

Configured applications can call `application.PruneModels(services, connection, declare)` and include the returned declaration in `FeatureDeclarations.Pruning` after checking the error. The `declare(now)` callback returns `[]prune.Target` with cutoffs derived from the application clock at the start of each run.

The [housekeeping schedule](production-operations.md#housekeeping-schedule) runs on the scheduler leader. Task `models.<connection>` uses `features.maintenance.models` settings: `batch` supplies `BatchSize`, and `max_batches` supplies `MaxBatches`. Registration does not authorize destructive schema changes or reset any data store.
