# Typed field computations

Declare stored fields once on a `//foundry:model` struct; generation chooses their typed handles.
Use package functions from `database/orm/expr` to construct optional computations;
columns do not need a separate summary-method family for each owner/value pair.

In the table below, `column` is a declared queryable column handle directly,
such as `Users.Email` or `Orders.TotalCents`. Declared kinds and roles enforce
the allowed operations at compile time.

| Purpose | Function |
| --- | --- |
| Row operand / bound parameter | `expr.Value(column)` / `expr.Param(column, value)` |
| Select a row operand | `expr.AsSelected(expr.Row(row))` |
| Count non-NULL / distinct non-NULL | `expr.CountField(column)` / `expr.CountDistinctField(column)` |
| Ordered extrema | `expr.Min(column)` / `expr.Max(column)` |
| Exact summaries | `expr.Sum(column)` / `expr.Avg(column)` |
| Floating summaries | `expr.SumFloat(column)` / `expr.AvgFloat(column)` |
| Interval summaries | `expr.SumInterval(column)` / `expr.AvgInterval(column)` |

See the [compiled selected-aggregate example](conditional-expressions.md#selected-aggregates-and-windows).

`expr.Count[S]()` counts rows. Alias operands use `expr.At(scope, column)`;
handwritten result fields use `rows.At(scope, field)`. Aggregate `*At` constructors
accept an alias scope and a capable column. For a derived rows operand, use the
`*Row` or `*NullableRow` aggregate family, such as `expr.SumNullableRow`.

Capabilities come from the declaration, not only the underlying Go type. A
model's enum column gets no text pattern or ordered comparisons from its handle:
`orm.Gt`, `TextRow` and `OrderedColumn` do not compile for it, and
`TextRowValue(expr.Value(column))` is refused. Not every form checks for an enum:
the text functions accept a string-backed one, and `OrderRow`, `expr.Less` and
`expr.Greater`, or their nullable forms for a nullable column, accept one and
compare its stored value. A `rows.EnumOf` or `rows.NullableEnumOf` field over a
string-backed enum has text capability; each value or pattern compared with it
must be one of the cases. A derived
field must retain the required capability and codec; invalid or foreign metadata
fails before execution. The same checks apply to typed row helpers such as
`TextRow`, `OrderedColumn` and `CompareColumn`.

See [result types and empty input](model-aggregates.md#loading-and-result-types),
[conditional expressions](conditional-expressions.md) and
[scalar calculations](scalar-calculations.md).

## Read expression types in diagnostics

Editor hover and compiler errors can show `expr.predicate[*models.Order]` or
`expr.selected[*models.Order, int64]`. The pointer is an internal scope type
argument. Application declarations use the public aliases
`expr.Predicate[models.Order]` and `expr.Selected[models.Order, int64]` instead.
These aliases preserve the source scope and expression phase; the selected type
also preserves its value type. Distinct aliases, joins and correlations retain
distinct scopes. Do not add a pointer to the model argument to match the internal
name in a diagnostic.
