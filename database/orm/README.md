# Declare and query a table

Model directives bind concrete models and keys to the shared SQL runtime.
Use this package for model reads, writes, lifecycle callbacks and relations;
`orm/expr` and `orm/rows` provide expressions, joins and typed result selections.

Declare the model once, then run `foundry generate`:

```go
package models

//foundry:model table=products var=Products key=Code
type Product struct {
	Code  string `foundry:"member=Code,key-role=primary-text"`
	Price int64
}
```

Generation emits `ProductTable`, `Products` and the identity block beside this
source. See [complete fixture-backed declarations](../../docs/guides/model-declarations.md)
for imports, nullable values, lifecycle roles and staleness checks.

Call `orm.Check(Products)` during startup to report declaration errors together.
Each query or write also rejects an invalid table.

Column handles are methodless. One function per operation, such as `orm.Eq`
and `orm.Set`, takes the handle and keeps its concrete model, value and role
types. Use them with the query and table package functions:

```go
products, err := orm.All(ctx, db, Products.Query().
	Where(orm.Between(Products.Price, 100, 500)).
	OrderBy(orm.Asc(Products.Code)))

product, err := orm.Find(ctx, db, Products.Table, "SKU-1")
created, err := orm.Insert(ctx, tx, Products.Table, orm.Set(Products.Code, "SKU-1"), orm.Set(Products.Price, 100))
updated, err := orm.Update(ctx, tx, Products.Query(), Products.Key(), "SKU-1", orm.Set(Products.Price, 0))
page, err := orm.Paginate(ctx, db, Products.Query(), orm.Page(2, 20))
```

Omit an assignment to leave the field unwritten. `orm.Set(column, 0)` writes zero.
Nullable fields provide explicit NULL operations, such as `orm.SetNull(column)`.
Declare `value.Nullable[T]` and let generation choose the handle.

Tag transient fields with `foundry:"-"`. Relation fields infer slots and do not
become columns. `foundry:"column=email_address"` overrides the SQL name;
`foundry:"default=database"` permits omission on insert. Enums, bytes and password
hashes infer their codecs. A custom codec uses `codec=factory`, naming a
package-local function returning the exact stored codec type.

Built-in codecs carry a private framework capability and avoid per-value callback
isolation. Custom codecs, validators, scanners and JSON methods remain contained:
panic or `runtime.Goexit` fails the read, preserves safe classification and closes
the result stream after the callback exits. Applications cannot grant that
capability with `WithParameterType` or by embedding a framework scanner. A failed
collection returns no partial model slice; successful rows retain independent values.

