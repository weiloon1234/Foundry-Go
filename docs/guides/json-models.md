# Typed JSON models and queries

Store an ordinary payload as `value.JSON[Payload]` on the annotated model.
Generation infers JSON and nullable JSON handles from the field type. A handwritten `expr.JSONFieldOf`
binds a payload field pointer to its JSON tag; paths need no generated accessors.

## Model and value declarations

`value.NewJSON(payload)` snapshots a Go value. `value.ParseJSON[Payload](text)`
validates input. Both return errors. `Decode()` returns an independent payload;
mutating it does not change the snapshot. The zero `value.JSON[T]{}` is invalid.
Canonical documents sort object keys and normalize exact numeric spelling; arrays
retain order and duplicates. Decimal payload fields keep their string encoding.

The [document declarations](../../tests/fixtures/consumer/jsonqueries/tables.go)
bind payloads, SQL-nullable documents and typed JSON keys. Use column assignments
to update a snapshot; omission preserves the existing value, while
`orm.SetNull(column)` writes SQL NULL to a nullable column. Migrations must supply the physical JSONB type.

## Typed properties, arrays and maps

`Preferences` is your JSON payload struct with a `Profile value.Optional[Profile]` field tagged `json:"profile,omitzero"`; its nested `Profile` has `Name string` tagged `json:"name"` and `Age int64` tagged `json:"age,string"`.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database/codec`, `database/orm/expr`, `database/orm`, `database/orm/rows`, `value`.

Declare reusable field bindings beside the columns:

<!-- compiled-source: tests/fixtures/consumer/jsonqueries/tables.go#json-models -->
```go
var ProfileField = expr.JSONFieldOf(func(p *Preferences) *value.Optional[Profile] { return &p.Profile })

var NameField = expr.JSONFieldOf(func(p *Profile) *string { return &p.Name })

