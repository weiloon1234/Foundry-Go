# Typed HTTP cursor pagination

Handwritten ORM consumers use `orm.Cursor[M]`, `orm.CursorRequest[M]`,
`orm.CursorPage[M]` and `orm.ParseCursor[M]`. These preserve existing cursor bytes,
model ownership and contract identities; `orm.CursorPaginate` and
`pagination.MapCursorPage` accept them directly.

`DefineCursor` uses the normal ORM cursor paginator with generated domain filters
and an explicit response DTO. The original model or projection type remains the
cursor owner after mapping; it is separate from the public DTO type.

The application owns `Member`, `MemberFilters`, `MemberResponse`, their generated descriptors `MemberFiltersDescriptor` and `MemberResponseJSON`, `memberQuery(filters MemberFilters) orm.Query[Member]` and `PresentMember(Member) (MemberResponse, error)`, as in [numbered pages](http-pagination.md#recipe-numbered-page); `DatabaseService` holds a `DB database.Executor`.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database/orm`, `http` as `foundryhttp`, `http/pagination`.

Declare the cursor endpoint and its request and result types:

<!-- compiled-source: tests/fixtures/consumer/httppagination/cursor.go#http-cursor-pagination-cursor-list-request -->
```go
type CursorListRequest = pagination.CursorRequest[foundryhttp.NoPath, MemberFilters, Member]
type CursorListResult = pagination.CursorResult[Member, MemberResponse]

var CursorList = func() pagination.CursorEndpoint[foundryhttp.NoPath, MemberFilters, Member, MemberResponse] {
	membersCursorRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "members.cursor", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/members/cursor"))
	return pagination.DefineCursor[Member](
		membersCursorRoute,
		MemberFiltersDescriptor(), MemberResponseJSON(), pagination.DefaultCursorConfig(),
	)
}()
```

The service pages with the ORM cursor paginator and maps the page:

<!-- compiled-source: tests/fixtures/consumer/httppagination/cursor.go#http-cursor-pagination-example-2 -->
```go
func (s DatabaseService) CursorList(ctx context.Context, in CursorListRequest) (CursorListResult, error) {
	page, err := orm.CursorPaginate(ctx, s.DB, memberQuery(in.Filters), in.Page)
	if err != nil {
		return CursorListResult{}, err
	}
	return pagination.MapCursorPage(ctx, page, PresentMember)
}
```

Register `pagination.Handle(CursorList, service.CursorList)`. Foundry owns input parsing,
defaults, validation, response metadata and links. The shared domain query helper
applies filters once for both numbered and cursor pagination. `PresentMember`
explicitly selects typed model getters; stored IDs and fields remain unchanged.

For guarded reads, use the shared [authenticated pagination adapter](http-pagination.md#authenticated-page-reads); it preserves the concrete actor separately from the cursor source and public DTO.

## Requests and query ownership

Defaults are `after`, `before`, `per_page=20` and maximum size 100. Configure their
names and bounds with `CursorConfig`. Omit both cursor directions for the first
page. A supplied empty or malformed token fails decoding; supplying both valid
directions fails validation. Explicit invalid sizes are rejected rather than
replaced or clamped. Ordinary endpoint query-byte and pair limits still apply.
The size carries the [page size label](http-pagination.md) `http.pagination.size`.

`in.Page` is `orm.CursorRequest[Source]`, directly usable by the model paginator.
For projections, joins, CTEs and complete result queries, declare their actual
result type as `Source` and use [CursorFor](result-cursor-pagination.md) in the
service. Both paths preserve the same source-owned tokens through DTO mapping.
Changing the requested size is permitted within endpoint limits.

`CursorQuery[Source]()` exposes the same codec for custom typed query declarations.
Parsing checks bounded token structure. Actual query execution additionally
checks the model/result owner, query fingerprint and ordered key codecs.
Changing filters or ordering invalidates an earlier query's cursor. Cursor input
and query-scope failures retain `orm.CursorInputError`; the adapter returns HTTP
400 for those errors. Invalid query definitions and infrastructure failures stay
server errors. Pagination size/direction rules use the ordinary validation response.
The adapter bounds inspection of service errors, so a cyclic cause cannot retain
request ownership. Custom error methods still must return; matched cursor input
errors retain their existing 400 response.

Custom database codecs must define both encode and decode functions; `Validate`
checks their declaration without running either callback. Record-field metadata
rejects incomplete codecs. A decoder uses `fault.Invalid` for an invalid key
representation. Other errors, panic and Goexit remain server failures, preserving
private causes instead of publishing them in the response.

## Results and links

`MapCursorPage` validates the source page and returns `CursorResult[Source, DTO]`.
Its private metadata retains the original typed cursors without holding the source
model rows. `Items()` returns a slice copy; `Size()`, `Next()` and `Previous()` allow
inspection with the original source type. The zero result is invalid. Mapping
failure returns no partial result, and cancellation never abandons an active mapper.

The HTTP response contains `data`, `meta.per_page` and nullable `links.next` /
`links.prev`. There are no fabricated counts or page numbers. Empty data is `[]`
and empty pages have no navigation links. A service result must match the requested
size before success bytes are sent. `CursorJSON(DTOJSON())` exposes the same concrete
response schema used by runtime encoding and later contract export.

Next links use the returned `Next` cursor as `after`; previous links use `Previous`
as `before`. Each link carries only its direction, preserves domain filters and
uses the current route scope and page size. Default links are relative. Select
`PublicLinks` with [approved public origins](http-public-urls.md) for absolute URLs.
`pagination.URL(endpoint, ctx, path, filters, request)` follows the same typed declarations and policies.

In the generated client, `cursorQuery` turns a link into query fields of its
operation, so a page keeps its own filters and never parses the URL:
`client.ordersList({ query: { ...filters, ...cursorQuery("ordersList", page.links.next) } })`.
It uses the parameter names of the operation's `CursorConfig` and throws for a link
without a cursor. For a null link it gives `undefined`, and the call then reads the first
page. So ask for the next page only while `page.links.next` is not null.

The [ORM cursor contract](model-pagination.md#typed-transport-boundary) owns token
format and consistency rules. Tokens include ordered key values and are neither
credentials nor encrypted data. Choose order fields suitable for transport, and
apply authorization on every request; the cursor does not grant access or provide
a snapshot across concurrent writes.

[Numbered/simple pagination](http-pagination.md) uses the same endpoint composition,
error declarations, middleware, validation, URL policy and DTO boundaries.

Custom database cursor-codec errors use the same bounded inspection. A reached
invalid-value marker retains its client-input classification; an incomplete
search remains a server failure and publishes no cursor boundary.
