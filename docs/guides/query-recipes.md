# Typed query recipes

Find the query shape here, then follow its owning guide for the full contract. The examples reuse the consumer’s office and employee models, generated enum values and [handwritten projection schemas](../../tests/fixtures/consumer/recipequeries/rows.go) and [alias types](../../tests/fixtures/consumer/recipequeries/query_recipes.go), with `ctx context.Context` and `db database.Executor` supplied by the caller.

<a id="agent-entry"></a>
## Agent entry

- [Newest related models on a parent page](#recipe-newest-per-group-models)
- [Newest N rows per group in a report](#recipe-newest-per-group-rows)
- [Exactly one row per group](#recipe-newest-one-per-group)
- [Child counts beside parents](#recipe-count-per-parent)
- [Replace a query in a loop](#recipe-batch-lookup)
- [Counts per enum value, including zero](#recipe-grouped-counts)
- [History belonging to a deleted parent](#recipe-history-of-deleted)
- [Request-time Go filters](#recipe-request-time-filter)

<a id="recipe-newest-per-group-models"></a>
## Newest related models on a parent page

Use [HasMany.Limit in With](model-relations.md#recipe-newest-per-parent) for newest N children per parent, or [LatestOfMany](model-relations.md#one-of-many) for a singular slot. A limit on the parent query bounds the page, not each child collection; choose the timestamp order explicitly when “newest” means time rather than key.

<a id="recipe-newest-per-group-rows"></a>
## Newest N rows per group in a report

Use a ranked derived record when there is no parent list to load. Filter the row number outside the window query, and include a unique tie-breaker so timestamp ties still yield at most N rows; see [window functions](model-windows.md).

<!-- compiled-source: tests/fixtures/consumer/recipequeries/query_recipes.go#recipe-newest-per-group-rows -->
```go
e := office.Employees
source := e.Query()
window := expr.WindowFor(rows.ModelScope(source)).
	PartitionBy(expr.Group(expr.Value(e.OfficeID))).
	OrderBy(expr.Desc(expr.Value(e.HiredAt)), expr.Asc(expr.Value(e.ID)))
ranked := rows.Select(rows.From(source), rankedRows,
	rows.Map(rankedRows.ID, expr.Value(e.ID)),
	rows.Map(rankedRows.OfficeID, expr.Value(e.OfficeID)),
	rows.MapSelected(rankedRows.Number, expr.RowNumber(window)))
derived := rows.AsRecord[rankedAlias](rows.RecordOf(ranked), "ranked")
scope := rows.Scope(derived)
top := rows.SelectRecord(derived, scope).
	Where(expr.LessOrEqual(rows.At(scope, rankedRows.Number), expr.ParamOf(rows.At(scope, rankedRows.Number), n))).
	OrderBy(expr.Asc(rows.At(scope, rankedRows.OfficeID)), expr.Asc(rows.At(scope, rankedRows.Number)))
return rows.ReadRecord(top).All(ctx, db)
```

<a id="recipe-newest-one-per-group"></a>
## Exactly one row per group

Use DISTINCT ON when the report needs one complete row from each nonempty group. Put the group key first in the ordering, followed by descending time and a unique tie-breaker; see [distinct reads](model-distinct.md).

<!-- compiled-source: tests/fixtures/consumer/recipequeries/query_recipes.go#recipe-newest-one-per-group -->
```go
e := office.Employees
query := rows.OrderBy(
	rows.DistinctOn(rows.FromModel(e.Query()), expr.Group(expr.Value(e.OfficeID))),
	expr.Asc(expr.Value(e.OfficeID)), expr.Desc(expr.Value(e.HiredAt)), expr.Asc(expr.Value(e.ID)))
return rows.Read(query).All(ctx, db)
```

<a id="recipe-count-per-parent"></a>
## Child counts beside parents

Use a relation aggregate for complete parent models, or a grouped subquery left join for a projection. Keep empty parents with a zero count, and count parents matching a child condition with EXISTS so several matching children cannot multiply the count; see [relation aggregates](model-aggregates.md), [projections](model-projections.md) and [relationship filters](model-relationship-filters.md).

<!-- compiled-source: tests/fixtures/consumer/recipequeries/query_recipes.go#recipe-count-per-parent -->
```go
func parentCounts(ctx context.Context, db database.Executor) ([]office.Office, int64, error) {
	parents, err := orm.All(ctx, db, office.Offices.Query().With(office.OfficeValues.Headcount))
	if err != nil {
		return nil, 0, err
	}
	matching, err := orm.Count(ctx, db, office.Offices.Query().Where(
		orm.Has(office.OfficeLinks.Colleagues.Where(orm.Gt(office.Employees.Salary, int64(10))))))
	return parents, matching, err
}

func projectedCounts(ctx context.Context, db database.Executor) ([]officeCount, error) {
	e, o := office.Employees, office.Offices
	grouped := rows.GroupBy(rows.Select(rows.From(e.Query()), officeCounts,
		rows.Map(officeCounts.ID, expr.Value(e.OfficeID)),
		rows.MapSelected(officeCounts.Count, expr.AsSelected(expr.Count[office.Employee]()))),
		expr.Group(expr.Value(e.OfficeID)))
	counts := rows.AsRecord[countAlias](rows.RecordOf(grouped), "counts")
	parents := rows.As[officeAlias](o.Query(), "parent")
	joined := rows.LeftJoin(parents, counts,
		rows.OnEqual(expr.At(rows.Scope(parents), o.ID), rows.At(rows.Scope(counts), officeCounts.ID)))
	parentScope := rows.LeftScope(joined, rows.Scope(parents))
	countScope := rows.NullableRightScope(joined, rows.Scope(counts))
	query := rows.Select(joined, officeCounts,
		rows.Map(officeCounts.ID, expr.At(parentScope, o.ID)),
		rows.MapSelected(officeCounts.Count, expr.AsSelected(expr.Coalesce(rows.AtNullable(countScope, officeCounts.Count), expr.Constant[countJoin](codec.Signed[int64](), 0)))))
	return rows.Read(query).All(ctx, db)
}
```

<a id="recipe-batch-lookup"></a>
## Replace a query in a loop

Collect distinct IDs from a bounded page, fetch them with one IN predicate, then index by key and explicitly decide what an absent key means. Keep IDs within `orm.MaxMembershipValues` and the statement within `orm.MaxParameters`, splitting larger work into bounded batches; see [model queries](model-queries.md) and the [repeated-statement test recipe](database-runtime.md#recipe-fail-on-repeated-statements).

<!-- compiled-source: tests/fixtures/consumer/recipequeries/query_recipes.go#recipe-batch-lookup -->
```go
ids := make([]model.ID[office.Office], 0, len(employees))
seen := make(map[model.ID[office.Office]]bool)
for _, employee := range employees {
	if !seen[employee.OfficeID] {
		ids = append(ids, employee.OfficeID)
		seen[employee.OfficeID] = true
	}
}
parents, err := orm.All(ctx, db, office.Offices.Query().Where(orm.In(office.Offices.ID, ids...)))
if err != nil {
	return nil, err
}
byID := make(map[model.ID[office.Office]]office.Office, len(parents))
for _, parent := range parents {
	byID[parent.ID] = parent
}
// The caller checks parent, ok := byID[employee.OfficeID] and decides how to handle absence.
return byID, nil
```

<a id="recipe-grouped-counts"></a>
## Counts per enum value, including zero

Group once for a dashboard instead of issuing one count for every enum value. SQL omits empty groups, so initialize the result from the generated enum values before applying the counts; see [aggregate queries](model-aggregates.md).

<!-- compiled-source: tests/fixtures/consumer/recipequeries/query_recipes.go#recipe-grouped-counts -->
```go
u := models.Users
query := rows.GroupBy(rows.Select(rows.From(u.Query()), statusCounts,
	rows.Map(statusCounts.Status, expr.Value(u.Status)),
	rows.MapSelected(statusCounts.Count, expr.AsSelected(expr.Count[models.User]()))),
	expr.Group(expr.Value(u.Status)))
counts, err := rows.Read(query).All(ctx, db)
if err != nil {
	return nil, err
}
result := make(map[models.Status]int64)
for _, status := range models.StatusValues() {
	result[status] = 0
}
for _, count := range counts {
	result[count.Status] = count.Count
}
return result, nil
```

<a id="recipe-history-of-deleted"></a>
## History belonging to a deleted parent

Use this joined form when historical children must remain readable after their parent is soft-deleted. Queries hide deleted rows by default: an INNER join to a hidden parent drops the child too, a LEFT join keeps the child with empty parent fields, and `WithTrashed()` on the parent source keeps both sides; see [soft-delete composition](model-soft-deletes.md#relations-and-query-composition).

<!-- compiled-source: tests/fixtures/consumer/recipequeries/query_recipes.go#recipe-history-of-deleted -->
```go
e, o := office.Employees, office.Offices
employees := rows.As[employeeAlias](e.Query(), "employee")
parents := rows.As[officeAlias](o.Query().WithTrashed(), "parent")
joined := rows.InnerJoin(employees, parents,
	rows.On(expr.At(rows.Scope(employees), e.OfficeID), expr.At(rows.Scope(parents), o.ID)))
query := rows.SelectRecord(joined, rows.LeftScope(joined, rows.Scope(employees)))
return rows.ReadRecord(query).All(ctx, db)
```

<a id="recipe-request-time-filter"></a>
## Request-time Go filters

Use the [datatable request-filter recipe](datatable.md#recipe-request-filter) to turn a request-time Go rule into a typed query predicate. Apply the rule through the table declaration so filtering participates in the table query rather than filtering a fetched page in memory.
