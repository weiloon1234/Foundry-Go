# Typed model retrieval events

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`.

`orm.RetrievalHooks[M]` dispatches `Retrieved` after complete-model hydration and row closure. It is separate from write hooks and explicit accessors. It does not replace stored fields with presentation values.

<!-- compiled-source: tests/fixtures/goway/migration/examples_test.go#retrieved-hook -->
```go
func retrieval() orm.RetrievalHooks[reads.Member] {
	return orm.RetrievalHooks[reads.Member]{Retrieved: func(context.Context, database.Executor, reads.Member) error { return nil }}
}
```

Attach the package-local retrieval factory through the model directive: add `retrieval=memberRetrieval` to the model directive and define that
package-local function as `func() orm.RetrievalHooks[Member]`. Register provider
observers with `orm.RegisterRetrievalObserver` for the same typed pool key.

The [read fixture](../../tests/fixtures/goway/models/reads/models.go) contains the complete declaration. Provider constructors resolve services once during application construction. Each nonempty complete fetch or closed batch constructs local factories first, then observer factories in registration order. Empty results and hydration/closure failures construct none. Dispatch follows row order, with local callbacks before observers.

## Loading by key and bounded reads

`orm.FindMany(ctx, executor, table, keys)` returns a `map[K]M` of the visible models for the requested primary keys. Visibility is that of `orm.Find`: global scopes and soft deletion apply, and an absent or hidden key is left out of the map. Give each key in the form the database returns it: a key the database only treats as equal, such as another letter case, fails the call, or is left out of the map when the returned form was requested too. Repeated keys are read once, an empty slice runs no statement, and keys are read in batches of `orm.DefaultRelationLimits().BatchSize`, one statement each; read inside a transaction when the batches must agree on one snapshot. A failure returns no map. The caller bounds the number of keys. `orm.FindManyFrom(ctx, executor, query, key, keys)` reads within the filters, visibility and eager loading of a query, for example with deleted models; it refuses a query with `OrderBy`, `Limit` or `Offset`.

`orm.AllWithin(ctx, executor, query, maxRows)` is `orm.All` for a result that must not exceed a ceiling. It reads at most `maxRows+1` rows and, when more match, returns no models and an error matching `orm.ErrRowLimit`, before any eager relation loads. `maxRows` below one is refused. A smaller `Limit` already on the query is kept. `Limit` alone truncates; `AllWithin` refuses. Retrieval callbacks run for the rows read, also when the call is then refused.

## Lifetime and failures

Rows close before callbacks, so callback I/O can reuse the supplied executor. The executor retains wrappers and transaction/session ownership. The context carries request values and cancellation, and expires after callback completion. Propagate it to nested work. Recursive retrieval and write callbacks share the bounded lifecycle depth.

Treat models as read-only snapshots. Slices, maps and pointers retain ordinary Go reference semantics. Errors, panic, `runtime.Goexit` and cancellation stop dispatch and discard the pending result. Safe diagnostics preserve error identity without formatting model values.

A pool read has no implicit write transaction, so earlier callback side effects are not automatically undone. For atomic related work, read inside a transaction and propagate callback failure from its owner. Retrieval callbacks are not durable events.

## Complete models and streaming

Model reads, complete-record selections, pages and relation loads carry retrieval metadata. Set results use the first input's decoder and lifecycle declaration; SQL inputs do not dispatch independently. Through relations dispatch target and pivot roles. `orm.LoadFrom` and `orm.LoadMissingFrom` do not redispatch retrieval for supplied parent models.

`orm.Raw` hydrates complete models and dispatches retrieval, but bypasses all automatic scopes. Callers must supply tenant and visibility predicates themselves. DTO projections, scalars, `rows.Raw`, write candidate hydration and SQL `RETURNING` skip retrieval callbacks.

`orm.Each` and complete-record `rows.EachRead` use bounded closed batches when callbacks may run. Unknown executor wrappers count as potentially observed. Concrete owners with no callbacks can stream directly where no eager load is requested. Each batch constructs its own factories. Pagination lookahead rows can dispatch before being trimmed.

Offset batches do not share a database snapshot: concurrent changes can shift later results. Use the typed keyset traversal APIs when that traversal suits the operation. `All` collects its selected result, so apply a query limit when the collection must be bounded.
