# Typed JSON models and queries

<a id="agent-entry"></a>
## Agent entry

- Change a payload type that has stored rows: [Change the shape of a stored document](#recipe-change-stored-json)

## Overview

Store an ordinary payload as `value.JSON[Payload]` on the annotated model.
Generation infers JSON and nullable JSON handles from the field type. A handwritten `expr.JSONFieldOf`
binds a payload field pointer to its JSON tag; paths need no generated accessors.

## Model and value declarations

`value.NewJSON(payload)` snapshots a Go value. `value.ParseJSON[Payload](text)`
validates input. Both return errors. `Decode()` returns an independent payload;
mutating it does not change the snapshot. The zero `value.JSON[T]{}` is invalid.
A credential type such as `secret.String` encodes as `[REDACTED]` in JSON, so
`value.NewJSON` and `cache.JSON` keep that text and not the credential; store a
credential in an [encrypted field](encryption.md#encrypted-model-fields). A job payload
type cannot contain one, and an event payload type cannot contain one in a field that
JSON writes.
Canonical documents sort object keys and normalize exact numeric spelling; arrays
retain order and duplicates. Decimal payload fields keep their string encoding.

A document whose shape does not fit the payload type fails with the declared member and
the reason, such as `$.profile.name: expected a string`. `[]` stands for an array element
and `{}` for a map value. The error has no member when a Go type itself refuses its
value: a number that the type cannot hold, or a value that its own decoder does not
accept, such as a date or a generated enum. A failed model read also names the column.
The error never contains a key or a value of the document.

A changed payload type meets the rows that older releases stored, and an older release
can meet the new rows. Follow [Change the shape of a stored document](#recipe-change-stored-json)
before you add, remove or rename a member or an enum value.

The [document declarations](../../tests/fixtures/consumer/jsonqueries/tables.go)
bind payloads, SQL-nullable documents and typed JSON keys. Use column assignments
to update a snapshot; omission preserves the existing value, while
`orm.SetNull(column)` writes SQL NULL to a nullable column. Migrations must supply the physical JSONB type.

<a id="recipe-change-stored-json"></a>
## Change the shape of a stored document

A stored document is read strictly: a property that the payload type does not declare
is an error, and so is a missing property, unless its field is a `value.Optional` or has
`omitzero` or `omitempty`. A changed type therefore meets the rows of the release before
it, and the release before it can meet the rows of the changed type, after a rollback or
while both run. Neither a compiler nor an empty test database shows this, so keep a
document of the release before in a test.

`Clip` is a payload type with stored rows:

<!-- compiled-source: tests/fixtures/consumer/jsonchanges/clips.go#stored-clip -->
```go
type Clip struct {
	Version string `json:"version"`
	Frames  int    `json:"frames"`
}
```

**Add a property** as a `value.Optional` with `omitzero`. The rows that exist do not
have it. An ordinary field, a pointer or a `value.Nullable` without `omitzero` or
`omitempty` makes each of them unreadable. An `Optional` without `omitzero` reads them,
but a document that leaves it unset cannot be stored. Here is the same type with the
property `identity`:

<!-- compiled-source: tests/fixtures/consumer/jsonchanges/clips.go#changed-clip -->
```go
type ClipWithIdentity struct {
	Version  string                 `json:"version"`
	Frames   int                    `json:"frames"`
	Identity value.Optional[string] `json:"identity,omitzero"`
}
```

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database/migrate`, `value`.

Release it in two steps. The first release declares the property and does not set it.
The next one sets it. After a row holds the property, a release that does not declare
it refuses that row, so with a single step a rollback cannot read the new rows.

**Remove a property** in three releases. The release before the first one requires an
ordinary field, such as `frames`, in every document:

1. Declare the field as an `Optional` with `omitzero`, and still set it in every document.
2. Write every document without it. One that is read, changed and stored again needs
   `clip.Frames = value.Optional[int]{}`.
3. Drop the declaration and bring a data migration that removes the property from the rows.

A property that is already an `Optional` starts at step 2. The deployment of step 3 runs
the migration before the new code reads a row. The release of step 2 reads a document
with and without the property, so on a standard instance you can still roll back to it. A
feature instance [refuses a rollback](deployment-releases.md#release-lifecycle-and-configuration)
over an applied migration; correct such a release with a new one.

<!-- compiled-source: tests/fixtures/consumer/jsonchanges/clips.go#remove-clip-property -->
```go
// RemoveClipFrames belongs to the release that drops the declaration. The
// release before it already writes every document without the property.
func RemoveClipFrames() migrate.Definition {
	return migrate.Definition{
		Key:     migrate.Key{Origin: "consumer.jsonchanges", ID: "202612250001_remove_clip_frames"},
		Version: "v0.1.0",
		SQL: []string{
			`UPDATE json_change_recordings SET clip = clip - 'frames' WHERE clip ? 'frames'`,
		},
	}
}
```

**Rename a property** in four releases, because the new name is added and the old one is
removed:

1. Declare the new name as an `Optional`. Read the old name, and write every document
   without the new one, so that no old value stays under it after a rollback.
2. Declare the old name as an `Optional`. Set both names. Read the new one, and the old
   one where the new one is missing.
3. Bring a data migration that copies the value into the rows without the new name. Read
   the new name, and write every document without the old one.
4. Drop the declaration of the old name and bring the migration that removes it.

For a **changed type**, rename the property. Convert the value in the copy of step 3, and
in the release of step 2 where it sets both names or reads the old one. A new case of an
**enum** inside the document needs two releases: the first declares it, the next one stores
it, because the release before refuses a case that it does not know.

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
`orm.ContainsElement` asks whether a list column holds one element, and a GIN index on the
column serves it like `ContainsDocument`:

<!-- compiled-source: tests/fixtures/consumer/jsonqueries/tables.go#json-list-element -->
```go
func TaggedDocuments(tag string) orm.Query[Document] {
	return Documents.Query().Where(orm.ContainsElement(Documents.Tags, tag))
}
```

A text, number or other single value must be equal. An element that is an object or a list
matches by containment, so a stored object with more properties matches too.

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