A managed `CreatedAt` and `UpdatedAt` pair declares `role=created-at` and
`role=updated-at`. Both fields must be nonnullable, non-key `time.Time` or
`temporal.DateTime`. Use `timestamps=none` and remove timestamp role tags for
application-managed fields. A nullable deletion instant uses `role=soft-delete`.
See [timestamp conventions](../../docs/guides/model-declarations.md#timestamp-choices).

Use `orm.AllLocked(ctx, tx, orm.Lock(q))` or
`orm.AllLocked(ctx, tx, orm.ForShare(q))` for row locks.
The locked terminal functions require `*database.Tx`. Ordinary reads accept
`database.Executor`; writes accept `database.Transactor` and retain nested
transaction behavior. A `*orm.WriteError[M]` preserves a hydrated candidate when
transaction confirmation is uncertain. The candidate does not prove persistence.

Declare lifecycle hooks with `hooks=factory` on the model directive and
`input=Type` on mutated fields. Direct relations, joins and projections follow below.

The generated table binds the key once. Use `Table.Key()` for stored-key lookup.
Expose a key with `member=Code`; numeric and text keys infer ordered lookup
capabilities. A primary insertion capability needs the matching `key-role` tag.
Primary keys are comparable, cannot use sensitive codecs, and a `model.ID[M]`
key must belong to its model. Text handles retain named string types.

Numeric adjustments require a strictly positive, finite amount:

```go
product, err := orm.Update(ctx, tx, Products.Query(), Products.Key(), "SKU-1", orm.Decrement(Products.Price, 10, orm.AtLeast(int64(0))))
n, err := orm.UpdateAll(ctx, tx, Products.Query().Where(orm.Lt(Products.Price, 500)), orm.Increment(Products.Price, 10, orm.AtMost(int64(500))))
```

The bound is checked by the same SQL UPDATE. Per-key adjustments return
`orm.ErrBoundExceeded` wrapped in `fault.Conflict` for a bound-rejected visible row,
and `database.NotFound` for a missing or hidden key, with or without hooks/observers.
An empty guarded write or lifecycle locking read adds one key-only locking read
in the same transaction, retaining all visibility predicates except the bound.
Successful writes keep their statement count; see the [batch-write guide](../../docs/guides/model-batch-writes.md).
Set-based writes return the number of rows satisfying the bound. Adjustments
preserve SQL NULL and accept one numeric adjustment plus ordinary assignments.
`validation.Positive[N]()` applies the same strictly positive, finite rule to
scalar numeric input; `validation.DecimalPositive()` checks exact decimal input.
Both rules run only on the server.

Construct bounds with `AtLeast` or `AtMost`; a zero-value `Bound` is rejected.
PostgreSQL evaluates `column +/- amount` before comparing the bound. An int64 or
float64 overflow returns a database out-of-range error rather than silently
passing the guard.

`orm.InsertMany(ctx, tx, table, [][]orm.Assignment[M]{...})` inserts an atomic bounded batch.
`softdeletes=none` disables the deletion convention and conflicts with
`role=soft-delete`. `orm.ForceDelete(ctx, db, table.Query(), soft, table.Key(), key)` physically deletes active records by
default; use package `ForceDelete` with a `WithTrashed` or `OnlyTrashed` query for
deleted records. `orm.ForceDeleteAll` respects query visibility. Explicit timestamp roles
win over names; explicit timestamp roles conflict with `timestamps=none`.
`CreatedAt`, `UpdatedAt`, and `SoftDelete` retain the instant type as their second
type parameter. Upserts use `orm.OnConflict` with typed targets and assignments.

`orm.Chunk(ctx, ex, query, size, func([]M) error)` reads bounded batches with stable
ordering and preserves Limit/Offset. Later batches advance from the last ordered
values captured before the callback. Nullable ordering uses the same keyset
predicate as the existing query API; explicit NULL placement falls back to
OFFSET. Rows close before callbacks run. `EachChunked` uses the same batches and
yields one model at a time. Callback errors and cancellation stop traversal.

## Relations and projected rows

Generate slots from the annotated model, then declare relationships after both tables exist:

```go
var OrderLinks = struct { Buyer orm.BelongsTo[Order, User] }{
    Buyer: orm.BelongsToOf(Orders.Buyer, Orders.BuyerID, Users.ID),
}
orders, err := orm.All(ctx, db, Orders.Query().With(OrderLinks.Buyer))
loaded, err := orm.LoadFrom(ctx, db, Orders.Query().With(OrderLinks.Buyer), orders)
```

The generator binds `relation.One` and `relation.Many` fields to typed slots. Nullable
foreign IDs retain their non-null key type. The loader uses the shared engine's
500-key batches and 10,000-row fetched/attachment budgets. `orm.LoadFrom` returns copies;
errors publish no partial result. Target soft deletes and context scopes remain
active. `orm.Each` closes each parent batch before loading relations.

For joins, `rows.As[Tag]` creates a distinct scope, `expr.At` binds a model column
to that scope, and `rows.LeftScope`/`RightScope` move fields into the joined scope.
`rows.Define` returns a schema embedding `rows.Row[R]` from `b.Row()`;
`rows.IDOf`, `TextOf`, `NumberOf`, `EnumOf`, `TimeOf`, `BytesOf` and their
`Nullable...Of` counterparts take field pointers and choose their typed codecs.
Custom values use `rows.FieldOf(b, &r.Field, orm.Codec(custom))` or
`rows.NullableFieldOf` with the underlying value codec. `rows.Map` unifies
that field's value type with its scoped expression. `rows.Select` requires every
field once. `rows.SelectValue(Orders.Query(), Orders.TotalCents)` selects a scalar.
The complete example is [the reporting fixture](../../tests/fixtures/goway/reporting/orders.go).

Enum descriptors resolve lazily on `Check` and first use, after package
initialization. Model files can sort before generated enum files; no manual
initialization references are needed. Call `orm.Check` and `rows.Check` during
application startup to collect typed `fault.Invalid` declaration errors.

Scoped `expr.Expression[S,V,P]` keeps comparison value `V` separate from projected
value `P`. Nullable fields compare against `V` and project `value.Nullable[V]`;
use `IsNull`/`IsNotNull` for nullness. `rows.On` unifies comparable unwrapped keys,
and `rows.InnerJoin` accepts only an aliased table on its right side.

Column handles have no methods. Each operator, such as `orm.Eq` and `orm.Gt`,
is one generic function. It accepts the concrete handle first and preserves its
model, value, input and declaration-role types. A type constraint on the
column's kind decides which columns it accepts: `orm.Gt` rejects an enum,
`orm.Like` rejects a number and `orm.SetNull` rejects a required column, all at
compile time. Query chains remain methods; read terminals, lock transitions and
table operations are package functions.

Expression and source APIs take the column directly, for example
`expr.Value(Users.Email)`. Passing a column allocates no wrapper and adds no
capabilities: input columns remain ineligible for source mappings, primary
roles retain their restrictions, and encrypted columns accept assignments and
NULL checks without expression or equality access.

The [surface test](method_surface_test.go) pins methodless columns and the
retained query/table method sets. Fixture budgets cover individual kinds and
model-count growth. There are no compatibility methods or promoted `.Column`
fields, per-kind operator names or column adapters.

Generation infers JSON handles for `value.JSON[T]` and interval handles for
`temporal.Interval`, including their nullable forms. JSON handles keep the
payload type through equality, membership, containment and assignment. They support
`orm.Asc`/`orm.Desc` and `orm.IsJSONNull`, but no range comparisons or text patterns. `expr.JSONType` and
`expr.JSONLength` inspect JSON expressions. Interval handles add ordered comparisons
and sorting, without numeric adjustments or text patterns. Nullable handles distinguish SQL NULL from
values; JSON null is represented by `value.JSON[value.Nullable[T]]`.

For an interval natural key, use `key=Period` on the directive and
`codec=intervalCodec` on the field, with a factory returning `codec.Interval()`. PostgreSQL compares intervals using 30-day months and 24-hour days: an
`orm.Eq(Users.Period, temporal.Months(1))` predicate also matches stored `30 days`. Interval natural
keys therefore collide for `1 mon` and `30 days`; hydration preserves their distinct
calendar and elapsed components. Use `expr.SumInterval` and `expr.AvgInterval` for interval aggregates.
Generated binary bindings retain buffer ownership and distinguish empty bytes
from NULL. `orm.Contains` and `orm.IContains` treat `%`, `_` and `\`
as literal substring characters; `IContains` also matches case-insensitively. For example,
`orm.IContains(Users.Email, "@EXAMPLE.com")` binds a value; it never interpolates SQL.
`PasswordOf`/`NullablePasswordOf` preserve typed hash
scalar comparisons, sorting and assignment while rejecting plaintext and text
patterns. The password codec retains its sensitivity and redaction.

`EncryptedTextOf`/`EncryptedJSONOf` and their nullable constructors expose typed
`Set`; nullable handles also expose `SetNull`, `IsNull` and `IsNotNull`. They do
not support ordering, value comparisons or row projections. Single-model writes
seal after UUID generation, inside the transaction using its keyring. Every
set-based encrypted assignment is rejected, even with a primary-key equality.
Hydration opens each value with the same table, column and row key that sealed
it. Failures publish no partial model. Table/column/key
renames require re-encryption; see [encryption](../../docs/guides/encryption.md).
Unknown or committed callback failures retain reconciliation candidates through
`WriteError`; a candidate never proves successful commit.

Encrypted Go values, including nullable wrappers, infer their required envelope
bindings. They reject the `codec` tag; a plain column cannot open an envelope. Row
projections reject encrypted values because they cannot open them.

Hydration publishes only complete, successfully opened models. Buffered reads,
page reads, eager loads, and each chunk discard the failing batch. Streaming
`orm.Each` retains rows already delivered before an error; it never delivers the
failing row or any later row.

Cursor pagination and primary-key chunking are package functions:

```go
page, err := orm.CursorPaginate(ctx, db,
    models.Users.Query().OrderBy(orm.Asc(models.Users.Nickname)), request.Page)
// request is pagination.CursorRequest[Path, Filters, models.User].
// Map the returned orm.CursorPage with pagination.MapCursorPage.
err = orm.ChunkByKey(ctx, db, models.Orders.Query(), models.Orders.ID, 500,
    func(batch []models.Order) error { return process(batch) })
err = orm.EachByKey(ctx, db, models.Orders.Query(), models.Orders.ID, 500, processOrder)
```

Cursor requests/results reuse the existing HTTP pagination adapters and
`data`/`meta`/`links` JSON shape. Tokens use the unsigned v1 format and retain
the concrete model, filter and ordering scope. They are positions, not credentials: a
client may move its own position, but query predicates (tenant, soft-delete and
scopes) always still apply. Nullable
and mixed orders use the same keyset predicate, with the primary key appended as
a unique tiebreaker. Existing Limit/Offset windows are rejected.

Key chunks accept only primary-key ordering and zero Offset; Limit bounds total
delivery. Rows close before callbacks and the next key is captured before callback
edits. Deleting rows behind the boundary does not shift later batches. Keep keys
stable; iteration does not provide a snapshot across callbacks.

`orm.RequireKeyLocked(ctx, tx, Orders.Table, id)` locks one record by its key. A locked read with another filter,
scope or lock strength composes `orm.RequireLocked(ctx, tx, orm.Lock(visible.Where(orm.Eq(Orders.ID, id))))`.
The executor remains `*database.Tx`; unlocked reads retain read-pool routing.

## Typed raw hydration

`orm.Raw` and `rows.Raw` apply **no automatic scopes**: callers must write tenant,
soft-delete and other scope predicates themselves. Both use the supplied executor
exactly; raw SQL may write, so they do **not** choose a read replica. For explicit
read routing, the existing level-1 `db.QueryRead` or `database.ReadQuery` API is
available; an executor wrapper can deliberately forward `Query` to `QueryRead`
when its SQL is known to be read-only. There is no implicit SQL classification.

```go
orders, err := orm.Raw(ctx, tx, Orders.Table, "SELECT * FROM orders WHERE id=$1", id)
report, err := rows.Raw(ctx, db, OrderRows,
    "SELECT id, label FROM orders WHERE id=$1", id)
```

Results must contain exactly the declaration's column names, in any order. Use
SQL aliases for declared names. Missing, duplicate or extra names fail even when
there are zero rows. Arguments go unchanged to the executor. Existing codecs and
model encryption opening are reused; row schemas still reject encrypted types.
Any decoding/opening failure discards the whole result and closes the stream.
For `UPDATE … RETURNING`, a hydration error does not prove rollback: use an owning
transaction and preserve the executor's outcome classification.

## Direct eager trees and existence

Declare `BelongsToOf`, `HasOneOf` or `HasManyOf` once, then derive immutable target
constraints and finite trees:

```go
orders, err := orm.All(ctx, db, Orders.Query().With(
    OrderLinks.Buyer.Where(orm.Gt(Users.Age, 18)).With(UserLinks.Orders),
))

q := Users.Query().Where(orm.Has(UserLinks.Orders, orm.Gt(Orders.TotalCents, 100)))
q = orm.WithRelationLimits(q, orm.RelationLimits{
    BatchSize: 100, MaxRows: 5000, MaxDepth: 4,
})
missing, err := orm.LoadMissingFrom(ctx, db, q.With(UserLinks.Orders), users)
```

Each query load executes one parent statement plus, for each tree branch,
`ceil(distinct eligible non-null keys / batch size)` statements. Nested branches
batch the complete fetched target collection. `orm.LoadFrom` and `orm.LoadMissingFrom` issue no
parent statement; the latter preserves already-loaded slots, including empty
ones. `LoadFrom` and `LoadMissingFrom` accept a query with `With` relations and
`WithRelationLimits` overrides. They validate that query without fetching or
filtering the supplied parents; parent predicates, order and window do not change
the input collection. Both functions share the same copy-and-load engine. Supplied parent provenance/authorization belongs to the caller. Related
soft-delete and declared scopes still apply. `orm.Has`/`orm.Not(orm.Has(...))` are correlated
EXISTS predicates, compose recursively, and add zero statements or eager loads.

Defaults come from the shared relation-limits owner: batches of 500, depth 8,
and a shared maximum of 10,000 fetched rows and 10,000 attached values across the
whole tree. Query overrides apply to every branch, pagination and each chunk
window. Invalid graphs fail before parent SQL; budget/cardinality/decoding errors
publish no partial collected parents. Singular relations reject multiple matches.
`HasMany.Limit(n)` loads at most n targets for each parent; see
[newest N per parent](../../docs/guides/model-relations.md#newest-n-per-parent).
Relations have no `Offset`. Target ordering appends the primary key as a tie-breaker.

For a statement-count regression, install one detector on the pool and begin a
scope around the read. Set a threshold appropriate to the expected batch count:

```go
detector, err := database.NewStatementDetector(database.StatementDetectorConfig{
    Threshold: 4, MaxShapes: 32,
})
// Handle err; supply database.WithStatementDetector(detector) when opening db.
ctx, scope := detector.Begin(t.Context())
_, err = orm.All(ctx, db, Users.Query().With(UserLinks.Orders))
// Handle err, then check both the operation's exact statement count and shapes.
dbassert.AssertStatementShapes(t, scope)
```

Close rows before checking. Only compiler-produced shapes appear as SQL text;
raw statements use keyed fingerprints and violations include bounded call sites.
See [statement instrumentation](../../docs/guides/database-runtime.md#detecting-repeated-statement-shapes).

## Joined relation families

`ThroughOf(b, &m.Groups)` binds a `relation.Through[Group, Membership]` slot.
`ManyToManyOf` unifies the source/pivot and pivot/target key pairs without retaining
public generic queries in the descriptor:

```go
links := orm.ManyToManyOf(Users.Groups, orm.JoinKeys(Users.ID, Memberships.UserID), orm.JoinKeys(Memberships.GroupID, Groups.ID))
users, err := orm.All(ctx, db, Users.Query().With(
    links.Where(orm.Eq(Groups.Active, true)).WherePivot(orm.Eq(Memberships.Role, "admin")).
        With(GroupLinks.Owner).WithPivot(MembershipLinks.Inviter),
))
for _, user := range users {
    for _, link := range user.Groups.All() {
        use(link.Model, link.Pivot)
    }
}
```

Targets and pivots remain separate typed values in each `relation.Link`.
Distinct pivot rows remain distinct links. A pivot matching multiple targets fails
with `database.TooManyRows`; NULL keys, missing targets and filtered targets create
no link. Target and pivot soft-delete scopes apply independently. Use
`WithTrashedPivot`, `OnlyTrashedPivot` or `WithoutTrashedPivot` to change the latter.
`OrderBy` and `OrderByPivot` retain their combined call order, with target and pivot
primary keys appended as tie-breakers.

`HasManyThroughOf` and `HasOneThroughOf` accept a slot followed by two
`orm.JoinKeys` pairs: the source local key with the intermediate first key, then
the intermediate second key with the target foreign key. Both key pairs and the
intermediate owner must match. Intermediates retain their scopes. A singular
descriptor's `OfMany(orders...)`, `LatestOfMany()` and `OldestOfMany()` select one target per parent through `DISTINCT ON`, with a primary
key tie-breaker. `OfMany` requires an order. `LatestOfMany` and `OldestOfMany` honor
earlier relation orders, then use descending or ascending primary-key order,
respectively, if the primary key is absent from those orders.

`model.MorphName` and `model.Morphable` define the persisted discriminator contract.
`MorphOneOf` and `MorphManyOf` filter targets by the source's declared name.
`MorphToOf` declares one concrete slot per possible target and loads only matching
source rows. `MorphToManyOf` and `MorphedByManyOf` constrain the pivot discriminator.
Names must follow the identifier grammar. Discriminator values are bound parameters.

Each joined family uses one SELECT per key batch. Nested target and pivot branches
batch their complete collections under the same depth and fetched/attached-value
budgets. Each attached link consumes two values. Polymorphic inverses batch each
concrete discriminator group; an empty eligible key set sends no statement.
`orm.Has` and `orm.Not(orm.Has(...))` also accept these descriptors without extra round trips.
Relation writes use `orm.Attach`, `orm.Detach`, `orm.Sync` and their batch variants;
pivot lifecycle callbacks retain the declared model ownership.
## Field mutators and explicit accessors

`orm.Check` reports invalid declarations before application resources start.
`Mutate<Field>(Input) (Stored, error)` and `Access<Field>() (Result, error)` use
value receivers and exact concrete types. Their suffix must name a persisted Go
field, including after a rename; `foundry generate` checks both. The generated table
passes each mutator to its column, and writes invoke typed functions without
reflective dispatch. Mutators use a zero receiver,
so use the input argument rather than receiver state. Accessors are ordinary
explicit calls and never replace stored hydration or DTO mappings.

For a same-type transformation, add `input=string` to the stored string field.
For distinct input and storage types, add `input=EmailInput`. The generator binds
the value-receiver `MutateEmail` method, or the package-local function named by
`mutate=normalizeEmail`. Do not supply both. Input handles retain their stored
comparison, ordering and expression capabilities. `orm.Set` takes the concrete
input type; predicates take the stored type. Nullable `SetNull` keeps SQL NULL
distinct from omission and a supplied zero.

Mutators run in declaration order inside the write transaction, after automatic
timestamps and before encryption and binding. They run once per assigned value,
including values in a batch or a set update. Omitted fields and explicit SQL
NULL skip scalar callbacks. Reusing assignments starts from the original input;
direct binary inputs own their buffers. Other custom inputs retain ordinary Go
copy semantics. Return an error to abort the transaction or savepoint. Panic and
Goexit use the existing transaction isolation boundary. Keep transforms pure and
free of I/O. Encrypted fields reject mutators; transform plaintext before creating
the encrypted value. SQL adjustments cannot bypass a field's Go mutator.

The independent [mutator consumer](../../tests/fixtures/goway/models/mutators/models.go)
and its [PostgreSQL source](../../tests/fixtures/goway/pgsmoke/mutators_test.go)
exercise distinct inputs, explicit getters, omission, NULL and rollback.

Primary keys with distinct mutation inputs use
`foundry:"member=ID,key-role=input,input=FreshID"`. The generated handle accepts
`FreshID`; lookups retain the stored key type. A distinct input disables automatic
UUID creation, so an omitted required key fails before SQL. Ordinary same-type
UUID key mutators retain automatic UUID preparation.

Mutator callback errors expose only a fixed field diagnostic through ordinary
formatting. Their original cause remains available through `errors.Is` and
`errors.As`. A password field with a mutator declares `codec=<name>` (a
package-local function returning `password.Codec()`) and `input=Type`, so
generation selects `InputColumnOf` or `NullableInputColumnOf`. `PasswordOf`,
`NullablePasswordOf` and the encrypted constructors reject mutators.

### Write lifecycle

Declare a package-local `func() orm.Hooks[Order]` factory and name it with
`hooks=orderHooks` on the model directive. The factory runs inside the owning transaction, after a locked
original has been hydrated and its rows closed. It runs once per normal write.
`Saving` precedes `Creating` or `Updating`. Mutators and conventions follow these
callbacks. The effective draft is validated before mutators and encryption;
omitted required fields can be supplied with
`WriteSet(write, orm.Set(Orders.TotalCents, 0))`.

Draft getters accept typed setter functions. Declare callbacks with the concrete
model and input types:

```go
setTotal := func(v int64) orm.Assignment[Order] { return orm.Set(Orders.TotalCents, v) }
setNote := func(v LabelInput) orm.Assignment[Member] { return orm.Set(Members.Note, v) }
```

`orm.WriteGet(write, setTotal)` returns `Optional[int64]`;
`orm.WriteNullableGet(write, setNote)` returns `Optional[Nullable[LabelInput]]`.
`orm.WriteIsSet(write, setNote)` also reports an explicit NULL as assigned. These functions preserve input values without running mutators. Use the
nullable getter for nullable fields. Getter/assignment errors abort the draft even
if a callback ignores them. Draft pointers are valid only during before hooks.

`orm.WriteUnset(write, setNote)` removes the pending assignment in
Saving/Creating/Updating. Getters then report omission, including after an explicit
zero or SQL NULL. It does not assign a zero or NULL, invoke mutators, or undo a
previously persisted value. Unsetting an omitted field is harmless. Later hooks can
set it again; automatic defaults/timestamps still follow their ordinary conventions.
The setter keeps the model and input types; foreign declarations and expired drafts
fail validation. Caller-owned assignment slices remain reusable.

After RETURNING has hydrated and closed its rows, `Created` or `Updated` precedes
`Saved`. Deletion runs `Deleting` then `Deleted`; force deletion adds
`ForceDeleting` before `Deleting` and `ForceDeleted` after `Deleted`. Restore runs
`Restoring` then `Restored`. A callback error, panic, Goexit or cancellation aborts
the owning transaction/savepoint. Hook and comparison errors expose fixed framework
text while retaining the original cause for `errors.Is`/`errors.As`. The supplied
context carries the 32-level lifecycle nesting bound; propagate it to nested
operations.

`Changes[Order]` contains only persisted fields, with locked originals and actual
RETURNING results (including defaults, triggers and managed timestamps).
`ChangeOf(changes, Orders.TotalCents)` returns the existing
`lifecycle.FieldChange[int64]`; `NullableChangeOf(changes, Members.Note)` retains
`Nullable[StoredLabel]`. `Assigned` reflects effective assignments, even if the
canonical stored value did not change. `Before` is absent on create; `After` is
absent after physical deletion. Snapshot getters return owned binary buffers and
exclude ignored fields and relation slots. `Compare(Orders.Table, before, after,
assignments...)` provides the same comparison without a write or operation tag.

Observers use `NewObserver[Order]("orders.audit")` and `RegisterObserver` through
the existing database Module/provider registration at `application.New`.
Dependency constructors return `func() Hooks[Order]`. Each application's pool owns
an immutable observer set. At every stage local hooks run first, followed by
observers in declaration order, including models without a local factory.
`NewDeletionObserver` limits dispatch to deletion operations.

`AfterCommit` callbacks merge through successful savepoints, are discarded on
rollback, and run after the outer commit releases its connection. All callbacks
run even if one fails; failures preserve the committed outcome and reconciliation
candidate. Use the transaction supplied to after hooks for durable outbox/audit
writes: in-memory after-commit work is not crash durable.

Set writes skip per-model hooks, observers and change capture. A declaration with
hooks or observers requires `orm.UpdateAll(ctx, tx, orm.WithoutModelHooks(Orders.Query()), assignments...)`
(and likewise delete/force-delete); unknown executor wrappers require this explicit
acknowledgement too. Per-model writes reject the acknowledgement. `InsertMany`
retains its existing bulk semantics: no per-model hooks/observers.
Observer discovery uses a concrete framework-owner lookup;
it never invokes a wrapper's observer method or gives it an internal capability.
Per-model writes through wrappers dispatch observers from the supplied transaction.

`orm.ForceDelete(ctx, db, Orders.Query(), Orders.Soft, Orders.Key(), id)` preserves default active visibility. For deleted
rows use `ForceDelete(ctx, db, Orders.Query().WithTrashed(), Orders.Soft, Orders.Key(), id)`;
`OnlyTrashed` and other predicates are retained through locking and deletion.

## Typed relation aggregate slots

Declare a non-persisted `relation.Value[V]` field on the annotated model.
Generation emits its `orm.Value[Model,V]` handle. Like relation slots, aggregate slots cannot carry
persistence tags and do not enter write drafts or ordinary row hydration.

Bind computations after tables and relations have initialized:

```go
var UserValues = struct {
    OrderCount orm.AggregateRelation[User, int64]
    OrderTotal orm.AggregateRelation[User, value.Nullable[decimal.Decimal]]
}{
    OrderCount: Users.OrderCount.Using(
        expr.Related(UserLinks.Orders, expr.Count[Order]())),
    OrderTotal: Users.OrderTotal.Using(
        expr.Related(UserLinks.Orders, expr.Sum(Orders.TotalCents))),
}

users, err := orm.All(ctx, db, Users.Query().With(UserValues.OrderCount))
count := UserValues.OrderCount.Using(expr.Related(
    UserLinks.Orders.Where(orm.Gt(Orders.TotalCents, minimum)),
    expr.Count[Order](),
))
users, err = orm.LoadMissingFrom(ctx, db, Users.Query().With(count), users)
```

Keep dependencies flowing from tables to relation namespaces to aggregate
namespaces. Table initializers must not reference relation or aggregate namespaces;
relation initializers must not reference aggregates. Compose nested eager loads at
use sites, for example `OrderLinks.Buyer.With(UserValues.OrderCount)`.
Wrapping a reference in a closure does not remove a Go initialization cycle.

`expr.Related` preserves the source model, measured model and exact aggregate result.
`Using` retains the destination slot when replacing its computation. Computations
without slot binding fail validation before execution. Different declarations of
the same model remain distinct owners and cannot be mixed.

The [expression aggregate rules](expr/README.md) apply unchanged: counts return
`int64`, existence returns `bool`, exact sums/averages return nullable decimal,
float summaries return nullable float64, interval summaries return nullable interval,
and extrema retain the present field type with one nullable layer. Use the existing
`SumFloat`/`AvgFloat` and `SumInterval`/`AvgInterval` constructors for those families.
`expr.Filter` takes expression row predicates, for example
`expr.Filter(expr.Sum(Orders.TotalCents), expr.Gt(expr.OrderRow(expr.Value(Orders.TotalCents)), 0))`.
It filters the measure without hiding cardinality errors in the input relation.
Relation `Where` restricts that input before aggregation.

A joined relation measures targets. `orm.Pivot(UserLinks.Groups)` measures
its concrete pivot, retaining target and pivot filters and soft-delete visibility.
Counts include duplicate edges; use `expr.CountDistinctField(Groups.ID)` for distinct
targets. Missing targets and NULL join keys contribute no edges. Singular relations
still reject multiple matching rows; many-to-many relations reject a pivot matching
multiple targets. Direct, through and concrete morph families are supported.
Aggregate sources must be framework descriptors: zero, nil and application wrappers
(including embedded `AggregateSource` interfaces) fail validation before SQL.
One-of-many, `HasMany.Limit` and MorphTo inputs are rejected at plan validation.
Inputs requesting eager target or pivot children are also rejected; load those as
separate branches.

Loading uses existing `With`, `orm.LoadFrom` and `orm.LoadMissingFrom`, including nested target and
pivot branches, transactions, locked reads and chunk windows. Each selected slot
executes one grouped statement per batch of distinct eligible non-null source keys.
Slots are not fused. A query adds its parent statement; explicit loads add none.
Empty key sets execute no aggregate SQL. Relation ordering is omitted from grouped
SQL. Shared row and attachment limits apply: each returned group consumes one row,
and each computed parent slot consumes one attachment, including empty results.
These limits bound returned data, not the rows examined by the database.

`Get()` returns the typed value and a loaded flag. A loaded zero/false/SQL NULL is
preserved by `orm.LoadMissingFrom`; `orm.LoadFrom` refreshes it. No related models are hydrated to
compute a summary. Errors or cancellation discard the collected result and leave
caller-owned parents untouched. All statements use the supplied executor; choose
transaction isolation when separate slots require one consistent snapshot.

## Complete-model retrieval and global scopes

`retrieval=orderRetrieval` on the directive names a package-local factory
returning `orm.RetrievalHooks[Order]`. `Retrieved(ctx, executor, order)` runs after complete stored
hydration and successful row closure. Each nonempty fetch/batch constructs the
local factory first, then retrieval observer factories in registration order;
each model invokes local callbacks before observers. Register instance-owned
read observers with `NewRetrievalObserver[Order]("orders.read")` and
`RegisterRetrievalObserver`, using the existing database Module at
`application.New`. Write and retrieval observer kinds remain distinct.

Reads use the actual rows' frozen observer owner. Unknown executor wrappers
cannot prove absence and receive no internal capability. `orm.Each` keeps streaming
when callbacks cannot run; otherwise it reads bounded, stable, closed batches
before callbacks and delivery. `All`, pagination, chunks and loaded relation
roles dispatch retrieval. A failed batch publishes no pending models. Earlier
delivered batches remain delivered. Write hydration, DTO projections and scalars
skip retrieval, even when their source has read callbacks. `orm.Raw` dispatches
retrieval for its complete models while bypassing all scopes and read routing.
A callback failure does not roll back SQL supplied to Raw.

Attach tenant defaults with `scopes=orderScopes` on the model directive.
Define the package-local factory as `func(OrderTable) []orm.GlobalScope[Order]`.
It receives the completed typed table, avoiding a partly initialized package
variable. See the [scope guide](../../docs/guides/model-global-scopes.md).

The source runs once when first needed. It may construct relation predicates but
must not compile or execute queries. Each scope returns an additive predicate
and an error; a zero predicate, foreign declaration, missing context/tenant,
invalid name, duplicate name or callback failure fails closed before SQL.
Source failures, including panic and Goexit, are retained by the declaration;
every later scoped operation returns the failure without executing SQL.
Context values are explicit typed request metadata. There is no service registry
in the context. Every terminal uses its executing context; `WithScopeContext(q,
ctx)` only supplies context for `orm.Compile` and inspection.

Scopes apply through the shared effective-predicate owner to reads, keyed and
set writes, relation targets/pivots, aggregates, joins and subqueries. Inserts
are unfiltered. Remove defaults for one query with `WithoutGlobalScope(q,
scope)` or `WithoutGlobalScopes(q)`; explicit predicates and soft-delete
visibility remain. Apply these before taking a row lock. Relation package
functions preserve the concrete descriptor and its other side's defaults:
`WithoutRelationGlobalScope`, `WithoutRelationGlobalScopes`,
`WithoutPivotGlobalScope` and `WithoutPivotGlobalScopes`. Bypasses do not mutate
the source query, descriptor or declaration. Treat them as explicit authorization
choices, especially for tenant scopes.

## Audit capture and history

Declare model-owned policy with `orm.AuditPolicyOf(Orders.Table,
 orm.AuditField(Orders.Note, record.Exclude))`. Unspecified fields use
`record.Automatic`; `record.Redact` retains change flags and hides values.
A zero `orm.AuditPolicy[Order]` applies Automatic everywhere. Policies cannot
exclude, ignore or redact the primary key while retaining it as the subject identity.
Foreign columns, duplicate rules and invalid disclosures fail registration or
capture. Encrypted fields use `orm.AuditField` for explicit Exclude, Ignore or Redact; Automatic redacts them.

Register `orm.Auditing(Orders.Table, policy)` through
`audit.Register(r, pool, recorderKey, config, declaration)` in an application
module. The recorder and write observer belong to that application instance.
Created, Updated, Deleted and Restored capture inside the business transaction,
after local callbacks. Force deletion uses Deleted once. An audit failure or a
later write failure rolls back both business and audit rows. Set writes still
require explicit `WithoutModelHooks` acknowledgement and produce no automatic
audit entries. Install audit storage through the existing audit migrations.

`record.Exclude` omits values but preserves the update row as evidence of who
changed the model and when. `record.Ignore` opts out of that evidence: only an
update touching at least one ignored field and no other fields except ignored
fields and the managed `updated_at` skips its audit row. An update touching only
`updated_at` still records. `created_at` has no special exemption. An assigned
but unchanged non-ignored field keeps the row. Creates, deletes and restores
always record, omitting ignored fields; other hooks and observers still run.
Use Exclude or Redact for changes that need evidence, such as secret rotation.
See [audit policy](../../docs/guides/audit.md#transaction-and-lifecycle-behavior).

All hooked or observed models read update before-images with `FOR NO KEY UPDATE`,
including soft deletes and restores; physical deletes use `FOR UPDATE`.
The ORM cannot infer UNIQUE columns: changing one can upgrade the lock and
cause a `40P01` deadlock with a child inserter that then updates the parent.
Take explicit `FOR UPDATE` first using `orm.Lock` in the same transaction;
see [row locks and unique columns](../../docs/guides/model-writes.md#row-locks-and-unique-columns).

`orm.Audit(Orders.Table, changes, policy)` also captures a lifecycle callback's
stored changes without SQL. Standalone `Compare` results cannot be audited.
Updates, soft deletes and restores retain assigned or changed fields plus the
key; creates and physical deletes retain complete snapshots subject to policy.
Values come from locked originals and RETURNING, after mutators and database
changes; accessors never replace them. Sensitive codecs, encrypted fields and
sensitive names are redacted before their capture binder runs. Nested JSON keys
are redacted by the shared record owner before binding the audit row. Fields
that are neither assigned nor changed, excluded fields and ignored fields do not
invoke their capture codec.

History remains `record.Model[M,K]`; use `orm.AuditRead(history, Orders.TotalCents)`
or `orm.AuditReadNullable(history, Orders.Note)` with stored column handles.
Both also accept encrypted columns to expose redaction state.
An omitted field, an absent model snapshot and SQL NULL remain distinct.
Redacted fields and partially redacted JSON cannot hydrate fabricated values;
inspect `Snapshot()` for deliberate export. The same declared codecs restore
persisted keys and historical field values. Audit helpers are package functions
and add no methods or per-column closures to ordinary reads.

## Pivot relation writes

Relation writes are package functions. Relation descriptors retain their own
chain methods; model queries and tables use the package terminals. Inputs and results retain the concrete source,
target and pivot types:

```go
pivot, err := orm.Attach(ctx, db, UserLinks.Groups, user, group,
    orm.Set(Memberships.Role, "member"))
changes, err := orm.Sync(ctx, db, UserLinks.Groups, user, groups,
    []orm.Assignment[Membership]{orm.Set(Memberships.Role, "member")}, nil)
removed, err := orm.Detach(ctx, db, UserLinks.Groups, user, group)
```

`AttachMany`, `SyncWithoutDetaching`, `Toggle`, `DetachMany`, `DetachAll` and
`UpdatePivot` cover bounded bulk operations. `Sync` accepts separate create and
update assignment slices. A nil update leaves retained links unchanged. The
relation supplies both endpoint keys and rejects endpoint assignments in create
and update drafts. It uses the stored key directly when a pivot key has a distinct
mutator input. An omitted morph discriminator uses the relation default unless the
field has a distinct mutator input, which requires an explicit assignment.
Explicit assignments and hook replacements run the mutator once. Typed draft
getters retain the input type. Hooks must preserve the selected target. Batch
attachment checks the stored pivot against the relation filters and source key.
Single `Attach` rechecks both original endpoint identities and their scopes
after pivot hooks, inside the same transaction. Target inputs are deduplicated
by refreshed relation keys in input order. Attach permits duplicate existing
links when the database constraints allow them.

Writes refresh and share-lock endpoint identities, skip retrieval callbacks and
retain global scopes, target filters, pivot filters and soft-delete visibility.
Bulk operations that read current links take `FOR NO KEY UPDATE` on the source to
serialize competing changes. Existing links are locked in primary-key order.
Bulk sync/detachment selects existing links by pivot filters;
target filters constrain requested endpoints and inserted-link checks.
`Detach` soft-deletes when declared; `ForceDetach` requires a soft-delete pivot
and preserves selected pivot visibility, including `WithTrashedPivot()`.

Pivot hooks or observers select the ordinary per-model lifecycle. Otherwise,
create/update/removal uses one set statement per change kind, except that an
update assigning an encrypted field selects its pivots and changes each with its
own statement. No per-row savepoints
are added: each operation owns one transaction, or one savepoint inside the caller's
transaction. With primary endpoint keys, attachment uses four statements for any
hook-free batch (source, targets, INSERT, postcondition). Sync adds a current-links
read and one statement for each nonempty set-based update/removal; inserts also
add their
postcondition. Hooked inserts cost one statement per pivot; hooked updates/removals
also select candidates and lock each original. Internal reads do not call Retrieved.

`WithRelationWriteLimit(links, n)` lowers the existing atomic row bound. Oversized
inputs and candidate sets fail. `Sync` and `DetachAll` also fail when the source has
more links within the pivot filters than the bound; `SyncWithoutDetaching`, `Toggle`,
`DetachMany` and `UpdatePivot` then count only the links to the passed targets.
Set-based RETURNING rows are bounded too, and an excess rolls back the operation
with `fault.Invalid`. Endpoint cardinality violations
remain `database.TooManyRows`. Ordering and eager-child options are rejected on write
relations. Empty target batches still refresh the source.

Errors never return successful partial results. Unknown commit and committed
callback failures preserve `WriteError[P]`, `WriteError[[]P]` or
`WriteError[PivotChanges[P]]` according to the function's result. `Candidate()` is
reconciliation data, not proof of persistence or permission to retry. After-commit
callbacks remain owned by the outer transaction.

## Conflicts and upserts

Upserts use package functions and an explicit immutable conflict policy:

```go
policy := orm.OnConflict(orm.ConflictKey(Users.Email)).DoUpdate(
    orm.ConflictIncoming(Users.Name), // EXCLUDED, already transformed
    orm.ConflictNull(Users.Nickname),
)
item, err := orm.Upsert(ctx, db, Users.Query(), policy,
    orm.Set(Users.Email, "ada@example.test"), orm.Set(Users.Name, "Ada"))
```

Conflict captures are framework-owned. `ConflictSet` accepts declared column handles directly;
application embedding wrappers cannot replace their setters. `ConflictNull` uses
sealed nullable metadata and never calls an application `SetNull` override.

`orm.ConflictSet(column, input)` accepts the column's ordinary write input, including
its distinct mutator input. Literal updates transform once per policy execution;
`ConflictIncoming` copies the destination's own proposed value without transforming
it twice. Omitted proposed fields use database defaults or NULL. Encrypted fields
cannot be conflict update targets. `OnConflictConstraint[User]("users_email_key")`
selects a named constraint. PostgreSQL owns constraint/index existence.

`UpsertMany` accepts a bounded batch of assignment slices. Both APIs skip local
hooks, observers, retrieval callbacks and automatic audit;
`WithoutModelHooks` is unnecessary. Mutators, encryption of proposed
insert fields, timestamps and complete RETURNING hydration still apply. Managed
update timestamps copy the normalized proposed instant. A skipped conflict has no
returned model; batch result order does not map results to input positions.

`policy.Where(...)` conditions the update using the stored row. Destination global
scopes and soft-delete visibility also constrain DO UPDATE. When an
unconditional update has effective visibility predicates, a missing returned
row causes `fault.Conflict` and rolls back the batch. A trigger can also suppress
a row. Inserts remain unfiltered.
Conflicting repeated update targets are PostgreSQL errors. Caller transactions use
the existing savepoint behavior; reconciliation failures retain typed candidates
in `WriteError`.

Advanced conflict expressions use `orm/rows` and the existing `orm/expr` functions:

```go
records := rows.ConflictRowsOf(Products.Query())
stored := expr.At(records.Stored(), Products.Price)
proposed := expr.At(records.Proposed(), Products.Price)
policy := rows.OnConflictKeys(expr.Group(expr.Value(Products.Code))).
    TargetWhere(orm.Gt(Products.Price, 0)).
    DoUpdate(rows.SetConflictValue(Products.Price, expr.Add(stored, proposed)))
policy = rows.ConflictWhereRows(policy, expr.Greater(proposed, stored))
```

`OnConflictKeys` accepts row-phase index expressions. `TargetWhere` (or
`rows.ConflictTargetWhere` for computed predicates) describes a partial index;
its fixed migration values are rendered as schema constants. Ordinary insert
inputs, update calculations and conditions remain bound parameters. PostgreSQL
owns physical index compatibility. Subqueries and selected-phase expressions
cannot be index targets.

`ConflictRowsOf` exposes complete stored and proposed records in a distinct
`rows.ConflictRow[M]` scope. Query filters do not become conflict conditions.
The proposed record includes database defaults and trigger changes. Conflict
rows cannot execute or serve as standalone SELECT sources. Use `rows.Correlate`
with them for correlated scalar calculations and existence conditions;
`rows.ConflictScalarRowQuery` and `rows.ConflictScalarNullableRowQuery` handle
independent scalar selections. Source declarations and global scopes remain
validated, and missing tenant context fails closed before SQL.

`SetConflictValue` requires a declared destination and its exact stored type,
including nullability. Use `expr.NullableRow` to widen a required result.
Encrypted destinations remain excluded. A field with a Go mutator accepts only
its own proposed value as a calculation; other SQL calculations cannot bypass
that mutator. Upsert lifecycle, transaction and bounded RETURNING behavior are
unchanged from the literal conflict API.

## Insert-select and source writes

Source writes use `orm/rows` package functions and immutable builders. Source
expressions keep their scope and exact stored type, including nullability.
Mapping, match-key and operation types cannot be converted into one another:

```go
source := rows.From(Products.Query().Where(orm.Gt(Products.Price, 0)).Limit(100))
insert := rows.InsertFrom(source, Products.Query(),
    rows.MapInsert(Products.Code, expr.Value(Products.Code)),
    rows.MapInsert(Products.Price, expr.Value(Products.Price)))
inserted, err := insert.Returning(ctx, db, 100)

matched := rows.MatchSource(Products.Key(), expr.Value(Products.Code))
update := rows.UpdateFrom(Products.Query(), source).Match(matched).
    Select(rows.MapUpdate(Products.Price, expr.Value(Products.Price)))
count, err := update.Exec(ctx, db)
count, err = rows.DeleteUsing(Products.Query(), source).Match(matched).Exec(ctx, db)
```

`Values(assignments...)` replaces fixed inputs and normalizes them once inside
the owning transaction. SQL mappings cannot bypass Go mutators, copy encrypted
envelopes, or replace a managed update timestamp. Updates cannot assign primary
keys. Literal encrypted inputs are rejected for these set-based writes.

Omitted insert fields keep database defaults or NULL. Required fields must be
mapped or supplied; UUID keys require a source/literal value or database default.
No single Go-generated UUID is shared across selected rows. Managed creation time
is supplied only when omitted; update time always comes from the owning clock.

Source filters, windows and tenant scopes remain intact. Destination scopes apply
to updates and deletes; inserts are unfiltered. Missing tenant context fails
closed. `MatchNullableSource` allows nullable keys; NULL matches no destination.
Mapped updates require at most one source match per affected model and roll back
on ambiguity. Literal-only updates and deletes tolerate repeated source keys.

`Exec` returns an affected count. `Returning` accepts a limit from 1 through
`orm.MaxInsertRows` (1000), hydrates complete models, and rolls back on overflow,
decode failure or row-close failure. The limit bounds retained models, not SQL
work or field sizes; it neither truncates the source nor promises result order.

These explicit set-based APIs skip local hooks, observers, automatic audit and
retrieval callbacks. No `WithoutModelHooks`
acknowledgement is required. They retain the existing transaction/savepoint and
write-outcome reconciliation behavior. `DeleteUsing` applies soft deletion when
configured; `ForceDeleteUsing` requires a soft-delete declaration and preserves
the supplied destination visibility (`WithTrashed` includes deleted rows).

## Scoped keyed writes

Use package functions when a primary-key write must also retain an existing
selection, such as a tenant boundary:

```go
visible := Users.Query().Where(orm.Eq(Users.TenantID, tenantID))
user, err := orm.Update(ctx, tx, visible, Users.Key(), id, orm.Set(Users.Name, "Ada"))
removed, err := orm.Delete(ctx, tx, visible, Users.Key(), id)
```

Both predicates constrain the write. The key must come from that exact table
declaration. Ordinary lifecycle hooks, observers, complete returning hydration,
savepoints and single-row cardinality checks remain active. A scope mismatch
returns `database.NotFound`. Delete uses soft deletion when declared; otherwise
it physically removes the row. Unknown commit outcomes retain `WriteError`
reconciliation candidates and must not be retried automatically.

## UUID seeks and bounded lifecycle writes

Use `UUIDLess`, `UUIDLessOrEqual`, `UUIDGreater` and `UUIDGreaterOrEqual` for
PostgreSQL bytewise UUID comparisons. Both the query model and `model.ID[T]` owner
remain checked by Go. Nullable UUID columns compare present values; SQL NULL
does not match. The corresponding `expr` functions accept scoped row expressions;
use their `Nullable` variants for nullable row values. They add no column methods.

```go
page := Files.Query().Where(orm.UUIDGreater(Files.Key(), after)).
    OrderBy(orm.Asc(Files.Key())).Limit(100)
```

`UpdateEach(ctx, writer, query, limit, draft)` accepts a callback of type
`func(context.Context, *database.Tx, M) ([]orm.Assignment[M], error)`.
`DeleteEach(ctx, writer, query, limit)` performs normal physical or soft deletion.
`RestoreEach(ctx, writer, query, soft, limit)` restores only trashed candidates.
`ForceDeleteEach(ctx, writer, query, soft, limit)` physically deletes candidates,
preserving the query’s active/trashed visibility. Both require the declaration’s
`SoftDeletable[M]` token, such as `Users.Soft`; foreign or zero tokens fail before I/O.

All four operations lock the complete candidate set in primary-key order, require a positive
limit no greater than `MaxPerModelWriteRows`, and reject overflow and duplicate
identities before any draft or lifecycle callback. Incoming lock policies are
rejected; candidate selection waits with `FOR NO KEY UPDATE` for SQL updates
(including soft deletes and restores) and `FOR UPDATE` for physical and force
deletes. The [UNIQUE-column caveat](../../docs/guides/model-writes.md#row-locks-and-unique-columns)
also applies to batches. Ordering, pagination,
eager-loading options and `WithoutModelHooks` are rejected.

Each row uses the normal hooks, observers, mutators, encryption, timestamps and
change tracking. Internal candidate hydration skips retrieval hooks. Rows are
closed before callbacks; propagate the supplied callback context and transaction
to nested work. One atomic transaction (or one enclosing savepoint on a supplied
transaction) covers all candidates, with no savepoint per model. Cancellation,
callback failures and later write failures roll back the operation and discard
its after-commit work. Successful results follow primary-key order.

An uncertain commit or committed after-commit failure returns no successful rows.
`*orm.WriteError[[]M]` retains reconciliation candidates; `Candidate()` is not
proof of persistence. There is no automatic retry. These bounded lifecycle
operations differ from set-based `UpdateAll`/`DeleteAll`, which explicitly skip
per-model behavior.

## Declaration roles

Declare managed timestamp pairs with `role=created-at` and `role=updated-at`.
A lone ordinary creation timestamp uses `role=time` while conventions are enabled;
`timestamps=none` disables name conventions. Managed roles cannot use input
mutators or database defaults. See [model declarations](../../docs/guides/model-declarations.md).

Every mutated field requires `input=Type`, even when input and stored types match.
Each generated input capability family retains its private layout; a cast cannot
grant an enum numeric operations. Expose a primary insert-select key with
`member=ID,key-role=primary`. It cannot also be an input key. Primary keys never
support source updates.

`role=soft-delete` generates `Users.Soft`. Pass that exact capability to force-delete
operations. It does not grant visibility or authorization.

Every force-delete entry point requires this token, including `ForceDeleteAll`,
`rows.ForceDeleteUsing` and pivot `ForceDetach`. Tokens are bound to the exact
model declaration; zero and foreign-declaration tokens fail before SQL. Query
visibility remains unchanged. Normal soft deletion does not require the token.

`rows.MapInsert` and `rows.MapUpdate` take the column directly and accept only
columns whose role allows the mapping.
Both reject Input fields and managed update timestamps; creation timestamps remain
eligible. Embedding a column in an application wrapper does not grant mapping
eligibility. Runtime declaration, ownership and SQL-mapping checks remain active.

### Framework adapters

Extension fields remain ordinary `translations.Text`, `attachments.One[M]`,
`attachments.Many[M]` and `metadata.Value[V]` values on the model. The directive
generates their slot bindings; they add no persisted columns. Declare
policies separately with `translations.TextOf`, `attachments.OneOf` /
`ManyOf` and `metadata.ValueOf`, passing
`extensions.BindSlot(Articles.Key(), Articles.Title)`. The owner comes from
`extensions.DefineORMOwner("articles", orm.IdentityOf(Articles.Table,
Articles.Key()), extensions.OwnerOptions{StorageModel: "articles"})`. Keep that
storage identity pinned across table renames.

Bind each descriptor to its concrete manager once, then pass
`bound.Title.Relation(Articles.Title)` to a query with `With`, then use `orm.LoadFrom` or
`orm.LoadMissingFrom`. This uses the existing extension fetcher and shared relation row
budgets, including loaded-empty values and batch splitting. Register
`slots.DeclareORM(owner, parts)` through the existing model-extension
assembly to retain deletion cleanup. Runtime managers never live in the table.

HTTP binding accepts `modelbinding.ByKey(db, orm.Keyed(Users.Query(), Users.Key()),
pathKey)`. Use `ByColumn` for a unique alternate key, `ThroughRelation` for a direct
parent relationship, and `ThroughSelectedRelation` to retain earlier nested models.
Duplicate matches fail before eager loading; missing or out-of-scope matches keep
the existing 404 behavior. Binding does not acquire authorization or locks.

`factory.Define(Users.Table, build)` accepts a builder returning
`[]orm.Assignment[User]`. Existing states, relationship composition and after-create
hooks work with that concrete draft type. Batch creation uses `orm.InsertEach`,
which invokes every row's lifecycle in one bounded transaction, with one enclosing
savepoint for a caller-owned transaction. Unknown outcomes remain failures with
reconciliation candidates; no automatic retry occurs. Factories and binding adapters use the generated model declarations.

Pagination adapters consume `orm.PageResult`, `orm.SimplePage`, `orm.CursorRequest`
and `orm.CursorPage`. These expose the shared SQL pagination
contracts in `internal/querycore`. Validation, field shapes, cursor bytes and
redacted formatting live there; the reflected defining package is the
shared owner. Applications continue using the public aliases. HTTP pagination
retains the published cursor schema identity, so manifests and generated clients
do not depend on the implementation package.

The extension namespace uses `TextHandle`, `OneHandle`, `ManyHandle` and
`ValueHandle`: direct typed methods over private, non-generic callback state.
These handles reuse the existing managers and preserve publication outcomes.
`OneHandle` and `ManyHandle` remain distinct, non-convertible capabilities.
Lookup diagnostics (`Keyed`, `Unique`, `RelatedUnique`) redact scoped values under
ordinary, detailed and Go-syntax formatting.

## Compile-footprint rules

The footprint tests cap compiled function counts before linking at 115% of each
probe's measured baseline, rounded up, and enforce a separate budget for model
growth. See [query build resources](../../docs/guides/query-build-resources.md).

| Rule | Constraint |
| --- | --- |
| R1 | Keep public generic method sets at most 25 exported methods per type. Private signatures remain subject to reachability checks; the sealed ordered marker is private. |
| R2 | Keep generic method bodies thin; delegate substantial work to the non-generic core. |
| R3 | Do not embed heavy generic state in public generic structs; use non-generic state or typed function fields. |
| R4 | Keep every method signature, including private signatures, restricted to thin types. Enter long-tail SQL families through package functions. |
| R5 | Extend `internal/querycore` and existing compiler/executor/transaction owners. Hydrate through validated offsets and column scanners. |
| R6 | Immutable declarations may be package values. Mutable runtime services remain instance-owned and injected; no global registry. |
| R7 | Exported symbols need documentation and a one-line example; package docs provide recipes. |
| R8 | Test common usage footprints and generic reachability so an API addition cannot silently make every importer expensive. |
| R9 | Do not build public generic types from embedding chains. Each type declares its own methods as thin shells over shared helpers; every embedding level recompiles each promoted method, and its pointer wrapper, per instantiation. |
| R10 | Code that every application links must not call a method by a name that the linker cannot read: `reflect`'s `Method(i)`, `MethodByName(variable)`, `text/template` and `html/template`. One reachable call makes the linker keep every exported method of every type, about a quarter of a program. `MethodByName` with a constant name is fine. `TestProgramKeepsOnlyUsedMethods` in `tests/fixtures/deploy-acceptance` links an application and names the caller. |

## Diagnostic redaction

ORM query handles redact retained predicate literals, bound data values,
assignment inputs, numeric guard bounds, cursor tokens, plan contents and fixed
pivot bindings from `fmt` formatting and interpolating errors such as
`fmt.Errorf("query: %+v", q)`. This includes `%v`, `%+v` and `%#v` through private
and nested wrapper fields. Structural query metadata, including `LIMIT`/`OFFSET`,
identifiers and SQL shape, is outside this guarantee and may remain visible, even
when the compiler sends it as a parameter. Compiled statement formatting omits its
retained SQL text too, because explicit raw SQL can contain literals.

Explicit accessors such as `Statement.SQL()`, `Statement.Arguments()`,
`Cursor.Token()`, mutation input readers and `Plan.Root()`/`Plan.JSON()` still
return their inspection data. Formatting the returned data is an explicit
disclosure; the guarantee does not redact hydrated models or page items.

## Lifecycle terminals and query plans

`CreateEach(ctx, db, query, drafts)` runs one normal creation lifecycle per input,
atomically, in input order. A valid empty batch does not acquire a transaction.
`CreateOrFirst(ctx, db, query, assignments...)` tries insertion first in a
savepoint. Only a unique violation from that INSERT on the model's own table
allows recovery: after rollback, it reads the first matching competitor. Recovery
requires server-reported schema, table and constraint metadata matching the
resolved destination; missing metadata preserves the violation. Hooks,
observers, hydration errors and uncertain outcomes never trigger recovery or
retry. The query must select the conflicting row; snapshot isolation can hide a
competitor, in which case the violation is returned. Internal reads skip Retrieved.
`FirstOrCreate` locks the first primary-ordered match, while `UpdateOrCreate`
accepts separate creation assignments and a typed update callback. Only the chosen
branch prepares assignments. Omitted creation fields inherit unambiguous top-level
equality predicates, including global scopes; mutated fields require explicit input.
A created row must satisfy the original query. Concurrent absent rows rely on
physical unique constraints; these functions do not retry. Internal model reads
skip retrieval callbacks. Read ordering, windows and eager loads are rejected.

`PruneBatch(ctx, db, query, size, mass)` physically removes a bounded batch of
ordinary models. Soft-delete models use `ForcePruneBatch(ctx, db, query, soft,
size, mass)` with their declaration token. Selection locks rows in primary-key
order and preserves filters and visibility. With `mass=false`, every model runs
its deletion lifecycle. `mass=true` explicitly acknowledges one DELETE without
per-model hooks, observers or audit. Each batch is atomic. `prune.ORMModel` and
`prune.ORMSoftModel` register these operations with the [bounded prune registry](../prune/README.md).
The registry uses `orm.MaxPerModelWriteRows`.

`Explain` returns a bounded typed PostgreSQL `Plan` without running the SELECT;
`ExplainAnalyze` explicitly executes it. Neither hydrates models, dispatches
retrieval callbacks nor runs eager loads. Locked models use `orm.ExplainLocked` or
`orm.ExplainAnalyzeLocked`, requiring `*database.Tx`. The corresponding `rows`
functions accept ordinary `Result`, locked results or transaction-owned records
and scalars. Adapt projections, scalars and sets through the existing `rows.Read*`
functions. `rows.ExplainCursor`/`ExplainValueCursor` and their Analyze variants
plan canonical cursor ordering without adding a page boundary. Plan formatting is
redacted; explicit `Root` and `JSON` accessors return
owned snapshots and may expose server predicates and bound values.

`orm.Increment` and `orm.Decrement` adjust required and nullable numeric columns.
Amounts are positive and finite; `AtMost` guards increments and `AtLeast` guards
decrements. Numeric primary and lookup keys (`orm.NumberKey`) expose comparisons, ordering
and identity assignment, but no numeric adjustment functions. Managed timestamps and input
columns also have no numeric adjustment capability. A guarded per-key update
returning no row distinguishes visible bound rejection (`ErrBoundExceeded`) from a missing or hidden key (`database.NotFound`).


Projection callbacks use `rows.EachRead(ctx, db, rows.Read(report), consume)`. They receive one
fully decoded value at a time while rows remain open. Callback errors stop further
decoding and close the result; values already consumed remain consumed if a later
decode or close fails. Use `rows.Read(report).All(ctx, db)` when the caller needs an all-or-error slice.

## Advisory validation lookups

`validation/database` accepts an ORM model query and one typed stored column:

```go
available := databasevalidation.Unique(db, Users.Query(), Users.Email)
active := databasevalidation.Exists(db, Users.Query().Where(orm.Eq(Users.Status, StatusActive)), Users.Key())
```

`orm.Lookup(Users.Query(), Users.Email)` is the underlying observation handle.
It preserves filters, global scopes, soft-delete visibility and stored codecs,
without hydrating models, retrieval hooks or implicit transactions. Nullable and
mutated columns accept their non-null stored value type. Batch observations use
SQL equality in groups of 64; empty lists perform no I/O. Ordered, paginated,
eager-loaded and locked sources cannot be used as complete lookup scopes.

`databasevalidation.Scoped` derives a scope at check time;
`databasevalidation.UniqueIgnoring` derives a typed key exclusion from a supplied
`validation.Slot`. Keep tenant predicates and derive exclusions from trusted route
or actor data. Errors never prove availability. These reads are advisory: database
constraints still govern writes. See [validation](../../docs/guides/validation.md#advisory-database-rules)
for composition and safe metadata exports.

### Shared extension loading

Declaration-based attachment, translation and metadata handles use the shared
external-slot loader in `internal/extensionslot`. Public handles retain concrete
owner, key and value types through direct method shells over private callback
state. Loading keeps per-slot parent batches, loaded-empty values, separate fetched
and attached budgets, and the caller's executor. Failed fetches do not attach an
incomplete batch tree.

`FoundryExtension` requires a validated query-family capability and accepts
concrete framework slot state. Capabilities never reach slot accessors or
application callbacks. Owners retain concrete ORM identity and scope declarations.

Bounded Explain execution and plan decoding also share querycore. The public
`orm.Plan`/`PlanNode` retain their methods and data contract;
their defining Go package is the internal shared owner.

## Consumer resource limits

Use the public constants in `orm` when bounding application requests or batches.
They refer to the compiler's shared limits; `expr` and `rows` use the same limits
and do not publish alternate spellings.

| Constants | What applications can bound |
| --- | --- |
| `MaxInsertRows`, `MaxParameters` | Rows in an insert/upsert and parameters in the entire statement; wide rows can require smaller batches. |
| `MaxPerModelWriteRows`, `MaxRelationWriteRows` | One atomic lifecycle batch or relation write. |
| `MaxIdentityBatch` | Keys supplied to an identity observation or extension scope. |
| `MaxChunkSize`, `DefaultChunkSize` | Explicit model chunks and the default closed batches for eager/observed iteration. |
| `MaxPageSize` | Requested page size. |
| `MaxCursorBytes`, `MaxCursorFields` | Encoded cursor size and ordered cursor-key fields. |
| `MaxMembershipValues` | Values in a membership predicate. |
| `MaxExpressionDepth`, `MaxExpressionNodes`, `MaxScalarSQLBytes` | Dynamic expression construction and computed scalar SQL size. |

These are upper bounds, not a promise that every combination is valid. Query
compilation still validates ownership, phases, ordering and the combined statement.
Independent CTE scopes share statement-wide compilation budgets. Ordinary bind
values count toward `MaxParameters`; they are not interpolated into SQL.

Plan-decoder budgets and lifecycle callback recursion guards remain internal
implementation bounds.


## Generated declaration functions

Application declarations use `//foundry:model`. This section describes functions
that generated code calls and that low-level ORM tests exercise. Direct use is
allowed in `_test.go`, this ORM package tree, generic-model builders and builders
with runtime-computed table names. Other non-test concrete constant-table models
must pass `foundry models check` using the directive.

| Generated call | Purpose |
| --- | --- |
| `orm.DefineGenerated`, `orm.TableOf` | Construct one checked table and bind its primary field once. |
| `orm.ColumnOf`, `TextOf`, `NumberOf`, `TimeOf`, `IntervalOf`, `IDOf`, `EnumOf`, `JSONOf`, `BytesOf`, `BoolOf` and nullable variants | Bind the stored family and its codec. |
| `orm.PasswordOf`, `NullablePasswordOf`, encrypted constructors | Retain sensitive/envelope semantics. |
| `orm.InputColumnOf`, `InputTextOf` and other input/nullable input constructors | Bind a concrete mutation input to its stored type. |
| `orm.CreatedAtOf`, `UpdatedAtOf`, `SoftDeleteOf`, `SoftDeletes` | Bind lifecycle roles and the exact declaration's deletion capability. |
| `orm.PrimaryOf`, `InputKeyOf`, `NumberKey`, `TextKey` | Derive permitted capabilities from the one primary key. |
| `orm.OneOf`, `ManyOf`, `ThroughOf`, `ValueOf`, `SlotOf` | Bind relation and external-store slots, without duplicating stored columns. |
| `orm.WithHooks`, `WithRetrievalHooks`, `WithGlobalScopes` | Attach the directive's typed factories. |
| `orm.NoTimestamps`, `NoSoftDeletes` | Apply explicit convention opt-outs. |
| `orm.IdentityOf` | Construct the identity reused by generated methods and extension adapters. |
| `orm.ModelFingerprint` | Check ordered field names and exact Foundry tags at declaration time. |

Row constructors under `orm/rows` remain handwritten projection APIs. Relationship
computations and external-store policies also remain handwritten.