var AgeField = expr.JSONFieldOf(func(p *Profile) *int64 { return &p.Age })
```

`JSONFieldOf` validates the selected field and its JSON schema; call its `Validate`
at startup to report a bad binding there. `JSONProperty(parent, field)` follows
that binding, preserving the parent payload type. A foreign field cannot be used
on another payload. Optional, nullable, pointer and nested document layers use
`JSONOptional`, `JSONNullable`, `JSONPointer` and `JSONDocument` explicitly.

`Document` is the application's model whose `Settings` column holds `Preferences`, and `Documents` is its generated table; `expr`, `codec` and `rows` are framework packages. `ProfileAgeQuery` selects the profile age of the documents whose age is 42:

<!-- compiled-source: tests/fixtures/consumer/jsonqueries/tables.go#json-models-2 -->
```go
func ProfileAgeQuery() rows.Scalar[Document, value.Nullable[int64]] {
	profile := expr.JSONOptional(expr.JSONProperty(expr.JSONRoot(expr.Value(Documents.Settings)), ProfileField))
	age := expr.OrderNullableRow(expr.JSONScalar(expr.JSONProperty(profile, AgeField), codec.Signed[int64]()))
	return rows.SelectScalar(rows.From(expr.Where(Documents.Query(), expr.NullableEq(age, 42))), expr.AsSelected(age))
}
```

`JSONRoot` starts a required
document path; `JSONNullableRoot` preserves a SQL-null ancestor. `JSONMapKey`
takes the map's exact key type; `JSONIndex` takes an `int32` slice index, including
negative indices from the end. Fixed arrays use `JSONFixedArrayOf` with
`JSONArrayElement`. Out-of-range indices and missing ancestors yield SQL NULL.
There is no untyped string-key step for a declared struct property.

`JSONScalar(path, codec)` returns `value.Nullable[P]`. `expr.OrderNullableRow(expr.JSONScalar(...))` and
`JSONTextScalar` retain supported ordered/text capabilities and accept present
comparison values. Exact named types and codecs survive extraction.
`JSONTextScalar` accepts a string enum; with its generated codec, a LIKE pattern
or substring must be one of its cases. Unsupported or opaque
custom shapes fail validation. Byte slices follow base64 JSON encoding, not
array indexing. Declared `,string` properties are unquoted before inspection.

## SQL NULL, JSON null and absent properties

| Operation | Meaning |
| --- | --- |
| `path.JSON()` | Nullable typed child snapshot; present JSON null requires a payload that can represent it |
| `expr.JSONTypeNullable(path.JSON())` | Nullable `database.JSONKind`; present `database.JSONNull` is distinct from SQL NULL |
| `expr.IsNotNull(path.JSON())` | Includes present JSON null |
| `expr.IsNull(path.JSON())` | Missing path or SQL-null ancestor |
| `expr.NullableEq(expr.JSONTypeNullable(path.JSON()), database.JSONNull)` | Present JSON null only |
| `expr.JSONLengthNullable(path.JSON())` | Array element count; NULL for missing, SQL NULL, JSON null or non-array |
| Scalar extraction | Missing, SQL NULL and JSON null all become SQL NULL |

Inspect the original nullable column to distinguish a SQL-null ancestor from a
missing descendant. `value.Optional[T]` with `json:",omitzero"` represents an
absent property. A nullable payload or pointer can represent JSON null; required
scalars cannot. JSON transport may encode distinct database states as `null`, so
use an explicit DTO representation if clients need that distinction.

## Whole documents and containment

Columns accept exact-payload `Eq`, `Ne`, `In`, `orm.ContainsDocument` and `orm.ContainedByDocument` values.
`expr.JSONType(expr.Value(column))` yields `database.JSONKind`, and `expr.JSONLength`
measures a whole array document. Kind constants in `database` are `database.JSONObject`, `database.JSONArray`,
`database.JSONString`, `database.JSONNumber`, `database.JSONBoolean` and `database.JSONNull`. Nullable and selected
function families preserve phase and one nullable layer. `database.JSONKind` has one
shared identity, including in retained report DTOs.

`JSONContains`/`JSONContainedBy` compare typed document operands. Capture a child
fragment with `value.NewJSON`, handle its error, and use
`expr.NullableEq(expr.JSONContainsNullable(path.JSON(), expr.ParamOf(path.JSON(), value.Of(fragment))), true)`. SQL containment ignores array
order/duplicates, while whole-document equality preserves them. Optional payload
fields support partial containment documents. No raw SQL is needed.

## Composition and validation

Paths preserve aliases, CTEs, correlations and nullable join scopes. Use `rows.At`
for a JSON field of a derived rows schema, then start a path. Selected expressions
cannot become row paths. Extraction does not validate unselected siblings;
complete document decoding does. Invalid stored casts or payloads fail execution,
and collected reads publish no partial slice.

JSON codecs reject unknown/duplicate keys, missing required properties, invalid
Unicode, incompatible types and non-nullable nulls. Map keys must round-trip
canonically (`"01"` is not an integer key encoding). The `value.JSONMaxBytes`,
`JSONMaxDepth`, `JSONMaxNodes` and `JSONMaxNumberDigits` constants bound parsing
and canonicalization. Custom serializers own their internal work, shape and
concurrency behavior; they must preserve inputs and return independently owned
decoded values. Wire limits do not bound allocations inside those callbacks.

## Indexing JSON paths

Declared property names compile as escaped SQL literals for expression-index
matching. Map keys, indices and compared values remain parameters. The final
scalar property uses `->>` and its scalar cast; index that same expression.
Containment uses `@>` and can use an appropriate JSONB GIN index. Inspect actual
SQL and [plans](query-plans.md) before choosing an index.

### Startup validation

`JSONFieldOf` resolves the selector when declared, retaining any validation error.
Call each binding's `Validate()` before executor access; `orm.Check` only checks
table declarations, not unattached JSON fields. Go checks the payload and result
types, while startup validation checks pointer ownership, JSON tags and custom
encoding constraints. `validateJSONDeclarations` validates the three bindings declared above:

<!-- compiled-source: tests/fixtures/consumer/jsonqueries/tables.go#validate-json-fields -->
```go
func validateJSONDeclarations() error {
	if err := ProfileField.Validate(); err != nil {
		return err
	}
	if err := NameField.Validate(); err != nil {
		return err
	}
	return AgeField.Validate()
}
```
