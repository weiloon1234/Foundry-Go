# Typed arithmetic and text calculations

Row calculations preserve their model or alias scope and compose with generated column declarations, [conditional values](conditional-expressions.md), predicates and ordering. Values and patterns are bound through their codecs; callers never supply SQL function or operator names.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database/orm`, `database/orm/expr`.

`Sample` is the application's model with an `int16` `Quantity` and a text `Name` of the string-backed type `Label`, and `Samples` is its generated table. `IncrementedAtLeast` filters on a computed quantity:

<!-- compiled-source: tests/fixtures/consumer/scalarqueries/guide_calculations.go#scalar-calculations -->
```go
func IncrementedAtLeast(minimum int16) orm.Query[Sample] {
	quantity := expr.Value(Samples.Quantity)
	incremented := expr.Add(quantity, expr.Param(Samples.Quantity, 1))
	return expr.Where(Samples.Query(), expr.Gte(incremented, minimum))
}
```

These calculations run in PostgreSQL before hydration. For in-memory slice operations, see [model queries](model-queries.md).

## Numeric values

`Add`, `Subtract`, `Multiply`, `Divide`, `Remainder`, `Negate` and `Abs` preserve the concrete numeric Go type and codec. Binary operations require the same scope and value type on both sides. `Remainder` accepts integers and exact decimals, excluding floats. Named numeric types retain their validation codec.

Arithmetic uses canonical SQL bigint, numeric or double precision operands. Physical smallint and real columns can participate without changing their declared Go result type. SQL overflow and division by zero return database errors; a result outside a narrow integer, unsigned or validated domain fails decoding. A collected read returns no partial slice on failure.

Integer division truncates toward zero. For fractional division of integer inputs, convert explicitly with `DecimalOf` before `Divide`. `DecimalOf` accepts exact integers/decimals and produces `decimal.Decimal`; floating inputs are excluded. `FloatOf` deliberately produces float64 and can lose precision. Decimal division follows PostgreSQL numeric precision, not an arbitrary rational-number contract. See [PostgreSQL arithmetic](https://www.postgresql.org/docs/18/functions-math.html).

`AddNullable` and corresponding nullable operations retain `value.Nullable[V]`. Both operands must be nullable; use `NullableRow(nonNullValue)` to widen one explicitly. SQL NULL propagates through these operations. Ordered nullable expressions take concrete comparison values: `expr.NullableGt(total, amount)` tests a non-null amount, while `expr.IsNull(total)` tests absence. `DecimalNullable` and `FloatNullable` preserve this distinction during conversion.

## Text values

Text functions accept ordinary or named string operands with a text SQL representation, string-backed enums included. A model's enum column itself takes no pattern comparison, but the result of a transformation on it is ordinary text that does. Transformations return plain `string`, since transformed text is not automatically a valid value of the original named domain.

| Row function | Result or behavior |
| --- | --- |
| `Lower`, `Upper` | Database case conversion |
| `Trim`, `TrimLeft`, `TrimRight` | Remove ordinary spaces at the indicated ends |
| `TrimChars`, `TrimLeftChars`, `TrimRightChars` | Remove characters supplied by a typed text operand |
| `Concat` | Concatenate two text operands |
| `ConcatWS` | Join text operands with a bound separator |
| `Replace` | Replace occurrences using typed search and replacement operands |
| `Length`, `OctetLength` | Character count or byte count, as int64 |
| `Substring`, `SubstringFrom` | Extract using bound int32 positions/counts |
| `SubstringAt` | Extract using typed integer expressions for start and count |

Case conversion follows the database's locale/collation. Character counts are not grapheme-cluster counts, and ordinary-space trimming is not Go's Unicode `strings.TrimSpace`. Substring positions follow SQL's one-based convention. See [PostgreSQL string functions](https://www.postgresql.org/docs/18/functions-string.html).

`expr.TextLike(expr.Lower(input), "%admin%")` accepts a SQL LIKE pattern. `expr.TextContains(expr.Lower(input), "_20%")` escapes wildcard characters and searches for that literal substring. Pattern values remain bound. Text comparisons retain the original query scope.

Nullable variants such as `LowerNullable`, `ConcatNullable` and `SubstringNullable` propagate NULL. `ConcatWSNullable` instead skips NULL operands, preserves empty strings and returns non-null text; an all-NULL input produces an empty string. Its separator is a non-null Go string, and its variadic operands share a concrete string type. Widen non-null operands with `NullableRow`, or normalize differently named strings with a text transformation first. The compiler uses a typed variadic array to avoid PostgreSQL's ordinary function-argument count limit; framework expression bounds still apply.

Negative literal substring counts fail query compilation before executor access, including for a zero-row limit. `SubstringAt` accepts integer expressions, so negative counts and values outside SQL integer bounds are database errors. Construction-time validation cannot know arbitrary row values.

## Per-expression collation

`Collate(input, collation)` chooses the PostgreSQL language order for a text expression. It preserves the input's named string type and codec because the value itself does not change. `CollateNullable` also preserves SQL NULL. `CollateValue` and `CollateNullableValue` accept selected expressions, including aggregate and window results.

Collation requires a collatable SQL value, not merely a text parameter representation.
Enum declarations do not grant collation capability, and explicit `Collate` on them
fails query build with `fault.Invalid`. `codec.String` declares collatable text;
when using it for a native PostgreSQL enum or another non-collatable SQL type,
declare `orm.Codec(codec.String[YourString]().WithoutCollation())` on the column.
Custom codecs with `WithParameterType(codec.TypeText)` are collatable by default;
use `WithoutCollation()` when their SQL type does not support collation.
Nullable, validated and adapted codecs retain the original capability.
When SQL resolves a result type from multiple inputs, any non-collatable input makes the composed result non-collatable.
Parameters and constants explicitly cast to SQL `text` remain collatable while retaining their codec's binding and decoding.

`SamplesByName` orders the samples by their name under the Unicode collation:

<!-- compiled-source: tests/fixtures/consumer/scalarqueries/guide_calculations.go#collated-ordering -->
```go
func SamplesByName() orm.Query[Sample] {
	name := expr.Collate(expr.Value(Samples.Name), expr.CollationUnicode)
	return expr.OrderBy(Samples.Query(), expr.Asc(name))
}
```

`CollationC` (`"C"`) uses byte order and is always present. `CollationUnicode` (`"und-x-icu"`) uses language-neutral Unicode ordering on ICU-enabled PostgreSQL. `ICUCollation("en-US")` names the predefined `"en-US-x-icu"` collation imported at initdb. Applications can use `expr.Collation("custom_name")` for collations created by their SQL migrations. No cluster locale change or schema builder is needed.

Collated expressions compose with `Asc`/`Desc`, `AscValue`/`DescValue`, `OrderValue`, text filters, and `datatable.SortBy(expr.AsSelected(name))`. They render as `(<expression> COLLATE "<name>")`. Names are double-quoted identifiers resolved through `search_path`; embedded quotes are escaped, and a dot is part of the name rather than a schema separator. Comparison and pattern behavior follows the chosen PostgreSQL collation; collation does not itself make equality case-insensitive.

Names must be non-empty valid UTF-8, at most 63 bytes, with no NUL or control characters. ICU tags allow only ASCII letters, digits and hyphens; an empty or invalid tag produces an invalid collation. Invalid collations fail query build with `fault.Invalid`, before database access. Per-expression collation names have no existence check at startup: a valid name unavailable on the server returns an ordinary database error at execution. The [datatable manager's configured default](datatable.md#requests-filtering-and-deterministic-pages) is checked during module boot. Column-level `COLLATE` and `CREATE COLLATION` remain ordinary SQL migration statements.

## Selected values and comparisons

The `...Value` counterparts compose selected expressions, including ordinary aggregates and window outputs. For example, `expr.MultiplyValue(expr.AsSelected(count), expr.AsSelected(expr.ParamOf(count, 2)))` calculates a scaled count. Nullable counterparts retain nullable results. These APIs do not convert selected expressions into row predicates.

`CompareValue(expr)` exposes equality/membership and NULL checks for HAVING. `OrderValue(expr)` adds ordered comparisons; `OrderNullableValue(expr)` accepts concrete non-null comparison values. `TextValue` and `TextNullableValue` add LIKE and literal substring comparisons. SQL grouping restrictions still apply, and wrapping a window expression does not make it legal in HAVING or inside another window.

Row calculations use `expr.AsSelected(row)` for declared projections, `expr.Group(row)` for computed grouping and `expr.Asc(row)`/`expr.Desc(row)` for ordering. Their AST participates in dependency discovery, explicit correlations, [computed keys](computed-query-keys.md) and named-window discovery. To aggregate a computed projection field, declare its rows schema and use `rows.At` with an `expr.SumRow` or corresponding aggregate constructor, as shown by the [consumer composition tests](../../tests/fixtures/consumer/scalarqueries/composition_postgres_test.go).

## Computed model ordering

`expr.OrderBy(modelQuery, orders...)` accepts computed row orders. Relation computation uses the validated `expr.RelationOrder` adapter. Numbered/simple model pages and offset chunks append the actual primary key when required for a unique tie-breaker. Computed orders also work in transaction-scoped model reads and direct or many-to-many relation scopes, including pivot ordering.

Model cursor and primary-key chunk APIs do not infer cursor codecs or identities from arbitrary calculations. Computed model cursor orders fail before execution. For computed result cursors, select a declared projection and use [result cursor pagination](result-cursor-pagination.md) with explicit output fields and uniqueness. Sorting an already loaded slice remains a separate in-memory operation.

These operations extend the shared expression AST. [Value comparisons and joins](value-comparisons-and-joins.md) compare computed operands in row/selected conditions and join clauses, including scalar subqueries with explicit phase boundaries. [Temporal calculations](temporal-calculations.md), [JSON expressions](json-models.md) and [conflict-row calculations](model-upserts.md#calculating-conflict-updates) preserve the same owner, value and phase boundaries.
