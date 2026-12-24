# Typed file downloads

<a id="agent-entry"></a>
## Agent entry

- Serve a file: [Local downloads](#recipe-local-download)
- Redeem a link: [Single-use downloads](#recipe-ticket-download)
- Export tables: [Standard table routes](datatable.md#recipe-table-routes)

<a id="recipe-local-download"></a>
## Serve local files

A download endpoint returns `http.Download`. Its handler does not receive a
response writer. Foundry opens the representation after successful input and
handler execution, validates its declared media, handles conditions/ranges and
closes every transferred reader after the response finishes.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `http` as `foundryhttp`. `root` is the application's `*os.Root` over its report directory.

`ReportRoute` registers a PDF response and returns a deferred local file:

<!-- compiled-source: tests/fixtures/consumer/httpdownloads/example.go#local-download -->
```go
func ReportRoute(root *os.Root) (*foundryhttp.Router, error) {
	reportsDownloadRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.download", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/report"))
	endpoint := foundryhttp.DefineEndpoint(
		reportsDownloadRoute,
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.DownloadResponse("application/pdf"),
	)

	return foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.Download, error) {
		return foundryhttp.LocalDownload(root, "reports/monthly.pdf").WithName("report.pdf").WithMediaType("application/pdf"), nil
	}))
}
```

The application owns `*os.Root` and closes it during application shutdown. Foundry
owns the file opened for each request. Relative paths use `fs.ValidPath` and
`os.Root` confines resolution, including symlinks. Display names never select
paths. Local sources accept regular files, check the opened descriptor and use
nonblocking opens on Unix to avoid blocking on a replaced FIFO. A missing local
file returns the shared `NotFound` error, as does a path that continues below a
regular file or has a name too long for the filesystem; other unexpected I/O
failures remain internal errors. A local file reports
`application/octet-stream`, so set `WithMediaType` unless the route declares that
type.

## Typed domain lookups

The [document consumer](../../tests/fixtures/consumer/httpdownloads/downloads.go)
reuses a generated model-ID path descriptor and passes `model.ID[models.User]`
into a domain service. The service selects the stored object and provides its
display name, `MediaType` and `EntityTag`. Foundry handles the transfer. The route
can declare several concrete media types; a source must match one. Model values
remain distinct from transport DTOs and file responses.

`WithName` changes only presentation. `WithMediaType`, `WithDisposition` and
`WithEntityTag` retain semantic Go types; attachment is the default disposition.
Names are normalized through the same bounded display-name rules as uploads.
Content-Disposition includes a safe ASCII fallback and UTF-8 filename.

## Custom sources and ownership

`DownloadFrom` accepts a `func(context.Context) (DownloadContent, error)`.
`DownloadContent.Body` requires `io.ReadSeekCloser`; unseekable streams are a
separate transport capability. Foundry calls the source after a successful
handler result. Returning `Download` keeps the source unopened until response
preparation.

A source owns resources until its callback returns. It must release anything it
opened if it panics/exits before returning. On return, ownership of a non-nil
body transfers to Foundry even alongside an error. Reads and seeks must terminate
and honor the supplied context. Foundry waits for actual callbacks to finish;
it does not abandon an uncooperative callback or claim that it has been cleaned
up. Cleanup runs on preparation, validation, transfer and cancellation failures.
Reader/seek/close panic and Goexit are contained, including native range workers.

The source owns validator correctness. Supply entity tags from the content's
actual revision, and use stable representations during a transfer. Foundry does
not invent tags from filenames or promise a snapshot of a mutable source.

## HTTP behavior and limits

Native `net/http.ServeContent` owns HEAD, conditional requests, single/suffix and
multiple byte ranges. Successful responses can be 200, 206 or 304. Preconditions
that fail return the shared `PreconditionFailed` JSON error; unsatisfiable or
malformed native ranges return `RangeNotSatisfiable`. A computed 416 Content-Range
is preserved. Internal source details never enter the public response.

`EndpointLimits.Files` bounds representation bytes, number of requested ranges
and Range header bytes independently of buffered JSON response limits. Defaults
are 1 GiB, 16 ranges and 4096 header bytes. Range-budget violations and duplicate
Range headers fail before the domain handler. Native grammar and satisfiability
remain authoritative within those budgets. Byte limits constrain the selected
representation; native multipart framing adds bounded transport overhead.
Every native size seek is checked, including a file that grows after preparation.

Successful transfers use fixed copy buffers and explicit media with `nosniff`.
No complete file buffer is required. The operations of a custom source share one
goroutine of their own, so that each chunk costs a switch to it and a small
allocation; benchmark results must distinguish total allocation from peak live
memory. A `LocalDownload`, a directory asset and a source whose
body is itself an `*os.File` are local files: a single-range or full transfer is
handed to the native writer's `io.ReaderFrom`, which reaches the kernel's
`sendfile` path on a plain TCP connection, while holding the source so cleanup
still waits for it.
The kernel's request observer forwards that transfer and still counts its bytes.
Transforming middleware (compression) and multi-range responses use the ordinary
copy path. The transferred length is still verified against Content-Length.
A short read/write or a failure after headers aborts the transfer. Foundry never
replaces an already started file with a JSON error. Failure of the native writer
itself also aborts, because the writer may no longer be usable for an error reply.

A source opens only after the handler succeeded. If the request deadline expired
after that success, the source still opens and transfers without the expired
deadline, bounded by the native write deadline; client disconnect and forced
shutdown still end it, and if the client already disconnected no source opens. A deadline reached
while a source opens or transfers is the server's budget (503 before commit).
Use a route `Timeout` for long transfers.

Endpoint metadata includes owned `FileResponseInfo` with declared media and
seekability. It has no invented JSON schema. Files and deferred downloads reject
implicit JSON serialization. [OpenAPI and client generation](client-contracts.md) consume the same registered metadata.

## Scope

[Storage-backed downloads](storage.md) use explicitly selected disks; [static/SPA integration](http-assets.md) has its own guide. Typed
unseekable streams are documented in [stream responses](http-streams.md). The documented example is compiled from the independent
consumer module.

<a id="recipe-ticket-download"></a>
## Single-use ticket downloads

Use [ticket-authenticated routes](authentication.md#ticket-authenticated-routes)
when a browser cannot supply the Authorization header. The guard scope remains
open through deferred file generation and streaming. Ticket privacy headers
outlive a download writer's cache policy. HEAD returns 405 without consuming the
ticket. A consumed ticket cannot resume a transfer with Range or If-Range; obtain
a fresh ticket for each retry or range request.

See the [compiled example at its owner](authentication.md#ticket-authenticated-routes).
For table links, [standard table routes](datatable.md#recipe-table-routes) own
issuance, token binding, current authorization and deferred export loading. Open
the issued URL directly; a ticket is a credential, never an ordinary query field
or a reason to put a bearer token in a URL.
