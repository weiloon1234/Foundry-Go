# Typed HTTP pagination

<a id="agent-entry"></a>
## Agent entry

- List: [Numbered pages](#recipe-numbered-page)
- Authenticate: [Page reads](#recipe-authenticated-pages)

<a id="recipe-numbered-page"></a>
## Declare a numbered page

Further reading: [Cursor pagination](http-cursor-pagination.md).

Handwritten ORM consumers use `orm.PageResult[T]`, `orm.SimplePage[T]` and
`orm.PageRequest`. These aliases retain the existing transport identities and
work directly with `pagination.MapPage` and `pagination.MapSimplePage`. The
[Go-way consumer](../../tests/fixtures/goway/integrations/pagination.go) demonstrates
a complete ORM read and explicit response mapping.

Declare a paginated endpoint with the generated domain filters and an explicit
response DTO. Foundry parses page inputs, applies defaults and bounds, and builds
response metadata and navigation links. The service uses the normal ORM API.

The application owns `Member`, its model with its generated table `Members`; `mutatorqueries` below is the application's own package that declares `Member` and the read types `DisplayEmail` and `DisplayNickname` (see [model mutators](model-mutators.md#recipe-mutate-field)); `MemberFilters` and `MemberResponse` are declared next, and their generated descriptors are `MemberFiltersDescriptor` and `MemberResponseJSON`.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `database`, `database/orm`, `http` as `foundryhttp`, `http/pagination`, `model`, `value`.

Declare the filter struct and the response DTO. `//foundry:query` generates the query descriptor from the `query:"email"` tag, and an `Optional` field keeps an omitted filter distinct from an empty one:

<!-- compiled-source: tests/fixtures/consumer/httppagination/pagination.go#pagination-filters-and-response -->
```go
// MemberFilters are the optional filters of the member list.
//
//foundry:query
type MemberFilters struct {
	Email value.Optional[string] `query:"email"`
}

// MemberResponse is one member in the list.
//
//foundry:dto http=response
type MemberResponse struct {
	ID       model.ID[mutatorqueries.Member]                `json:"id"`
	Email    mutatorqueries.DisplayEmail                    `json:"email"`
	Nickname value.Nullable[mutatorqueries.DisplayNickname] `json:"nickname"`
}
```

The query function applies the filters to the model's table query:

<!-- compiled-source: tests/fixtures/consumer/httppagination/pagination.go#member-query -->
```go
func memberQuery(filters MemberFilters) orm.Query[mutatorqueries.Member] {
	builder := mutatorqueries.Members.Query()
	if email, set := filters.Email.Get(); set {
		builder = builder.Where(orm.Eq(mutatorqueries.Members.Email, email))
	}
	return builder
}
```

The presenter maps one model to the response DTO, choosing the read accessors explicitly:

<!-- compiled-source: tests/fixtures/consumer/httppagination/pagination.go#member-presenter -->
```go
// PresentMember explicitly chooses read accessors. Persisted identity stays
// model-owned and untouched; a getter failure aborts the complete response.
func PresentMember(member mutatorqueries.Member) (MemberResponse, error) {
	email, err := member.AccessEmail()
	if err != nil {
		return MemberResponse{}, err
	}
	nickname, err := member.AccessNickname()
	if err != nil {
		return MemberResponse{}, err
	}
	return MemberResponse{ID: member.ID, Email: email, Nickname: nickname}, nil
}
```

Declare the endpoint and its request type:

<!-- compiled-source: tests/fixtures/consumer/httppagination/pagination.go#paginated-list-endpoint -->
```go
type ListRequest = pagination.Request[foundryhttp.NoPath, MemberFilters]

var List = func() pagination.NumberedEndpoint[foundryhttp.NoPath, MemberFilters, MemberResponse] {
	membersIndexRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "members.index", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/members"))
	return pagination.DefineNumbered(
		membersIndexRoute,
		MemberFiltersDescriptor(), MemberResponseJSON(), pagination.DefaultConfig(),
	)
}()
```

A service reads the page with the ORM and maps it:

<!-- compiled-source: tests/fixtures/consumer/httppagination/pagination.go#paginated-list-service -->
```go
// DatabaseService reads pages through the generated member table and the framework's
// parsed page request. The endpoint owns page metadata, JSON contracts and links.
type DatabaseService struct{ DB database.Executor }

func (s DatabaseService) List(ctx context.Context, in ListRequest) (orm.PageResult[MemberResponse], error) {
	builder := memberQuery(in.Filters)
	page, err := orm.Paginate(ctx, s.DB, builder, in.Page)
	if err != nil {
		return orm.PageResult[MemberResponse]{}, err
	}
	return pagination.MapPage(ctx, page, PresentMember)
}
```

`pagination.Handle(List, service.List)` registers the endpoint. `PresentMember` selects the
model's typed accessors explicitly and preserves the stored model ID. Mapping
errors, panic, Goexit and cancellation return no partial page. Mapping does not
modify stored fields or invoke write mutators. Ordinary Go ownership applies to
any pointers/maps a DTO deliberately retains from its source.

## Operations are package functions

Pagination operations are documented package functions. Pass the endpoint first;
handler, actor, request and response types remain connected:
`pagination.Handle(endpoint, handler)`, `pagination.URL(endpoint, ctx, path, filters, page)`,
`pagination.HandleAuthenticated(secured, handler)` and
`pagination.AuthenticatedURL(secured, ctx, path, filters, page)`.

<a id="recipe-authenticated-pages"></a>
## Authenticated page reads

Declare the route with `Access: foundryhttp.Guarded`, configure pagination as
usual, and pass its concrete `foundryhttp.GuardBinding[Actor]` and the access rule
(`http.AllOf`, `http.AnyOf` or `binding.AnyActor()`; a page of members names the scope it needs) to
`pagination.Authenticated`, then register it with
`pagination.HandleAuthenticated(secured, service.List)`. Numbered, simple and cursor endpoints use the same
adapter and infer all types from the endpoint and binding. `Actor` is the application's authenticated actor model, `guarded` an endpoint declared with a `Guarded` route, `binding` the guard's `GuardBinding[Actor]` and `read` the `auth.AccessScopes[Actor]` a reader must hold:

<!-- compiled-source: tests/fixtures/consumer/httppagination/authenticated.go#http-pagination-authenticated-numbered -->
```go
func AuthenticatedNumbered(guarded pagination.NumberedEndpoint[foundryhttp.NoPath, MemberFilters, MemberResponse], binding foundryhttp.GuardBinding[Actor], read auth.AccessScopes[Actor]) pagination.AuthenticatedNumberedEndpoint[foundryhttp.NoPath, MemberFilters, Actor, MemberResponse] {
	return pagination.Authenticated(guarded, binding, foundryhttp.AllOf(foundryhttp.Scopes(read)))
}
```

The numbered/simple handler is
`func(context.Context, Actor, pagination.Request[Path, Filters]) (Page, error)`;
`Page` remains `orm.PageResult[DTO]` or `orm.SimplePage[DTO]`. Cursor handlers use
`pagination.CursorRequest[Path, Filters, Source]` and return
`pagination.CursorResult[Source, DTO]`. Cursor source, actor and DTO ownership
remain separate. The three exported return types are
`pagination.AuthenticatedNumberedEndpoint`, `pagination.AuthenticatedSimpleEndpoint`
and `pagination.AuthenticatedCursorEndpoint`.

Authentication, required scopes and current-model permissions run before input
decoding. `pagination.AuthorizeActor` receives the actor and the decoded page request
before validation and the read (the HTTP request lifecycle authorizes before
validating), using the ordinary HTTP hook isolation and error mapping. Apply resource
or tenant policy on every request; cursor tokens confer no authority. Configure
`Within`, middleware, limits, errors and path/filter validation before binding.
`pagination.InspectAuthenticated`, actual route registration and exported client/OpenAPI security use
the same guard binding. URL building, defaults, links, DTO privacy, cancellation
and invalid-result handling share the existing pagination implementation.

Common options follow the HTTP endpoint forms. Pass `foundryhttp.Within(scope)`,
`foundryhttp.Use(middleware...)`, `foundryhttp.Limits(limits)` and
`foundryhttp.Errors(declarations...)` after the config argument to `DefineNumbered`,
`DefineSimple` or `DefineCursor`. Use `pagination.Configure(page, options...)`
for a saved declaration. `pagination.ValidateFilters(page, rules...)` retains
unprefixed filter names in validation metadata. Pass actor options after the
rule to `pagination.Authenticated`, or use `pagination.ConfigureAuthenticated`
afterward; it accepts actor middleware only.

## Inputs and limits

`DefaultConfig()` uses `page=1`, `per_page=20`, maximum size 100, maximum page
`pagination.DefaultMaximumPage` (10,000) and relative links. Set `NumberParam`,
`SizeParam`, `DefaultSize`, `MaximumSize` and `MaximumPage` once per endpoint.
The maximum size cannot exceed `orm.MaxPageSize`. `MaximumPage` bounds how deep
an OFFSET scan a client can request (at most `(MaximumPage - 1) × MaximumSize` skipped
rows); zero selects the default, and a deeper page fails validation with a 422 at
`/query/page`. Navigation omits a `next` link beyond the bound. Use
[cursor pagination](http-cursor-pagination.md) for unbounded traversal. Invalid
declarations and conflicting filter/page names fail router assembly. Explicit
zero/negative/oversized values are rejected, never replaced by defaults or
clamped. The ORM validates page number, size and offset representability without
database I/O.

The existing [query codecs](http-query-composition.md) own parsing, duplicate and
unknown-name checks. `ValidateFilters` reuses typed generated filter fields;
errors retain their actual `/query/<name>` path. Pagination bounds remain active
when additional filter rules are registered. Defaults and validation rules appear
in the same endpoint metadata used by later contract export.

The page number and size carry the label keys `pagination.NumberLabelKey`
(`http.pagination.page`, "Page") and `pagination.SizeLabelKey`
(`http.pagination.size`, "Page size"), so a 422 names them in the request's
language. A Malay catalog can then read "Halaman mesti sekurang-kurangnya 1"
rather than "page mesti …". The English
labels are built in. Configured applications register
`pagination.MessageDefinitions()`, so a catalog translates the keys, English
included. An application building its own catalog adds them through
`application.MessageDefinitions()`. The exported query parameters carry the same
keys.

## Responses and navigation

A numbered response has `data`, `meta` and `links`. Metadata contains
`current_page`, `per_page`, `total` and `last_page`. `next` and `prev` are nullable
URL strings. Empty data is `[]`; an empty total preserves the ORM's `last_page=0`.
Requests beyond the last page remain valid and can link backwards.

The result must retain the requested number and size, a consistent total/page
count and a bounded number of items. Invalid service results fail before success
bytes are sent. Counts and rows can observe different database states; use the
ORM's documented transaction isolation when a consistent snapshot is required.

`DefineSimple` expects `orm.SimplePage[DTO]`. In the service, read a model query with
`orm.SimplePaginate(ctx, s.DB, query, in.Page)` (a projection uses
`rows.Read(query).SimplePaginate`) and call `MapSimplePage` to choose DTO values.
Its metadata contains `current_page`, `per_page` and `has_more`; it does not
claim totals. `HasMore` requires a full page, as defined by the ORM's lookahead
read.

Links preserve declared filters and use the endpoint's current route scope and
query codecs. They are navigation hints, not guarantees that data will survive a
later request. `pagination.URL(endpoint, ctx, path, filters, page)` uses the same declarations. Relative
links ignore arbitrary incoming Host values. For absolute links, select
`PublicLinks` and register [PublicURLs](http-public-urls.md) with approved origins.
A `PublicLinks` endpoint marks its route with `RequirePublicURLs()`, so
`ApplyMiddleware` rejects a router that lacks `PublicURLs` at assembly; a router
served without `ApplyMiddleware` answers such routes with a shared 500.

Two opt-in `Config` fields add navigation for page-number UIs. `EdgeLinks` adds
`first` and, for numbered pages, `last` (page `max(last_page, 1)`). `PageWindow`
(at most `pagination.MaximumPageWindow`, 10) adds `window`: the numbered pages up
to that distance on each side of the current page, clipped to 1 and
`max(last_page, 1)`, each as `{"page": n, "url": "..."}`. The window is empty
when it reaches no valid page. Both are absent from the wire when disabled, so existing clients keep
the same envelope. No link points beyond `MaximumPage`: a deeper `last` is
omitted and the window stops at the bound. Simple pages have no count and only
receive `first`; cursor pages receive neither.

Set `config.EdgeLinks = true` and `config.PageWindow = 2` on
`pagination.DefaultConfig()` to include the first/last links and two neighboring
pages on each side.

`NumberedJSON(item)` and `SimpleJSON(item)` expose typed response contracts. The
framework response fields/tags own the envelope; the supplied generated DTO owns
its item fields and codecs. Models do not automatically become public DTOs.
`pagination.Inspect(endpoint)` exposes the assembled query, validation and JSON metadata used
by the shared [client contract exporters](client-contracts.md).

[Cursor HTTP pagination](http-cursor-pagination.md) uses the same transport composition while preserving model/projection ownership in navigation positions after DTO mapping.
