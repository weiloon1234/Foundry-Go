# Typed datatables and exports

<a id="agent-entry"></a>
## Agent entry

- Declare: [Public rows and columns](#recipe-declare-table)
- Authorize: [Current server authority](#recipe-authorize-table)
- Authorize by permission and scope: [Tables behind capabilities](#recipe-restricted-table)
- Register: [Standard routes and tickets](#recipe-table-routes)
- Select: [Joined and grouped tables](#recipe-join-group-tables)
- Filter by a Go rule: [Request filters](#recipe-request-filter)
- Filter: [Typed adapters](#recipe-table-filter-adapters), [Outer-joined text](#recipe-filter-outer-joined-text)
- Bind custom endpoints: [HTTP operation bindings](#recipe-table-operation-bindings)
- Export: [Bounded artifacts](#recipe-export-table)
- Test: [The SQL of a table](#recipe-compile-table-sql)
- Consume: [Generated table bindings](client-contracts.md#recipe-table-bindings)
- Declare SQL rows that are not tables: [Typed row schemas](model-projections.md#recipe-declare-rows)

## Overview

A datatable is its columns plus its base source. Each column names a row DTO
field, its label, the SQL expression it selects and the capabilities it offers
(sort, filter, search, export). `Spec.Source` returns only the unselected base
source, such as `rows.From(query)`, a join, or one of the four source functions
below. The table builds its SELECT list and row scan from the columns, so a table
has no separate `rows.Define` schema and no `rows.Select(…, rows.Map(…))` list.
The members, orders and totals tables below cover model, joined and grouped sources.

<a id="recipe-declare-table"></a>
## Declare one row and its columns

The application owns the models `Member` (with `ID`, `TenantID`, `Name`, `Nickname`, `State` and `Balance`) and `Order` (with `ID`, `TenantID`, `MemberID`, `Label` and `Amount`), their generated tables `MemberModels` and `OrderModels` and relations `MemberModelRelations` and `OrderModelRelations`, and `State`, a string-backed enum. It also owns `Operator`, the authenticated actor (with a `TenantID`); `Authority`, the value a table receives to authorize and build its source, which holds the current request's guard (`authority.subject(ctx)` returns the current `Operator`); `authorize`, the table's `Authorize` callback; the row DTOs and their generated `…JSON()` and `…Columns()` functions; and the label keys (`i18n.MessageKey` constants such as `MemberNameLabel`). `OrderScope` is the scope of the joined members-and-orders source declared under [Joined and grouped tables](#recipe-join-group-tables).

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `auth/token`, `clock`, `database`, `database/codec`, `database/orm`, `database/orm/expr`, `database/orm/rows`, `datatable`, `datatable/importer`, `decimal`, `http` as `foundryhttp`, `http/pagination`, `i18n`, `model`, `testkit/postgres`, `validation`, `value`. `Member`, `Order` and the other models, `Operator` and the row DTOs belong to the application.

Declare a row DTO:

<!-- compiled-source: tests/fixtures/consumer/reporting/models.go#datatable -->
```go
//foundry:dto role=row
type MemberRow struct {
	ID model.ID[Member] `json:"id"`
	// Display name selected for the member report.
	Name     string                 `json:"name"`
	Nickname value.Nullable[string] `json:"nickname"`
	State    State                  `json:"state"`
	Balance  decimal.Decimal        `json:"balance"`
}
```

`role=row` marks a DTO as a datatable row. The generator emits `MemberRowJSON()`,
which owns the wire graph, and `MemberRowColumns()`, which returns
`MemberRowColumnSet`: one typed `validation.Binding` per field. A binding carries
the JSON property name and a typed pointer to the field, so one binding gives the
wire name, the scan destination and the export reader. A row DTO is a response,
so it gets no `MemberRowValidationFields()`. `role=row` rejects `http=body` and
`http=both`, generic structs and embedded fields; declare every row field
directly. `foundry make dto Member --role row` writes the directive (see the
[tooling guide](developer-tooling-and-testing.md)). A DTO that
does not use the generator can build a binding by hand with
`validation.DefineBinding("name", func(r *Row) *string { return &r.Name })`.

A binding's name must equal the JSON property of the struct field its pointer
addresses. `datatable.Define` checks this and reports, for example,
`row field binding "email" addresses JSON property "username"`. Use
`validation.BindingName(w.Name)` to refer to a column by its wire name, for
example in `DefaultSort`.

SQL projections do not become public DTOs implicitly. Persistence models,
persistence tags and unsupported custom codecs remain rejected at DTO
boundaries. Use JSON tags for public property names.

For direct model columns, use the short-name constructors directly in `Spec.Columns`:

- Non-null: `datatable.Text`, `datatable.Number`, `datatable.Time`, `datatable.Enum`, `datatable.Bool`
- Nullable: `datatable.NullableText`, `datatable.NullableNumber`, `datatable.NullableTime`, `datatable.NullableEnum`

Each constructor takes a row binding, a label and the model column. It selects
that column, and it enables sorting, filtering, export, and (for `Text` and
`NullableText`) search by default. Pass `datatable.ColumnFeature` opt-out flags
(`datatable.NoSort`, `datatable.NoFilter`, `datatable.NoSearch`,
`datatable.NoExport`) to disable individual defaults.

Every row field must be bound once, whether or not it is displayed. A field that
the query selects but the table does not show, such as the primary key, is
declared with `datatable.Hidden(w.ID, MemberModels.Key())` for a model column, or
`datatable.HiddenSelected(w.LotID, selected)` for a joined or computed
expression. `HiddenSelected` accepts only the `ScanWith` option. A hidden field
is not part of the table's column metadata and does not count against
`MaxColumns`; a table must display at least one column.

For joined, computed, aggregate or custom-codec columns, use the general form
`datatable.Column(wire.Name, label, selected, options...)`. `selected` is the
`expr.Selected` value the column reads (for example
`expr.AsSelected(expr.Row(expr.At(order, OrderModels.Amount)))`). `Column` enables
only the capabilities its options name. Supply functional options
`datatable.SortBy(expression)`, `datatable.FilterBy(source)`,
`datatable.Searchable(rowExpression)` and
`datatable.ExportAs(selectedExpression, cell)` only for supported capabilities.
`Searchable` also needs a `FilterBy` on the same column whose source offers
`contains` or `icontains`; `Define` rejects the table without one.
`Column` infers its scope, row and value types from the binding and the selected
expression; mismatched scopes and values fail compilation. `ColumnOption[Source, Value]`
retains both the table scope and DTO field type. `Searchable` infers its types
from the row expression, and `ExportAs` uses a selected expression, such as
`expr.AsSelected(name)` or `expr.AsSelected(count)`. These expressions supply
types only; exports format the DTO field value.
The table checks each column against a scalar property in the
row's existing JSON graph, including enum cases, widths, nullability and formats.
Arrays, objects and dynamic fields cannot be scalar table columns.

`datatable.ScanWith[S](orm.Codec(codec))` replaces the SQL scan codec of a
`Column`, `DynamicColumn` or `HiddenSelected` field, for an expression whose
database type needs a custom codec. Only the scan codec is replaced: the selected
column's own declaration error and enum check still apply.

Labels use `i18n.MessageKey`, independent of the locale. Keys use the shared
semantic identifier grammar; constructing a key does not prove catalog
membership. The manager borrows a locale catalog and heading resolver for exports.
The [localization guide](localization.md) covers UI catalogs, enum label
declarations (`//foundry:enum labels=…`) and locale resolution. Clients consume
the [generated enum metadata](client-contracts.md#recipe-table-bindings); keep
unknown received values distinct from the declared choices.

The tables below authorize through application code. Declare the policy and its
domain decision (`Access`, `canReport`), the `Authority` value a table receives
(private fields, no JSON contract), its `subject` method that returns the current
actor, and the `authorize` function that becomes `Spec.Authorize`:

<!-- compiled-source: tests/fixtures/consumer/reporting/authority.go#table-authority -->
```go
// Access is registered with the same auth registry as the interactive guard.
// Queued execution reloads the actor and reuses this domain decision below.
var Access = auth.DefinePolicy("reports.access", canReport)

func canReport(_ context.Context, operator Operator, action datatable.Action) (bool, error) {
	return operator.Active && operator.CanView && (action != datatable.ExportAction || operator.CanExport), nil
}

// Authority is trusted server context. Its fields are private, and it has no
// JSON contract. Transport requests contain filters, never authority or roles.
type Authority struct {
	guard    value.Optional[auth.Guard[Operator]]
	actor    Operator
	resolved bool
}

func (a Authority) subject(ctx context.Context) (Operator, error) {
	if guard, present := a.guard.Get(); present {
		return guard.Require(ctx)
	}
	if !a.resolved {
		return Operator{}, auth.Unauthenticated
	}
	return a.actor, nil
}

func authorize(ctx context.Context, authority Authority, action datatable.Action) error {
	if guard, present := authority.guard.Get(); present {
		return Access.Authorize(ctx, guard, action)
	}
	actor, err := authority.subject(ctx)
	if err != nil {
		return err
	}
	allowed, err := canReport(ctx, actor, action)
	if err != nil {
		return err
	}
	if !allowed {
		return auth.Forbidden
	}
	return nil
}
```

This table combines computed text, enum, nullable and exact decimal columns, a
relation filter, stable ordering and a tenant-scoped base source. A
[handwritten `rows.Define` schema](model-projections.md#recipe-declare-rows)
is for SQL results that are not tables; a datatable does not use one:

<!-- compiled-source: tests/fixtures/consumer/reporting/members.go#member-table -->
```go
var Members = datatable.Define(memberSpec())

func memberSpec() datatable.Spec[Member, MemberRow, Authority] {
	fields, wire := MemberModels, MemberRowColumns()
	text := foundryhttp.StringQuery[string]()
	state := foundryhttp.EnumQuery[State, *State](Active.EnumDescriptor())
	amount := foundryhttp.TextQuery[decimal.Decimal, *decimal.Decimal]()
	name := expr.Trim(expr.Value(fields.Name))
	id := expr.Row(expr.Value(fields.ID))
	return datatable.Spec[Member, MemberRow, Authority]{
		ID: "reports.members", Row: MemberRowJSON(), Exports: true,
		Columns: []datatable.ColumnRegistration[Member, MemberRow]{
			datatable.Column(wire.ID, MemberIDLabel, expr.AsSelected(id), datatable.SortBy(expr.AsSelected(id)), datatable.ExportAs(expr.AsSelected(id), datatable.ScalarCell(foundryhttp.ModelIDQuery[Member]()))),
			datatable.Column(wire.Name, MemberNameLabel, expr.AsSelected(name), datatable.SortBy(expr.AsSelected(name)), datatable.FilterBy(datatable.Where(text, expr.TextFilter(name))), datatable.Searchable(name), datatable.ExportAs(expr.AsSelected(name), datatable.ScalarCell(text))),
			datatable.NullableText(wire.Nickname, NicknameLabel, fields.Nickname, datatable.NoSearch),
			datatable.Enum(wire.State, StateLabel, fields.State, state, datatable.NoSort),
			datatable.Number(wire.Balance, BalanceLabel, fields.Balance, amount),
		},
		Filters: []datatable.FilterRegistration[Member]{
			datatable.DefineFilter("orderLabel", OrderLabel, datatable.Related(datatable.Where(text, expr.TextFilter(expr.TextRow(OrderModels.Label))), func(predicate expr.Predicate[Order]) expr.Predicate[Member] {
				return expr.Has(MemberModelRelations.Orders, predicate)
			})),
		},
		DefaultSort: []datatable.Sort{{Column: validation.BindingName(wire.Name), Direction: datatable.Ascending}},
		Stable:      []expr.ProjectionOrder[Member]{expr.Asc(expr.Value(fields.ID))},
		Authorize:   authorize,
		Source: func(ctx context.Context, authority Authority) (rows.SelectionSource[Member], error) {
			actor, err := authority.subject(ctx)
			if err != nil {
				return nil, err
			}
			return rows.From(MemberModels.Query().Where(orm.Eq(fields.TenantID, actor.TenantID))), nil
		},
	}
}
```

Regenerate the row DTO output after a DTO change, since it owns both the JSON
descriptor and the column bindings. A change to a column's SQL expression or to
the source alone needs no generation. Re-export client contracts after public
table metadata or route changes; see [export ownership](client-contracts.md#recipe-export-contracts).

<a id="recipe-authorize-table"></a>
## Authorization and server scope

`datatable.Spec[S, R, A]` fixes the SQL scope, response type and trusted server
authority. `Authorize(ctx, authority, action)` and `Source(ctx, authority)` are
mandatory. Actions distinguish query, export and inspection. Public/system
reports still declare an explicit authorization callback.

The source supplies mandatory tenant, visibility and soft-delete restrictions.
Client predicates are added outside that scope. List, count and export all use
the same preparation and source pipeline. A request cannot replace the scope or
select arbitrary SQL names. Invalid names, operators and scalar values fail
before execution. Authorization runs before source construction, locale/heading
callbacks, temporary files and database work.

When a table needs [capabilities](access-scopes.md#recipe-capabilities), declare it with
[`datatable.Restrict`](#recipe-restricted-table), which derives the authorization callback
and the route rules from them. You then need no `Authorize`, `ReadAccess` or
`ExportAccess`; what this section says about the source and about registration holds for
both.

An interactive service can pass an `auth.Guard[M]` and invoke a registered typed
policy in its authorization callback. The application's private `Authority`
supports both authenticated requests and freshly resolved job actors. It shares the domain
permission decision and never accepts roles or authority in request JSON.

Retain the current request guard in authority, including after ticket redemption.
Do not snapshot the redeemed actor for deferred row loading:

<!-- compiled-source: tests/fixtures/consumer/reporting/authority.go#current-table-authority -->
```go
func FromGuard(guard auth.Guard[Operator]) Authority {
	return Authority{guard: value.Set(guard)}
}
```

Declare route access requirements as data and pass each as an `http.AccessRule` to
`ReadAccess` and `ExportAccess`. `datatable.Routes` requires `ReadAccess`, and an
exportable table also requires `ExportAccess`, so a table is never open by
omission: a table every authenticated actor may use writes
`datatable.ReadAccess(config.Guard.AnyActor())`. The query, export ticket and download routes
are framework-owned reads, so a rule that names only permissions registers on a token guard.
`ExportAccess` is a trailing argument
rather than a required one only because exportability is a property of the table (its
`Exports` setting), which the compiler cannot see: `Routes` refuses an exportable table
without exactly one `ExportAccess`, naming the table; a table that does not export
accepts at most one rule and ignores it, because it registers no export route. Do not invoke authorization with a
synthetic actor to discover capabilities. Table authorization still runs on every
rule. The app owns any wrapper that shares these declarations with its domain
policy. Leaving out `ReadAccess` says `not enough arguments in call to datatable.Routes`
and lists `datatable.ReadOption[M]` among the wanted arguments.

For [alternative route guards](authentication.md#recipe-any-of-guards), keep
separate typed read and export capability lists in the application's table
wrapper. Derive one `http.AllOf(http.Scopes(scopes), http.Permissions(permission))`
from each existing capability declaration, then pass the resulting
`[]http.GuardAlternative[Actor]` to `datatable.ReadAccess(http.AnyOf(read...))` and
`datatable.ExportAccess(http.AnyOf(export...))`. A single-capability table uses one
branch. Snapshot the capability lists and use the same declarations in the table
policy; do not copy names into a second route permission map.

An editorial read list can contain write and approve capabilities. Export keeps
its independently approved capability list; it never inherits read access.
An empty `AnyOf` is refused when the routes register. Keep export-disabled as an
explicit table setting, not an empty `AnyOf`.

Export alternatives run at both ticket issuance and ticket-authenticated download.
Redemption rechecks current permissions and credential scope ceilings. The issuing
branch is not saved as an authorization grant. `Spec.Authorize`, tenant constraints
and scoped source construction continue to run after route admission. The
framework does not infer equality between arbitrary application policy callbacks.

Register each declaration once in the manager used by the routes:

<!-- compiled-source: tests/fixtures/consumer/reporting/http.go#register-tables -->
```go
func New(dependencies datatable.Dependencies, config datatable.Config) (*datatable.Manager, error) {
	return datatable.New(dependencies, config, Members.Registration(), NumericLevels.Registration(), Orders.Registration(), Totals.Registration())
}
```

Managers require the exact registered table declaration. A second declaration
with the same ID cannot substitute a different authorization callback. Registry
construction rejects duplicate IDs. `Table.Description()` is trusted assembly
metadata; use `Inspect(ctx, manager, authority)` when exposing it to clients.

<a id="recipe-table-routes"></a>
## Register the standard table routes

Use `datatable.Routes` to register a table's query, ticket-export and download
routes in one call. The parent scope stays application-owned. The helper uses
explicit Part A bindings, so generated clients derive their table operations
from the registered endpoints. `NumericLevels` is a table declared with `datatable.Define`, `group` the scope the routes live under, `config` the route configuration built next, and `read` and `export` the access rules for read and export access:

<!-- compiled-source: tests/fixtures/consumer/reporting/table_routes.go#datatable-7 -->
```go
// NumericLevelRoutes uses framework-owned query, ticket and download contracts.
// The caller supplies current authority and token-owned tickets.
func NumericLevelRoutes(group foundryhttp.Scope, config datatable.RoutesConfig[Operator, Authority], read, export foundryhttp.AccessRule[Operator]) ([]foundryhttp.RouteRegistration, error) {
	return datatable.Routes(group, NumericLevels, config,
		datatable.ReadAccess(read),
		datatable.ExportAccess(export),
	)
}
```

Build one configuration per route group and reuse it for the group's tables. `Operator` and `Authority` are the application's actor and authority types, `FromGuard(guard)` builds an `Authority` that retains the current guard, and `tokens` is the `*token.Tokens` of the operator model (framework imports also include `auth/token`, `clock` and `model`):

<!-- compiled-source: tests/fixtures/consumer/reports/datatable_routes.go#table-routes-config -->
```go
func TableRoutesConfig(manager *datatable.Manager, guard foundryhttp.GuardBinding[Operator], tokens *token.Tokens[Operator, model.ID[Operator]], clock clock.Clock, quota foundryhttp.Middleware) datatable.RoutesConfig[Operator, Authority] {
	return datatable.RoutesConfig[Operator, Authority]{
		Manager: manager,
		Guard:   guard,
		Authority: func(context.Context, Operator) (Authority, error) {
			return FromGuard(guard.Guard()), nil
		},
		Tickets: datatable.TokenTickets(tokens),
		Clock:   clock,
		Quota:   quota,
	}
}
```

The authority callback retains the route binding's guard. The guard resolves
the actor through the current request scope when authorization or loading runs.

Supply `RoutesConfig[M, A]` with the manager, concrete `GuardBinding[M]` and an
`Authority(context.Context, M) (A, error)` callback. Route guards use `M`; queries
and exports use `A`. When `A` is `auth.Guard[M]` itself, leave `Authority` out: the
table receives the guard of the binding. Build the read and export access rules from your application's
permission and credential-scope declarations. `ReadAccess` is required and
`ExportAccess` may appear once; each rule is an immutable snapshot. Table
authorization still runs for every query and export.

Exportable tables also require `Clock`, `Quota` and `Tickets[M]`. Construct tickets
from the same model's token binding. Registration rejects disabled tickets or a
redeemer whose source differs from the route guard.

See the [compiled token-ticket adapter](tokens.md#websocket-handshake-tickets).

Query-only tables need no ticket, clock or quota configuration. The framework owns
redemption and the fresh authentication scope, including deferred row loading.

For table ID `reports.numeric_levels`, the helper registers these paths below
your scope. The normal declared status is 200; downloads also support 206
(partial content) and 304 (not modified):

| Method | Suffix | Request | Response |
| --- | --- | --- | --- |
| POST | `/reports.numeric_levels` | `Request` | Canonical numbered page |
| POST | `/reports.numeric_levels/export` | `ExportRequest` | `ExportTicket` |
| GET | `/reports.numeric_levels/download` | `DownloadQuery` | CSV or XLSX file |

Route IDs append the table ID and `.query`, `.export` or `.download` to the scope
ID. Issuance alone receives `CredentialRequests()` and your quota middleware.
It requires secure transport, authorizes the table, validates the bounded request,
and encodes the download URL before issuing a ticket. It checks the URL again with
the issued secret; final rejection can leave an unused expiring ticket.

The download uses `TicketAuthenticated` and enforces the same `ExportAccess`
options as issuance. Its concrete actor passes through `Authority(ctx, actor)`.
It decodes the request, resolves the optional locale and calls
`Table.Download`, which authorizes again when the file opens. Set `WithLocale`
when your authority carries language into deferred row loading. Omitted locale
uses the download request's negotiated language. The route deadline comes from
`Manager.DownloadTimeout()` and covers generation and transfer. HTTP owns file
closure. Filenames use the table ID and the injected clock's UTC timestamp.

The framework generates `ExportRequestJSON`, `ExportRequestValidationFields`,
`DownloadQueryDescriptor` and `ExportTicketJSON` from its transport declarations.
The format field carries no application translation key; keep visual labels in
your UI. For other wire shapes, use the [endpoint constructors and binders](#declare-http-operation-bindings).

Open the issued URL directly. Never append a bearer token or copy the ticket
into an application query DTO. The single-use ticket is bound to the sign-in and
uses the token service's ticket lifetime.

A page shows date-times in the browser's time zone, and its date filters use that
zone too. Send the same zone as the optional `time_zone` of `ExportRequest`, an
IANA name or an offset, so that the date-time cells of the XLSX file show the same
times as the page. A CSV file keeps the codec text, whatever the zone. The route
refuses an unknown zone with a 422 at `/body/time_zone`. Omitted, the file uses
`Config.TimeZone`.

`DownloadQuery` contains format, request, optional locale and optional time zone. The ticket is a
server-issued credential consumed before typed decoding. Follow the
[ticket-route security notes](authentication.md#ticket-authenticated-routes): use
HTTPS, redact query credentials and obtain a fresh ticket for retries and ranges.


<a id="recipe-restricted-table"></a>
## Put a table behind capabilities

`datatable.Restrict(spec, read, export...)` declares a table together with the
[capabilities](access-scopes.md#recipe-capabilities) it needs. `LevelsRead` and
`LevelsExport` are capabilities of the application, and `restrictedLevelSpec()` returns
the table's `datatable.Spec`:

<!-- compiled-source: tests/fixtures/consumer/reporting/restricted_levels.go#restricted-table -->
```go
var RestrictedLevels = datatable.Restrict(restrictedLevelSpec(), LevelsRead, LevelsExport)

func RestrictedLevelRoutes(group foundryhttp.Scope, config datatable.RoutesConfig[Operator, auth.Guard[Operator]]) ([]foundryhttp.RouteRegistration, error) {
	return RestrictedLevels.Routes(group, config)
}
```

Reading needs the first capability. Exporting needs the first and every later one. Each
step asks for the permission and the scope of the same capabilities: the rules of the
query, export and download routes, the query itself, the export ticket, and the generation
of the file. An actor who loses a capability after the ticket was issued gets a 403 and no
file.

The authority of the table is `auth.Guard[M]`, the guard of the current request. The
source reads the actor from it:

<!-- compiled-source: tests/fixtures/consumer/reporting/restricted_levels.go#restricted-source -->
```go
Source: func(ctx context.Context, guard auth.Guard[Operator]) (rows.SelectionSource[Member], error) {
	operator, err := guard.Require(ctx)
	if err != nil {
		return nil, err
	}
	return rows.From(MemberModels.Query().Where(orm.Eq(MemberModels.TenantID, operator.TenantID))), nil
},
```

Leave `Authorize` and `RoutesConfig.Authority` out. Set `Authorize` only for a rule beyond
the capabilities; it runs after them and can only refuse more. `Restricted.Routes`
registers the routes that `datatable.Routes` registers with the equal rules, so clients and
documents name the same scopes and permissions. A `Restricted` embeds its `Table`:
`Registration`, `Query` and `Export` are called on it directly, and a function that takes a
`datatable.Table` receives the `Table` field.

A table with `Exports` and no export capability is refused, and so is an export capability
on a table without `Exports`. The error names the table and is returned by
`datatable.New`. When everyone who may read may also export, name the read capability twice:
`datatable.Restrict(spec, policies.UsersRead, policies.UsersRead)`.

Use `datatable.Define` with `datatable.Routes` for everything else: a table that every
signed-in actor may read (`ReadAccess(config.Guard.AnyActor())`), a table behind a session
guard, whose credentials carry no scopes, alternatives with `http.AnyOf`, an authority that
carries more than the guard, such as a locale for `WithLocale`, and a table that an
[export job](#http-jobs-and-lifecycle) reads, because a job has no credential whose scopes
could be checked.

<a id="recipe-request-filter"></a>
## Filter by a rule SQL cannot express

Agent entry: use `Spec.RequestFilters` when an application rule needs Go and
database reads to decide which rows match. Prefer an ordinary column filter or
`Spec.Filters` when SQL can express the rule.

The reporting consumer accepts its application rule as a typed Go function,
reads tenant-scoped candidates, and returns an `In` predicate over matching IDs.
The rule runs over every candidate row in Go, so bound what it reads and refuse
overflow instead of silently truncating matches. The rule judges time with the
application clock, which `database.ClockOf` reads from the resolver's executor.

<!-- compiled-source: tests/fixtures/consumer/reporting/request_filter.go#request-filter -->
```go
const maxCandidates = 1000

//foundry:message key=reports.too_many_members
type TooManyMembers struct {
	Limit int32 `json:"limit"`
}

// rule is the application's Go decision over one stored member at one time.
func membersByRule(rule func(Member, time.Time) bool) datatable.Table[Member, MemberRow, Authority] {
	spec := memberSpec()
	spec.RequestFilters = []datatable.RequestFilterRegistration[Member, Authority]{
		datatable.DefineRequestFilter("matchesRule", StateLabel, foundryhttp.BoolQuery[bool](),
			func(ctx context.Context, db database.Executor, authority Authority, wanted []bool) (expr.Predicate[Member], error) {
				actor, err := authority.subject(ctx)
				if err != nil {
					return expr.Predicate[Member]{}, err
				}
				source, err := database.ClockOf(db)
				if err != nil {
					return expr.Predicate[Member]{}, err
				}
				now := source.Now()
				candidates, err := orm.All(ctx, db, MemberModels.Query().
					Where(orm.Eq(MemberModels.TenantID, actor.TenantID)).Limit(maxCandidates+1))
				if err != nil {
					return expr.Predicate[Member]{}, err
				}
				if len(candidates) > maxCandidates {
					return expr.Predicate[Member]{}, datatable.FilterRefused(TooManyMembersMessage(), TooManyMembers{Limit: maxCandidates})
				}
				var ids []model.ID[Member]
				for _, member := range candidates {
					if err := ctx.Err(); err != nil {
						return expr.Predicate[Member]{}, err
					}
					if slices.Contains(wanted, rule(member, now)) {
						ids = append(ids, member.ID)
					}
				}
				return expr.CompareFilter(expr.Value(MemberModels.ID)).In(ids...), nil
			}),
	}
	return datatable.Define(spec)
}
```

The resolver receives the operation context, its database transaction, trusted
authority and parsed wanted values. It runs after authorization and source
construction, once per occurrence, in the same read-only repeatable-read snapshot
as the count/page or export rows. Honor cancellation while evaluating the rule.
At most **4 request-filter occurrences** are permitted, including nested groups,
because each occurrence can query the database.

Return `datatable.FilterRefused(message, args)` when the client must narrow its
request. The response is 422 `validation_failed` with one issue: the code
`datatable.filter_refused`, the generated message in the request's locale, and the
filter's path in the request body, such as `/body/filters/0` or
`/body/filters/1/children/0`. Any other resolver error passes through unchanged
and keeps its HTTP classification; an unclassified one is a server error (500). An
export checks its filters when the file is opened, so the refusal answers the
download request, not the ticket request; its path starts with `/query/request`, the
parameter that carries the table request there. The path follows the operation, so a
handler that reads the request from elsewhere must map it. Go callers of the table receive
`*validation.Errors`.

Request filters support `eq`, `in`, `ne` and `not_in`. Return the predicate
“matches any wanted value”; the framework handles negation, including `not`
groups. Negation includes rows where the predicate is NULL. Zero or foreign
predicates fail. Scalar parsing and validation happen before authorization and
never call the resolver. Request filters appear as ordinary named WHERE filters
in the manifest, and in the generated client as `filters` of their `tables` entry. A
filter cannot share a name with a column.

One ORM `In` predicate permits at most **1,048,576 values**
(`querycore.MaxMembershipValues`); this is separate from the request limit of
100 scalar values per filter. Bound candidate reads well below that ceiling.
`Compile` refuses requests that use a request filter and names the filter;
other requests for the table still compile. `Download` validates without
resolving, and each open resolves again.

<a id="recipe-table-filter-adapters"></a>
## Select expressions and filter adapters

`Spec.Source` returns the base `rows.SelectionSource[S]`, before any selection.
The row DTO is marked `role=row` and its generated `…Columns()` bindings name the
columns. Each column declares the expression it
selects, so there is no `rows.Define` schema or `rows.Select` mapping list. The
[model directives](../../tests/fixtures/consumer/reporting/models.go)
use primary key roles and `role=soft-delete` to retain declaration roles; the
[row DTOs](../../tests/fixtures/consumer/reporting/models.go) retain exact field
types. Generated DTO output owns wire metadata and column bindings.

Use `expr.AsSelected(expr.Row(expr.Value(Users.Name)))` in `datatable.SortBy`, `expr.AsSelected` on an enum or comparison row
adapter (such as `expr.AsSelected(expr.CompareRow(expr.Value(Users.State)))`),
or `expr.AsSelected` on a computed or aggregate expression. `Stable` is `[]expr.ProjectionOrder[S]`,
accepting the short `expr.Asc(expr.Value(table.Key()))` spelling for a unique final key.
Filters can be column filters, named SQL filters in `Spec.Filters`, or
[request filters](#recipe-request-filter) in `Spec.RequestFilters`.
SQL filters wrap row expressions in typed filter adapters:

| Operand | Filter adapter |
| --- | --- |
| Required text | `expr.TextFilter(expr.TextRow(Users.Name))` |
| Nullable text | `expr.NullableTextFilter(expr.TextNullableRow(Users.Nickname))` |
| Required number | `expr.OrderFilter(expr.OrderRow(expr.Value(Users.Age)))` |
| Nullable number | `expr.NullableOrderFilter(expr.OrderNullableRow(expr.Value(Users.Score)))` |
| Enum or equality-only field | `expr.CompareFilter(expr.Value(Users.State))` |
| Nullable enum | `expr.NullableCompareFilter(expr.Value(Users.OptionalState))` |
| Computed boolean | `expr.CompareFilter(expr.JSONContains(settings, wanted))` |
| Computed scalar with equality only | `expr.CompareFilter(expr.Length(name))` |
| Nullable computed value | `expr.NullableCompareFilter(matches)` |
| Joined text | `expr.TextFilter(expr.TextRowAt(memberScope, MemberModels.Name))` |
| Required ordered aggregate | `expr.OrderValueFilter(expr.Count[User]())` |
| Nullable ordered aggregate | `expr.NullableOrderValueFilter(expr.Sum(OrderModels.Amount))` |
| Equality-only aggregate | `expr.ValueFilter(expr.Exists[User]())` |
| Selected text | `expr.TextValueFilter(expr.TextValue(selectedName))` |

A nullable ordered field retains its nullable value type while the codec parses
only present scalar values:

<!-- compiled-source: tests/fixtures/consumer/reports/datatable_filters.go#nullable-ordered-filter -->
```go
func MeasurementScoreFilter() datatable.FilterSource[models.Measurement, value.Nullable[float64]] {
	score := expr.OrderNullableRow(expr.Value(models.Measurements.Score))
	return datatable.NullableWhere(foundryhttp.FloatQuery[float64](), expr.NullableOrderFilter(score))
}
```

`CompareFilter` accepts any `expr.RowValue[S, V]`, including columns and computed
values. Use it with `datatable.Where(codec, expr.CompareFilter(row))` for equality
and membership without ordering or text operators. `NullableCompareFilter` accepts
`expr.RowValue[S, value.Nullable[V]]`; pair it with `datatable.NullableWhere` and a
codec for present `V` values. It also supplies SQL null tests. Both adapters retain
the exact scope and value type. Selected values and aggregates cannot enter these
row filters.

`Related` maps `expr.Predicate[Child]` to `expr.Predicate[Parent]`, normally
with `expr.Has(ParentLinks.Children, predicate)`. `expr.ModelPredicate`
adapts an existing `orm.Predicate`. Use `rows.GroupSource` and `rows.HavingSource`
in `Source` for grouped reports, and `datatable.Column` with an aggregate
`expr.AsSelected` for aggregate columns. Text adapters validate the actual
column capability, including when the field is embedded or aliased. A model's enum
column does not pass that check, and `datatable.Enum` and `datatable.NullableEnum`
columns have no ordered or pattern operators; LIKE still requires `AllowLike()`.

OR and NOT reject a mix of WHERE and HAVING filters, and nullable negation includes
SQL NULL. Queries and exports run in read-only repeatable-read transactions.
Exports call `rows.EachRead` with the bounded lookahead limit and never
collect all rows in memory.

<a id="recipe-join-group-tables"></a>
## Join and group table sources

Joined tables retain both typed scopes. Their stable key identifies a result row.
`Source` returns the join, or the join narrowed by `rows.WhereSource`; each joined
column is a `datatable.Column` or `datatable.HiddenSelected` over an
`expr.At(scope, column)` expression:

<!-- compiled-source: tests/fixtures/consumer/reporting/orders.go#joined-table -->
```go
type memberSide struct{}
type orderSide struct{}
type OrderScope = rows.Inner[rows.Alias[memberSide, Member], rows.Alias[orderSide, Order]]

// orderJoin joins members to their orders and returns the joined source with a
// scope for each side.
func orderJoin() (rows.SelectionSource[OrderScope], expr.Scope[OrderScope, Member], expr.Scope[OrderScope, Order]) {
	members := rows.As[memberSide](MemberModels.Query(), "members")
	orders := rows.As[orderSide](OrderModels.Query(), "orders")
	m, o := rows.Scope(members), rows.Scope(orders)
	joined := rows.InnerJoin(members, orders, rows.On(expr.At(m, MemberModels.ID), expr.At(o, OrderModels.MemberID)))
	return joined, rows.LeftScope(joined, m), rows.RightScope(joined, o)
}

func orderSpec() datatable.Spec[OrderScope, OrderRow, Authority] {
	joined, member, order := orderJoin()
	wire := OrderRowColumns()
	text := foundryhttp.StringQuery[string]()
	amount := foundryhttp.TextQuery[decimal.Decimal, *decimal.Decimal]()
	memberName := expr.TextRowAt(member, MemberModels.Name)
	orderLabel := expr.TextRowAt(order, OrderModels.Label)
	id := expr.Row(expr.At(order, OrderModels.ID))
	orderAmount := expr.OrderRow(expr.At(order, OrderModels.Amount))
	return datatable.Spec[OrderScope, OrderRow, Authority]{
		ID: "reports.orders", Row: OrderRowJSON(), Exports: true,
		Columns: []datatable.ColumnRegistration[OrderScope, OrderRow]{
			datatable.Column(wire.ID, OrderIDLabel, expr.AsSelected(id), datatable.ExportAs(expr.AsSelected(id), datatable.ScalarCell(foundryhttp.ModelIDQuery[Order]()))),
			datatable.Column(wire.MemberName, MemberNameLabel, expr.AsSelected(memberName), datatable.SortBy(expr.AsSelected(expr.Row(memberName))), datatable.FilterBy(datatable.Where(text, expr.TextFilter(memberName))), datatable.Searchable(memberName), datatable.ExportAs(expr.AsSelected(memberName), datatable.ScalarCell(text))),
			datatable.Column(wire.Label, OrderLabel, expr.AsSelected(orderLabel), datatable.FilterBy(datatable.Where(text, expr.TextFilter(orderLabel))), datatable.Searchable(orderLabel), datatable.ExportAs(expr.AsSelected(orderLabel), datatable.ScalarCell(text))),
			datatable.Column(wire.Amount, AmountLabel, expr.AsSelected(orderAmount), datatable.SortBy(expr.AsSelected(orderAmount)), datatable.FilterBy(datatable.Where(amount, expr.OrderFilter(orderAmount))), datatable.ExportAs(expr.AsSelected(orderAmount), datatable.ScalarCell(amount))),
		},
		DefaultSort: []datatable.Sort{{Column: validation.BindingName(wire.MemberName), Direction: datatable.Ascending}},
		Stable:      []expr.ProjectionOrder[OrderScope]{expr.Asc(expr.At(order, OrderModels.ID))}, Authorize: authorize,
		Source: func(ctx context.Context, authority Authority) (rows.SelectionSource[OrderScope], error) {
			actor, err := authority.subject(ctx)
			if err != nil {
				return nil, err
			}
			return rows.WhereSource(joined, expr.Eq(expr.At(member, MemberModels.TenantID), actor.TenantID), expr.Eq(expr.At(order, OrderModels.TenantID), actor.TenantID)), nil
		},
	}
}
```

Grouped tables declare each aggregate as a `datatable.Column`, filter it with
`Having` or `NullableHaving`, return `rows.GroupSource` from `Source`, and use a
group key for stable ordering:

<!-- compiled-source: tests/fixtures/consumer/reporting/orders.go#grouped-table -->
```go
func totalSpec() datatable.Spec[Order, MemberTotal, Authority] {
	fields, wire := OrderModels, MemberTotalColumns()
	count, total := expr.Count[Order](), expr.Sum(fields.Amount)
	amount := foundryhttp.TextQuery[decimal.Decimal, *decimal.Decimal]()
	memberID := foundryhttp.ModelIDQuery[Member]()
	member := expr.CompareRow(expr.Value(fields.MemberID))
	return datatable.Spec[Order, MemberTotal, Authority]{
		ID: "reports.totals", Row: MemberTotalJSON(), Exports: true,
		Columns: []datatable.ColumnRegistration[Order, MemberTotal]{
			datatable.Column(wire.MemberID, MemberIDLabel, expr.AsSelected(member), datatable.FilterBy(datatable.Where(memberID, expr.CompareFilter(member))), datatable.ExportAs(expr.AsSelected(member), datatable.ScalarCell(memberID))),
			datatable.Column(wire.Count, CountLabel, expr.AsSelected(count), datatable.SortBy(expr.AsSelected(count)), datatable.FilterBy(datatable.Having(foundryhttp.IntegerQuery[int64](), expr.OrderValueFilter(count))), datatable.ExportAs(expr.AsSelected(count), datatable.ScalarCell(foundryhttp.IntegerQuery[int64]()))),
			datatable.Column(wire.Total, TotalLabel, expr.AsSelected(total), datatable.SortBy(expr.AsSelected(total)), datatable.FilterBy(datatable.NullableHaving(amount, expr.NullableOrderValueFilter(total))), datatable.ExportAs(expr.AsSelected(total), datatable.NullableCell(amount))),
		},
		DefaultSort: []datatable.Sort{{Column: validation.BindingName(wire.Total), Direction: datatable.Descending}},
		Stable:      []expr.ProjectionOrder[Order]{expr.Asc(expr.Value(fields.MemberID))}, Authorize: authorize,
		Source: func(ctx context.Context, authority Authority) (rows.SelectionSource[Order], error) {
			actor, err := authority.subject(ctx)
			if err != nil {
				return nil, err
			}
			source := OrderModels.Query().Where(orm.Eq(fields.TenantID, actor.TenantID), orm.Has(OrderModelRelations.Member, orm.Eq(MemberModels.TenantID, actor.TenantID)))
			return rows.GroupSource(rows.From(source), expr.Group(expr.Value(fields.MemberID))), nil
		},
	}
}
```

A `Source` can narrow its base with four functions from `database/orm/rows`.
Each takes the unselected source and returns a new one:

| Function | Adds |
| --- | --- |
| `rows.WhereSource(source, predicates...)` | scoped row predicates, such as a tenant restriction on a join |
| `rows.GroupSource(source, keys...)` | row-phase `GROUP BY` keys |
| `rows.HavingSource(source, predicates...)` | fixed `HAVING` predicates on a grouped source |
| `rows.DistinctSource(source)` | `SELECT DISTINCT` |

These fixed clauses are part of the table's scope. A client's own filters are
added outside them, and an outer `DISTINCT` source skips the manager's default
sort collation as described under [requests](#requests-filtering-and-deterministic-pages).
The joined and grouped examples above use `rows.WhereSource` and `rows.GroupSource`.
A table of distinct member names uses `rows.DistinctSource`:

<!-- compiled-source: tests/fixtures/consumer/reporting/examples_columns.go#distinct-table -->
```go
func memberNameSpec() datatable.Spec[Member, MemberNameRow, Authority] {
	w := MemberNameRowColumns()
	return datatable.Spec[Member, MemberNameRow, Authority]{
		ID: "reports.member_names", Row: MemberNameRowJSON(),
		Columns: []datatable.ColumnRegistration[Member, MemberNameRow]{
			datatable.Text(w.Name, DistinctNameLabel, MemberModels.Name),
		},
		Stable:    []expr.ProjectionOrder[Member]{expr.Asc(expr.Value(MemberModels.Name))},
		Authorize: authorize,
		Source: func(ctx context.Context, authority Authority) (rows.SelectionSource[Member], error) {
			actor, err := authority.subject(ctx)
			if err != nil {
				return nil, err
			}
			return rows.DistinctSource(rows.From(MemberModels.Query().Where(orm.Eq(MemberModels.TenantID, actor.TenantID)))), nil
		},
	}
}
```

<a id="recipe-filter-outer-joined-text"></a>
## Filter outer-joined text

Use `AtNullable` for a required column made nullable by an outer join, and
`AtNullableValue` for an already-nullable column. `TextNullableRowValue` preserves
text operations and NULL semantics in both cases:

<!-- compiled-source: tests/fixtures/consumer/reports/datatable_filters.go#outer-joined-text -->
```go
type referralAlias struct{}
type sponsorAlias struct{}
type ReferralScope = rows.Left[rows.Alias[referralAlias, models.User], rows.Alias[sponsorAlias, models.User]]

func ReferralTextFilters() (datatable.FilterSource[ReferralScope, value.Nullable[string]], datatable.FilterSource[ReferralScope, value.Nullable[string]]) {
	referrals := rows.As[referralAlias](models.Users.Query(), "referral")
	sponsors := rows.As[sponsorAlias](models.Users.Query(), "sponsor")
	joined := rows.LeftJoin(referrals, sponsors, rows.On(
		expr.At(rows.Scope(referrals), models.Users.IntroducerID),
		expr.At(rows.Scope(sponsors), models.Users.ID),
	))
	sponsor := rows.NullableRightScope(joined, rows.Scope(sponsors))
	text := foundryhttp.StringQuery[string]()
	email := expr.TextNullableRowValue(expr.AtNullable(sponsor, models.Users.Email))
	nickname := expr.TextNullableRowValue(expr.AtNullableValue(sponsor, models.Users.Nickname))
	return datatable.NullableWhere(text, expr.NullableTextFilter(email)),
		datatable.NullableWhere(text, expr.NullableTextFilter(nickname))
}
```

<a id="request-dependent-columns"></a>
## Request-dependent columns (advanced)

Most expressions are fixed when the table is declared. A few depend on the
request, such as a label in the caller's locale or an overdue flag computed from
the current time. Such a column uses a typed slot:

1. `slot := datatable.NewDynamicSlot[Scope, string]()` creates a slot for one
   value type.
2. `datatable.DynamicColumn(w.Category, label, slot, options...)` declares the
   column in `Spec.Columns`.
3. `Spec.Dynamic` binds the slot once with
   `datatable.BindDynamic(slot, func(ctx context.Context, authority A) expr.Selected[Scope, string] { … })`.

The slot, the column and the binding must share the same scope and value type.
This table shows the whole family on the joined orders source. `HiddenSelected`
selects the order's member key from the joined expression without displaying it,
`ScanWith` gives the name-length column an explicit scan codec, and the scope
column is a `DynamicColumn` whose value depends on the caller. Its `SortBy` is
the static member name:

<!-- compiled-source: tests/fixtures/consumer/reporting/examples_columns.go#dynamic-table -->
```go
func orderLineSpec() datatable.Spec[OrderScope, OrderLineRow, Authority] {
	joined, member, order := orderJoin()
	w := OrderLineRowColumns()
	memberName := expr.TextRowAt(member, MemberModels.Name)
	scope := datatable.NewDynamicSlot[OrderScope, string]()
	return datatable.Spec[OrderScope, OrderLineRow, Authority]{
		ID: "reports.order_lines", Row: OrderLineRowJSON(),
		Columns: []datatable.ColumnRegistration[OrderScope, OrderLineRow]{
			datatable.HiddenSelected(w.ID, expr.AsSelected(expr.Row(expr.At(order, OrderModels.ID)))),
			datatable.HiddenSelected(w.MemberID, expr.AsSelected(expr.Row(expr.At(order, OrderModels.MemberID)))),
			datatable.Column(w.MemberName, OrderLineMemberLabel, expr.AsSelected(memberName),
				datatable.SortBy(expr.AsSelected(memberName))),
			datatable.Column(w.NameLength, OrderLineLengthLabel, expr.LengthValue(expr.AsSelected(memberName)),
				datatable.ScanWith[OrderScope](orm.Codec(codec.Signed[int64]()))),
			datatable.DynamicColumn(w.Scope, OrderLineScopeLabel, scope,
				datatable.SortBy(expr.AsSelected(memberName))),
		},
		Dynamic: []datatable.DynamicBinding[OrderScope, Authority]{
			datatable.BindDynamic(scope, func(ctx context.Context, authority Authority) expr.Selected[OrderScope, string] {
				operator, err := authority.subject(ctx)
				if err != nil {
					// Authorize has already run and a builder cannot return an error:
					// an unresolved actor selects no tenant label.
					return expr.AsSelected(expr.Constant[OrderScope](codec.String[string](), ""))
				}
				return expr.AsSelected(expr.Constant[OrderScope](codec.String[string](), fmt.Sprintf("tenant-%d", operator.TenantID)))
			}),
		},
		Stable:    []expr.ProjectionOrder[OrderScope]{expr.Asc(expr.At(order, OrderModels.ID))},
		Authorize: authorize,
		Source: func(ctx context.Context, authority Authority) (rows.SelectionSource[OrderScope], error) {
			actor, err := authority.subject(ctx)
			if err != nil {
				return nil, err
			}
			return rows.WhereSource(joined, expr.Eq(expr.At(order, OrderModels.TenantID), actor.TenantID)), nil
		},
	}
}
```

The [test](../../tests/fixtures/consumer/reporting/examples_columns_test.go) checks
that `Validate` passes and, through `datatable.Compile`, that the statement
selects each of these columns.

`Define` checks that every slot used by a `DynamicColumn` is bound exactly once
and that no other binding exists, without calling any builder. The table calls
the builder once per query, count or export request, after authorization. A
wrong scope, value type or authority type fails compilation. A dynamic column's
`SortBy` is an explicit static expression, so a table can show a localized label
and sort by a stable code.

## Use an isolated test schema

The manager sets its configured schema as the transaction's search path on each
request. `postgres` is the framework's `testkit/postgres` package. With
`postgres.Isolate`, pass the test scope's schema in the manager configuration:

<!-- compiled-source: tests/fixtures/goway/migration/pilot_test.go#pilot-recipe-datatable-test -->
```go
func isolatedDatatableConfig(scope *postgres.Scope) datatable.Config {
	config := datatable.DefaultConfig()
	config.Schema = scope.Schema()
	return config
}
```

<a id="recipe-compile-table-sql"></a>
## Pin a table's SQL in a test

`datatable.Compile(ctx, table, config, subject, request)` returns the two
statements a `Query` request would run, as `datatable.Statements`: the `Rows` field,
the requested page in the requested and stable order, and the count field, the
unpaginated total without ordering. It takes the request through the real path:
request validation, the table's `Authorize`, `Source`, dynamic builders, filters,
search, sort and the column plan. A forbidden subject, an undeclared sort column
or a failing `Source` returns the same error `Query` would. Pass the `Config` the
`Manager` uses, because it sets the page bounds and the default text collation:
with a different `Config` the result is not what that `Manager` would run. It
needs no `Manager` and does not check that the table is registered with one.
The table's `Authorize`, `Source` and dynamic builders run, so their side effects
happen.

`datatable.Compile` does not open a database connection and executes nothing, so it needs
no PostgreSQL. It does not read rows, check that the tables exist, or run
exports. Authorization still applies, so the test needs a subject that the
table authorizes. The returned `orm.Statement` values expose `SQL()` and
`Arguments()`.

<!-- compiled-source: tests/fixtures/consumer/reporting/table_recipes.go#compile-table -->
```go
func CompileMemberSearch(ctx context.Context, authority Authority) (datatable.Statements, error) {
	return datatable.Compile(ctx, Members, datatable.DefaultConfig(), authority, datatable.Request{Search: "Ada"})
}
```

`Spec.Source` returns an unselected base source, and the table builds the SELECT
from its columns, so a test pins SQL with `datatable.Compile`. A DTO field's doc comment appears on its generated binding, so
hover and `go doc` on `MemberRowColumns().Name` show it.

## Requests, filtering and deterministic pages

Decode with `datatable.DecodeRequest(ctx, body)` or the generated
`datatable.RequestJSON()` transport contract. The bounded shared decoder rejects
unknown/duplicate JSON keys, invalid Unicode and wrong scalar representations.
For example:

```json
{
  "page": 1,
  "size": 20,
  "sort": [{"column": "name", "direction": "asc"}],
  "filters": [{"op": "between", "column": "balance", "values": ["1.25", "50"]}],
  "search": "Ada"
}
```

Rejected table request names, operators, values and bounds return an error matching
`http.BadRequest` and `fault.Invalid`. Return that error unchanged from a handler:
HTTP sends the existing localized `bad_request` response (400) without private
error text. The same classification applies to malformed `DecodeRequest` input
and invalid export format/presentation options. Decoding retains the underlying
`contract.DecodeError` and its owned issues for Go callers. A generated endpoint's
body decoder continues to provide its normal field paths in the public response;
table-specific rejections use the generic message.

Declaration/configuration faults, server source errors and output resource limits
remain internal failures; authorization, cancellation and capacity keep their
classifications. Never map every `fault.Invalid` to 400. See the
[authenticated query consumer](../../tests/fixtures/consumer/reporting/http.go).

Zero/omitted page and size default to 1 and 20. Other invalid values are rejected,
not clamped. Sort names and directions use the declaration allowlist; repeated
sort columns fail. Client sorts replace the default sort, then the table appends
its mandatory `Stable` orders. The author must supply a unique final key for the
actual result, including joined or grouped rows.

Set `application.Settings.Features.Reports.Config.TextCollation` once to choose
the order for every text column sort in that application's manager. For example,
`expr.CollationUnicode` uses language-neutral Unicode ordering, or
`expr.ICUCollation("en-US")` chooses English ordering. The config-file spelling is
`features.reports.config.text_collation`:

```toml
[features.reports.config]
text_collation = "und-x-icu"
```

The datatable module checks a configured collation during boot, using the report
schema's search path and `Config.Timeout` within the boot context. An unavailable
collation fails boot with `fault.Invalid`: "report text collation is not available
in the database". Direct managers should call `manager.CheckCollation(ctx)` before
serving requests. An empty setting performs no check; dynamic per-expression
`expr.Collate` names remain unchecked until execution.

For a native PostgreSQL enum stored through a custom codec, use `codec=statusCodec`
on the model field. Its package-local factory returns the exact stored codec,
marked with `WithoutCollation()`. This selects a plain column; do not add a text role.

The Go declaration cannot see the SQL type created by a migration. Mark native
enums and other non-collatable text-kind columns with `WithoutCollation()`;
nullable codecs and projection rebinding preserve that mark. Custom codecs with
`WithParameterType(codec.TypeText)` otherwise support collation by default.

The default is empty, preserving database ordering. The manager applies this
setting to requested column sorts, `DefaultSort`, and exports using each sort
expression's declared collation capability. Enum columns and other non-collatable
values are left unchanged even when their bound parameters use text. Numeric expressions remain numeric even
when the DTO encodes them as JSON strings. An explicit
`SortBy(expr.AsSelected(expr.Collate(name, expr.CollationC)))` takes precedence;
the manager does not wrap that value with its default. `Spec.Stable` orders remain
unchanged. There is no per-table override; use an explicit collation on the sort
expression when needed. A `Source` that returns `rows.DistinctSource(…)` skips the manager default for
requested sorts, `DefaultSort`, and exports: their orders must match the selected
expressions, and duplicate elimination remains unchanged. The report pipeline
does not automatically rebind these expressions into an outer derived-table scope.
Explicit collations retain the existing DISTINCT selection-matching requirement.
See [per-expression collation](scalar-calculations.md#per-expression-collation)
for supported names, validation and database availability.

The source must be unpaginated. `ReorderUnwindowed` replaces outer ordering and
rejects outer LIMIT/OFFSET and DISTINCT ON because they change result selection.
Materialize a DISTINCT ON result before reporting on its completed rows. Inner
windows and winner ordering remain intact. Ordinary DISTINCT stays intact.

Use `Where(codec, adapter)` or `Having(codec, adapter)` with the corresponding
row or selected filter adapter; nullable counterparts
retain the exact nullable column type while parsing non-null values with the
same codec. Available comparisons come from that typed expression. `Restrict`
narrows the operator allowlist. `Related` maps an explicitly declared child row
filter through a typed relation predicate. Extra filters need not be displayed
columns, but each needs a distinct declared name and a label.

The SQL pattern operator `like` is discovered for text sources but disabled
until the declaration calls `AllowLike()`, because a client-chosen pattern can
defeat indexes. Call it before `Restrict` when the restricted set includes
`like`; on a `Related` filter, enable it on the child source. In a pattern,
backslash escapes the next character, so a value ending in an unpaired backslash
is rejected.

Values are scalar text, including integers and decimals. Empty string remains a
string; SQL NULL uses `is_null`/`is_not_null`, without values. A search term or
filter value containing a NUL character is a bad request, and so is an unsigned
filter value above `math.MaxInt64` on an integer column. Boolean trees use `and`,
`or` and single-child `not`. AND may contain WHERE and HAVING filters;
mixed-phase OR/NOT fail because moving them between phases would change meaning.

Negation means "the condition is not true". `ne` and `not_in` on a nullable
column also match NULL rows, and `not` pushes its negation down to each
comparison, adding `IS NULL` for a nullable operand, so `not(note eq "memo")`
includes rows without a note. SQL `NOT` alone would silently drop them.
NULL tests negate exactly, and a double negation restores the original filter.

Global search ORs only declared searchable columns. It prefers `icontains` when
the source supports it, otherwise literal `contains`. PostgreSQL owns case
folding. `%`, `_` and `!` stay literal for these substring operators; `like`
permits SQL pattern syntax only when explicitly allowed. `Define` rejects a
table whose searchable columns span the WHERE and HAVING phases.

`table.Query(ctx, manager, authority, request)` returns `orm.PageResult[R]` using one
count and one row query in a read-only repeatable-read transaction. The count
query omits the table's ordering. `table.SimpleQuery(...)` returns
`orm.SimplePage[R]` from a single row query with one lookahead row and no
count; use it when a total is not needed. `table.Count(...)` applies the same
filters and authorization with one unordered count query. Pagination is
validated for all three; count represents the complete matching result. The
default `MaxOffset` of 10,000 rows (page 501 at 20 rows per page) bounds deep offset
scans; use filters or an export beyond it. Failed queries return no partial
page. Direct Go callers retain ownership of request slices until the operation
returns.

<a id="recipe-export-table"></a>
## Complete, bounded export artifacts

Enable exports in the spec. Direct column constructors export by default; on a
`datatable.Column`, add `datatable.ExportAs(selected, cell)` with a
`datatable.ScalarCell(codec)` or `datatable.NullableCell(codec)` cell. These reuse
the scalar codec for exact value formatting; NULL renders as an empty cell. A cell
formats only the field value: it receives neither the request context nor the
export's `Presentation`. Put custom display text in a concrete DTO field; adding
or replacing that field changes the DTO's JSON and column metadata. Locale
defaults to the catalog default; time zone defaults to `Config.TimeZone`,
inherited from the [application timezone](application-timezone.md) in configured
assembly or UTC for a direct manager. Explicit per-export `Presentation.TimeZone`
wins; the generated routes take it from the request's `time_zone`. The locale selects the headings. The time zone changes only XLSX date-time
cells; CSV keeps the codec text.

`manager` is the application's `*datatable.Manager`, and `authority` the current subject's authority:

<!-- compiled-source: tests/fixtures/consumer/reporting/table_recipes.go#datatable-2 -->
```go
func ExportTotals(ctx context.Context, manager *datatable.Manager, authority Authority) (*datatable.Artifact, error) {
	request := datatable.Request{Filters: []datatable.Filter{{Op: datatable.Greater, Column: "total", Values: []string{"10"}}}}
	return Totals.Export(ctx, manager, authority, request, datatable.ExportOptions{Format: datatable.CSV})
}
```

The caller owns the completed artifact and closes it (`defer artifact.Close()`). The manager streams query rows into that file.

Export validates page settings but exports **all matching rows**, bounded by
`MaxExportRows`. It streams one query into a private temporary file and returns
an artifact only after row decoding, formatting, CSV/ZIP finalization and seek
succeed. A lookahead row rejects oversized reports instead of silently truncating.
The filename is normalized as a display name and receives the selected extension.
It never controls a filesystem path or storage key.

Awkward cell text never fails an export. Invalid UTF-8 becomes U+FFFD. A cell
longer than `MaxCellBytes`, or an XLSX cell longer than the 32,767 UTF-16 units
a spreadsheet cell holds, is cut at a character boundary and ends with
`…[truncated]`. CSV carries control characters literally; XLSX stores C0
controls (other than tab and newline) and U+FFFE/U+FFFF with the OOXML `_xHHHH_`
escape. The formatted cells of one row are bounded by `MaxRowBytes` as a resource
limit: a row above it fails the export.

CSV uses standard delimiter/newline/quote escaping and prefixes potentially
interpreted formula text with an apostrophe: `=`, `+`, `-`, `@`, including after
leading Unicode whitespace, and leading tab/CR. This changes the literal CSV
value, including negative numeric text. Re-saving/re-importing CSV can change a
spreadsheet's interpretation; consumers must retain a safe import policy.
`ExportOptions.ByteOrderMark` prefixes CSV with a UTF-8 byte-order mark for
spreadsheet programs that otherwise guess a legacy encoding; XLSX rejects it.

XLSX uses one worksheet and a fixed style sheet. `ScalarCell`/`NullableCell`
columns become typed cells when exactly representable: integers with at most
15 significant digits (format `0`), decimals that round-trip through a
spreadsheet number, finite floats,
booleans, dates (`yyyy-mm-dd`) and date-times (`yyyy-mm-dd hh:mm:ss`) from
1900-03-01 to 9999-12-31. Date-times use the export's presentation time zone
and are truncated to milliseconds. Local date-times keep their wall time.
Longer integers, decimals that cannot round-trip, other dates, and enumerations stay
exact inline text. Formulas, macros, hyperlinks, external links and a growing
shared-string table are absent. XML escaping and OOXML literal-escape handling
preserve text and carriage returns. The ZIP has a fixed number of parts and
streams buffered worksheet rows. Both compressed file bytes and uncompressed XML
bytes are bounded; there is no workbook-sized memory buffer. These are resource
bounds, not a throughput guarantee.

Capacity has two levels. `MaxExports` bounds concurrent generation (query,
formatting and file writing); its slot is released as soon as the artifact is
complete, so a slow download or delivery never blocks other exports.
`MaxArtifacts` (at least `MaxExports`) bounds completed artifacts still open,
and so the temporary files on disk; each holds its slot until `Close`. When
either is exhausted, an export waits briefly and then fails with
`fault.Overloaded` (HTTP 503 with `Retry-After`). Close is serialized and
idempotent. Cancellation stops generation but does not abandon an executing
callback or open file; a completed artifact's reads end only at `Close` or
manager shutdown. Failed file removals remain manager-owned, prevent new exports,
and are retried by Close, the next export and manager shutdown. A failed export
never publishes a partial artifact. Retain the manager if shutdown reports a
cleanup failure so removal can be retried after the underlying filesystem issue
is repaired. A process that is killed leaves its export files in `TempDir`; the next
start of a datatable module with that directory removes those whose process is gone.
An export of a living process stays complete, because it reads through its open file,
also when a release without this cleanup created the file.

Defaults include 32 query operations, 2 concurrent export generations, 16
retained artifacts, one-minute query and ten-minute export timeouts, page size
at most 1000, offset at most 10,000, 50,000 export rows, 64 MiB file bytes and
256 MiB XML. Individual encoded rows are limited to 256 KiB and their page sum
to 4 MiB; exported rows bound their formatted cells by the same row limit.
Cells are limited to 64 KiB (at least 64 bytes) and XLSX cells to 32,767 UTF-16
units, with truncation as described above. A request's text is limited to
64 KiB; `DecodeRequest` and downloads also limit the encoded request to that,
while the query route bounds its body by the endpoint's body limit. Requests
allow 128 filter nodes, bounded nesting, 100 values per filter, 4096 bytes per
scalar/search and 8 requested sort fields. `DefaultConfig` is the runtime source
of these defaults; `Validate` checks custom limits before any I/O.

<a id="recipe-table-operation-bindings"></a>
## Declare HTTP operation bindings

Use `contract.TableID` for table identities. There is no `datatable.TableID` alias.
Declare each association at its endpoint. Framework imports from `github.com/weiloon1234/Foundry-Go`: `contract`, `datatable`, `http` as `foundryhttp`, `http/pagination`. A query endpoint:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/table_bindings.go#datatable-3 -->
```go
func tableQuery[S, R, A any](table datatable.Table[S, R, A], id foundryhttp.RouteID, path string) foundryhttp.RouteRegistration {
	idRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: id, Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath(path))
	endpoint := datatable.QueryEndpoint(table, idRoute, foundryhttp.EmptyQuery())

	return endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, datatable.Request]) (pagination.NumberedResponse[R], error) {
		return pagination.NumberedResponse[R]{Data: []R{}}, nil
	})
}
```

Inputs: `members`, `totals` and `orders` (the tables declared above with `datatable.Define`).

The application's ticket protocol is `TableExportRequest` (a `//foundry:dto http=body` with a `Format datatable.ExportFormat` and a `Request datatable.Request`), `TableExportResource` (its response, with a `URL`), `TableDownloadQuery` (a `//foundry:query` with `Ticket` and `Format`) and `TableFilePath` (a path with a `Key int64`); the functions `TableExportBody`, `TableExportResponse`, `TableExportRequestValidationFields`, `TableDownloadQueryDescriptor` and `TableFilePathDescriptor` are their generated descriptors. Ticket export, download and direct file export bindings:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/table_bindings.go#datatable-4 -->
```go
issueReportRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "issue.report", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/issue"))
issueReportEndpoint := foundryhttp.DefineEndpoint(issueReportRoute, foundryhttp.EmptyQuery(), TableExportBody(), TableExportResponse(201))
ticket := datatable.BindTicketExport(members, issueReportEndpoint, TableExportRequestValidationFields().Request)

filesOpenRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "files.open", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/file"))
download := datatable.DownloadEndpoint(members, filesOpenRoute, TableDownloadQueryDescriptor(), foundryhttp.DownloadResponse("text/csv"))

filesAggregateRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "files.aggregate", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/aggregate"))
aggregate := datatable.DownloadEndpoint(totals, filesAggregateRoute, foundryhttp.EmptyQuery(), foundryhttp.DownloadResponse("text/csv"))

reportsDirectRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.direct", Method: foundryhttp.GET, Access: foundryhttp.Public}, TableFilePathDescriptor())
reportsDirectEndpoint := foundryhttp.DefineEndpoint(reportsDirectRoute, TableDownloadQueryDescriptor(), foundryhttp.EmptyBody(), foundryhttp.DownloadResponse("text/csv"))
direct := datatable.BindFileExport(orders, reportsDirectEndpoint)
```

A query route can use any ID, such as `admin.inventory` or a scoped
`admin-tables.members.query`; its name does not identify the table. `QueryEndpoint` supplies `RequestJSON()` and the canonical
`pagination.NumberedResponse[R]` contract from the table's retained row descriptor.
The handler and HTTP guard retain their concrete types. The guard actor and table
authority need not be the same type.

Ticket exports keep the complete application body and response, including status.
The selected validation field must belong to that body and have type `Request`.
It must name a required, non-null, top-level JSON property. A ticket response can
use any declared JSON DTO. Direct file exports keep the complete endpoint request;
they do not require a bare table request body. Downloads require GET, no body,
and a file response. Export and download bindings require table export capability.

Register the table with the manager or registry used by manifest export. A table
has one query, one export, and one download slot across all routes; ticket and
file exports compete for the export slot. Missing slots are legal. The low-level
`http.TableOperation(binding)` endpoint option uses the same manifest validation.
Repeated options fail even when their values agree. Bindings describe association;
application handlers still own authorization and the work they execute.

See [generated table helpers](client-contracts.md#typed-datatable-descriptors) for
mapped generic access and operation-based client projection.

## HTTP, jobs and lifecycle

`table.Download(...)` freezes a validated request and returns the existing typed
HTTP download. The call itself does not authorize; every open of the download
runs export authorization and scoping. The HTTP file response owns the artifact,
ranges and cleanup. Its own file-response limits still apply. Generation and
transfer run under the request's single deadline, so declare the download route
with `http.Timeout(manager.DownloadTimeout())` instead of inheriting the
kernel's `RequestTimeout`. `Manager.DownloadTimeout()` is twice `ExportTimeout`
(20 minutes by default, at most `http.MaxRouteTimeout`); generation is
additionally bounded by `ExportTimeout`. When the request ends through its
deadline, a client disconnect or shutdown, generation stops and promptly
releases its export slot, read transaction and temporary file. Deliver very
large reports through a job. Exports read committed rows only, in their own
read-only snapshot. Each response carries the artifact's SHA-256 as a strong
`ETag` plus `Last-Modified`. Every open regenerates the report, so a Range
resume with `If-Range` receives the complete new file when a later run differs
instead of splicing two runs, and `If-None-Match` returns 304 for identical
content. See the
[consumer endpoint](../../tests/fixtures/consumer/reporting/http.go) and
[download guide](http-downloads.md).

`datatable.ExportHandler` adapts a table to an ordinary `jobs.Handler[P]`.
The resolver must reload current authority from a trusted queued reference; the
table then applies export authorization again. Delivery receives a completed
artifact, after its generation slot is released, and must finish reading before
returning. Its context retains the job's identity and the export deadline and
ends at manager shutdown; closing the same manager from delivery fails with a
cycle error. Cancellation cannot report success even if the delivery callback
returns nil. The handler closes the artifact on success, failure, panic and
Goexit. Jobs remain at-least-once; use the definition's
`CurrentID(ctx)` as an idempotent destination identity. The
[consumer declaration](../../tests/fixtures/consumer/reporting/export_job.go)
stores typed actor/request/presentation data, with no captured role claims.
Use the existing [jobs/outbox](jobs.md) path for durable transactional dispatch.

`datatable.Module` borrows database/locale dependencies and preserves their
lifetime until query and export-generation callbacks actually exit. Export
workers must depend on this module and shut down first. `Manager.Close(ctx)`
stops admission, cancels both operation groups and closes every completed
artifact that is still open: its reads report `fault.Closed` and its file is
removed. Completed artifacts use no borrowed dependency, so shutdown never
waits for their owners; the context bounds the caller's wait for callbacks.
Separate `DoneQueries` and `DoneExports` signals track query exit and export drain.
`DoneExports` closes after generation exits and artifact removal completes.
Self-shutdown from an active table callback or export delivery fails before either group is
partially canceled.

Contract export and its check mode refuse label keys missing from an enabled locale and its supported parents. See [contract label findings](developer-tooling-and-testing.md#contract-labels) for the fix.

`Registry.Descriptions()` contributes row/request schemas, labels, capability
allowlists and typed scalar metadata to the shared manifest. The [TypeScript emitter](client-contracts.md) consumes that shared manifest;
this package does not infer a second client schema.

## Importing CSV and XLSX

The `datatable/importer` package streams an uploaded table into a typed row
struct. Declare each heading once with its scalar codec and a typed assignment,
plus ordinary validation rules for the complete row. `MemberImport` is the
application's transport row (`Name`, `Nickname`, `State`, `Balance`), not a
persistence model. A member import declares:

<!-- compiled-source: tests/fixtures/consumer/reporting/member_import.go#datatable-5 -->
```go
func memberImports() importer.Definition[MemberImport] {
	text := foundryhttp.StringQuery[string]()
	name := validation.DefineField("name", func(row MemberImport) string { return row.Name })
	return importer.Define(importer.Spec[MemberImport]{
		Columns: []importer.Column[MemberImport]{
			importer.Field("Name", text, func(row *MemberImport, v string) { row.Name = v }),
			importer.NullableField("Nickname", text, func(row *MemberImport, v value.Nullable[string]) { row.Nickname = v }),
			importer.Field("State", foundryhttp.EnumQuery[State, *State](Active.EnumDescriptor()), func(row *MemberImport, v State) { row.State = v }),
			importer.Field("Balance", foundryhttp.TextQuery[decimal.Decimal, *decimal.Decimal](), func(row *MemberImport, v decimal.Decimal) { row.Balance = v }),
		},
		Rules: []validation.Rule[MemberImport]{validation.Rules(name, validation.NonBlank[string](), validation.MaxLength[string](80))},
	})
}
```

Process each bounded chunk in the handler without collecting the whole import
(`upload` is the opened file):

<!-- compiled-source: tests/fixtures/consumer/reporting/member_import.go#datatable-6 -->
```go
func ImportMembers(ctx context.Context, upload io.Reader, handle func(context.Context, []importer.Row[MemberImport]) error) (importer.Report, error) {
	return MemberImports.Run(ctx, importer.CSVSource(upload), handle)
}
```

The heading row (the first row unless `HeadingRow` says otherwise) maps headings
after trimming spaces and ignoring case; a leading byte-order mark is ignored and
extra file columns are ignored. A missing `Field` heading or a repeated declared
heading returns a `*importer.HeadingError` (a `fault.Invalid`) with one issue per
heading before any row is read. A `NullableField` heading may be absent, and its
empty cells assign `value.Null`; an empty `Field` cell is a `required` issue.

Each non-blank row is parsed first; a cell its codec rejects is a `type` issue
at `/<heading>`, and an oversized cell a `length` issue. Rules run only on a
completely parsed row and report their own field paths. Invalid rows are skipped
and reported in `Report.Failures` with their row number: the worksheet row for
XLSX, or the line on which the record starts for CSV. `Report.Failed` counts all
of them; at most `MaxFailures` are retained. Valid rows reach the handler in
chunks of `ChunkSize`, and a handler error stops the import. Handled chunks are
not undone by a later failure: run the handler inside a caller-owned transaction
and check `Report.Failed` for an all-or-nothing import. Codec, rule and handler
callbacks run synchronously; panic and Goexit become faults. The report returned
with an error counts what happened before it. Importer-owned input failures
retain their safe diagnostics and `fault.Invalid` identity;
use `errors.As` to inspect the underlying `*fault.Error` or `*importer.HeadingError`.
Errors returned by application readers, rules and handlers retain their causes
for `errors.Is`/`errors.As`, but their diagnostic text is redacted.
Importer errors are not HTTP rejections: returned unchanged from a handler, a
`*importer.HeadingError` or an importer-owned input failure is a server error
(500), so map it to a response of your own.

`importer.CSVSource(reader)` accepts RFC 4180 quoting; `WithComma` selects
another delimiter. `importer.XLSXSource(readerAt, size)` reads the first
worksheet, or `WithSheet(name)`, streaming its XML: shared strings (including
rich-text runs, without phonetic guides), inline strings, formula results,
booleans and numbers. A text cell, which every CSV cell is, reaches the codec as
written (a date-time without an offset is resolved first, as below), so a
`BoolQuery` field needs `true` or `false` there. A number in a boolean column
must be 1 or 0, and a floating-point column receives a number exactly as stored.
In date, date-time and local date-time columns, a number is a serial date in the
workbook's 1900 or 1904 date system. Every other column, including text, accepts
only numbers a spreadsheet shows without rounding (at most 15 significant
digits); a stored number that 15 digits cannot represent, such as a 16-digit
identifier or `0.30000000000000004`, is a `type` issue instead of a silently
rounded value. Export such identifiers as text; datatable exports already do.
For XLSX and CSV, date-times without an offset are interpreted in the spec's
`TimeZone` (UTC by default). A date-time that falls in a gap or overlap in that
zone produces a `type` issue on the cell. Error cells and references to missing
shared strings are `type` issues; a row containing only such cells is reported
as a failure, not skipped as blank. External relationships are never opened.

`DefaultLimits` bounds 100,000 data rows, 1024 columns, 32 KiB cells, 1 MiB CSV
records, 64 MiB of input, 128 MiB of decompressed XML, one million shared
strings totalling 64 MiB, 1000 retained failures and 500-row chunks. The importer
counts the actual ZIP directory entries before opening the archive and allows at
most 4096 parts. The XLSX cell byte limit applies to the stored text, including
OOXML escape sequences. Clipping the stored text produces a `length` issue. Every
decompressed byte counts against the XML budget, and every XML token (text,
tag, attribute value, comment, CDATA section or processing instruction) is
bounded to eight times the cell limit plus 4 KiB whatever `<` or `>` it
contains, and elements may be nested 64 deep, so compression bombs, oversized tokens
and endless nesting fail with `fault.Invalid` instead of exhausting memory. Document
type declarations are rejected. Only the shared-string table is held in memory; rows
are never buffered beyond one chunk.

## Contract migration acceptance

`make datatable-contracts` compares the generated manifest, OpenAPI, full and
surface TypeScript entries and shared runtime modules byte for byte with
`testdata/current-contracts`. It checks both the existing client
fixture and a reporting fixture containing the Members, NumericLevels, Orders and
Totals tables and the actual guarded query/download routes. See the
[current artifacts](../../tests/fixtures/consumer/clientcontracts/README.md).
The gate never updates those artifacts automatically; use `make publish-client-contracts`
after reviewing an intentional contract change.

`make typescript-check` also runs reporting codec, type and anonymous HTTP checks.
`make agent-smoke` covers generated ORM declarations and row mappings through
real completion, hover and definition requests. Select the existing native tools
as described in the [tooling guide](developer-tooling-and-testing.md).

