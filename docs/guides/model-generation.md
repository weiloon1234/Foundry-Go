# Model, enum and transport generation

Declare a persistence model once with `//foundry:model` and `foundry` tags.
Generation emits its typed table, binding and identity block. See
[model declarations](model-declarations.md) for complete source-backed examples,
roles and stale-generation diagnostics. Row projections, queries and business
methods remain handwritten. Enum and transport generation are independent; a
persistence model is never implicitly a response DTO.

## Commands and ownership

[Client-contract publication](client-contracts.md#ownership-checking-and-recovery)
reuses this publisher and recovery command in a separate client output directory.
Go and client ownership manifests cannot share a directory.

Run commands with the native Go toolchain. From the framework repository:

```sh
go run ./cmd/foundry generate --recursive --dir tests/fixtures/consumer
go run ./cmd/foundry generate --recursive --check --dir tests/fixtures/consumer
```

`make generate` and `make generate-check` run these commands for every generation directory. An installed `foundry` command accepts the same arguments from a consumer workspace. Omit `--recursive` to target one existing Go package; include it to select the Go packages matched by `./...` below `--dir`. Nested modules, vendor, testdata, `node_modules`, hidden/underscore directories and go.mod `ignore` directories remain separate scopes. Module resolution is read-only and honors the consumer's module/workspace selection; a module with `vendor/modules.txt`, or an explicit `-mod` in `GOFLAGS`, keeps Go's own module mode instead of `-mod=readonly`.

The generator skips packages excluded by build constraints when they have no Foundry declarations. It also skips cgo packages with neither declarations nor an ownership manifest. Put declarations in pure Go packages, in files with portable names and without build tags. The generator reports the source path of a declaration in a cgo package or a platform-constrained file, even if the current build includes the file.

`foundry generate` compares the framework version it was built from with the version the consumer module selects. A known different release fails before analysis; run the module-pinned `go tool foundry` (see [team adoption](team-adoption.md)). Development builds and local `replace` directories cannot be compared and are accepted. `foundry doctor` reports the same comparison as its `tool-version` check.

Diagnostics name module-relative source paths such as `models/user.go:12:6`. A failed `--check` lists the stale targets (at most 50, then a count of the rest), each with its reason: `missing`, `obsolete`, `content differs`, `comments differ`, `formatting differs` or `ownership manifest differs`. Generated headers name their declaration's source file without a line number, so adding lines above a declaration does not rewrite other generated files.

Packages are processed in dependency order; independent packages are analyzed concurrently with a bounded worker count, and errors are reported in the same dependency order as a sequential run. Only dependencies outside the selection are compiled for export data; selected packages are type-checked from source once for declarations and once as the complete overlay, and packages without Foundry directives skip the declaration pass. Generated dependencies are shared as checked Go packages in memory, so a fresh checkout can contain handwritten methods that return generated types from other selected packages. Every selected package is validated before any output is published. Import paths beginning with `-` fail at their source location before dependency compilation, including when tolerant Go package metadata omits them; package operands are separated from Go command options. Import cycles, invalid dependents, edited or unowned outputs, and concurrent package/module-file changes fail generation. Dependencies outside the selected tree must already compile; select the appropriate consumer module root when those dependencies also need generation.

Generation discovers model, enum, DTO, validation, configuration, message, multipart,
union and HTTP path, query and form declarations, then checks the complete
package with its generated overlay before publication. Generic DTOs retain their concrete type
parameters. Model directives and checked generated table bindings identify
persistence types after overlay checking. Those models cannot
become transport fields, embeddings or map keys. Use a separate DTO.

Generated-symbol collisions with handwritten declarations or other generated
symbols fail with source positions. Unrelated business code must also type-check;
a declaration-only success cannot publish an invalid complete package.

Commit the generated `*_foundry.gen.go` files and `.foundry-gen.json` alongside the handwritten source. The manifest records content hashes and owns deletion of obsolete files. Do not hand-edit generated files. Unknown, edited, orphaned, or non-regular output files are rejected rather than overwritten. Missing owned files can be regenerated. `--check` does not publish or rewrite project files, and unchanged generation leaves file modification times alone.

Publication rechecks source/target state, stages synced output and backups, records a recovery journal, replaces individual files by atomic rename, and writes ownership last. Ordinary failures and cancellation roll back applied changes. File permissions are preserved. If an editor changes a published file during failure handling, rollback retains the journal and refuses to overwrite that edit.

Generation never edits handwritten files. Field comments belong to the author.
Unknown journal fields and unsupported journal versions are rejected without
changing staging. Supported journal formats are defined in
[`internal/publication/recover.go`](../../internal/publication/recover.go).

On the implemented Unix advisory-lock platforms, the next ordinary generation automatically recovers an interrupted publication. `foundry generate --recover --dir generation-root` performs recovery alone, using the scope recorded in the journal; omit `--recursive` for this command. Recovery keeps a completely published set or restores an incomplete set, including deleted and newly created outputs. It verifies hashes, file types, permissions and backups before restoration, and refuses to run while another publisher holds the process guard. `--check` never performs recovery or creates staging/guards.

Recursive publication uses one journal at the selected root and guards every participating package. Recovery makes one decision across that whole graph, including when one package had already finished publication before the interruption. A child cannot generate or recover independently while it belongs to a pending ancestor journal. Relative target paths are checked against recorded package directories, and filesystem operations use Go's `os.Root` confinement. Ordinary per-package manifests still own generated files, so later targeted generation remains possible after the graph publication finishes.

The advisory-lock adapter covers Linux, macOS, FreeBSD, NetBSD, OpenBSD and DragonFly; runtime verification covers Linux and native macOS. Other platforms use an exclusive directory guard and require manual inspection after a crash. Keep `.foundry-generate.guard` in place even when idle: deleting its inode while another process holds it would break locking. Ignore that guard and `.foundry-generate.lock/` in version control. Finished staging is moved to a unique `.foundry-generate.finished-*` directory before cleanup; a crash during cleanup may leave that completed staging for later removal. Do not delete retained journal/backups after a recovery error until their changes have been inspected. Individual file replacement and recovery do not make the whole output set one atomic filesystem transaction.

## Enums and language tooling

Attach `//foundry:enum` to an exported string/integer type with typed constants. Its cases are the exported constants of that type declared as values. Aliases declared as another constant of the same type (`const DefaultStatus = StatusActive`, or `Status(StatusActive)`) and constants marked `//foundry:ignore` (on the constant, as its line comment, or on a const group's documentation) keep their Go meaning without becoming wire values. An unexported constant with its own value, such as a `statusCount` sentinel, fails generation with its position: export it to keep it as a case, or mark it `//foundry:ignore`. The ignore directive takes no other text: a comment such as `//foundry:ignore // reason` on a case fails generation with its position, so put the reason on a separate comment line. Use the exact directive spelling `//foundry:enum`; whitespace in the prefix is rejected. Two cases with the same serialized value fail with both names. The generator emits a source-ordered values list, parsing, membership validation, and text/JSON marshaling. Values slices are independent copies. Invalid casts remain possible in Go, so decoding, serialization, and explicit `Validate` enforce membership at runtime. Integer parsing checks its underlying width. Null input is rejected and failed decoding leaves the receiver unchanged. Enum strings must be valid UTF-8; pointer-sized `uintptr` is unsupported.

Generated enums expose a `StatusCodec()`-style typed codec and implement `database/sql/driver.Valuer` and `database/sql.Scanner` by delegating to it. The shared codec calls the generated `Validate` rule at both boundaries. String enums bind as strings; integer enums bind as signed `int64`, rejecting unsigned values outside the SQL integer range. Scanning accepts text/bytes and, for integer enums, `int64`; invalid values, overflow, floats, booleans and SQL null are rejected without modifying the receiver. `codec.Nullable(models.StatusCodec())` handles explicit null. Real PostgreSQL consumer tests verify valid and malformed stored enums through both direct codecs and native ORM model hydration.

An enum value's `EnumDescriptor()` returns a typed `enum.Descriptor[YourEnum]` independent of the receiver's value. Generated enum, DTO, message, validation-field, path, query, multipart, datatable-column and configuration-key descriptors are immutable and built once on first use through a package-level `sync.OnceValue`; generic DTO descriptors are built per call because each instantiation differs. Its cases preserve constant names, values and declaration order. `Definition()` produces a validated serialization boundary for registered contract exporters, preserving large integer values as exact JSON rather than `float64`. Custom descriptors must preserve the scalar wire type and round-trip value. This descriptor does not expose a model as a public response DTO or generate an HTTP/TypeScript contract by itself.

Handwritten field help is retained on generated JSON property selectors and
transport validation fields. Leading and trailing comments remain editable on
the original field; regeneration updates their generated copies. These comments
do not implicitly export schema descriptions.

The emitted code is available to ordinary Go editors and gopls. The
[agent language tooling guide](agent-language-tooling.md) covers completion,
hover and definition over unsaved buffers.

## Transport declarations

[HTTP path bindings](http-path-generation.md), [query strings](http-queries.md),
[JSON DTO contracts](http-dtos.md), validation, configuration, messages,
multipart, [URL-encoded forms](forms-request-lifecycle.md) and unions share
discovery, fresh-checkout support, publication and stale-output checks. Enums reuse their generated descriptors. Explicit
`//foundry:dto role=response` declarations retain their JSON descriptor without
request-validation fields. `//foundry:dto role=row` declarations, used as
datatable rows, retain it and emit typed column bindings (`XColumns()`) in place
of validation fields. Generic DTO descriptors are constructed per concrete
instantiation. Concrete DTOs can request HTTP body/response helpers with the
independent `http=body|response|both` key, and an
[error DTO](http-application-errors.md#recipe-strict-error-policy) requests its
shape with `http=error`; the default emits none. Multipart
declarations accept `http=body` and use a directory argument. Helpers reuse
the existing descriptor; naming collisions abort generation. See
[staged routes](flat-routes.md#generated-http-pieces).

### Request headers on query declarations

The application owns `User` and any generated tables or identities used below.

`models.Status` is the application's string-backed `//foundry:enum`, with `StatusActive = "active"` and `StatusDisabled = "disabled"`; generate its enum descriptor with the model package.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `value`.

Use `header:"Explicit-Name"` on a `//foundry:query` field to declare a request
header alongside URL query parameters:

<!-- compiled-source: tests/fixtures/consumer/httpquery/request_headers.go#model-generation-1 -->
```go
// RequestParameters keeps URL inputs and application headers in one typed input.
//
//foundry:query
type RequestParameters struct {
	Search     value.Optional[string] `query:"q"`
	AppVersion string                 `header:"X-App-Version"`
	DeviceID   value.Optional[string] `header:"X-Device-ID"`
}
```

`RequestParametersDescriptor()` returns `http.Query[RequestParameters]` and emits
`http.HeaderParam` for required headers and `http.OptionalHeaderParam` for
`value.Optional[T]`. Header fields do not become query parameters. Untagged
fields keep the usual snake-case query inference. Inspect the two sources with
`http.QueryParameters` and `http.RequestHeaderParameters`; `http.EndpointInfo`
keeps separate `Query` and `Headers` collections. The
[independent consumer](../../tests/fixtures/consumer/httpquery/request_headers.go)
declares this input and an endpoint using it.

Header names must be explicit, nonempty HTTP field names. Generated names use
canonical header casing, and duplicates are rejected ignoring case. A URL query
parameter may have the same spelling as a header. `header:"-"` skips a field;
combining `header` and `query` tags is an error even when either tag is `"-"`.
Header tags accept no comma options. Bound fields must be exported and
non-embedded.

Headers reuse the [scalar codec discovery](http-url-scalars.md) used by query
parameters. Pointers, `value.Nullable`, `Optional[Nullable[T]]`, repeated slices,
unsupported scalar types and incomplete or incorrectly typed text codecs fail
generation. A named slice with complete `MarshalText` and `UnmarshalText`
methods is one scalar, including inside `value.Optional`.

The shared header owner rejects reserved framework and transport names, including
credentials, content metadata, conditionals, tracing and idempotency headers.
Applications must also avoid configured proxy headers and third-party middleware
inputs; the static policy does not infer those conflicts. Header tags on form,
multipart, path or ordinary DTO declarations fail at their source position,
including fields otherwise skipped by their transport tag.

These descriptors retain the existing ownership manifest and `sync.OnceValue`
cache. Regenerate with the matching framework generator after changing tags.

Every `//foundry:query` declaration also generates `<Name>ValidationFields()`, with
one typed selector per field, the parameter or canonical header name and the label
key of its tag. Use the selectors of query fields in `ValidateQuery` and those of
header fields in `ValidateHeaders`:

<!-- compiled-source: tests/fixtures/consumer/httpquery/request_headers.go#request-parameter-rules -->
```go
// ValidatedRequestHeadersEndpoint adds rules to one query parameter and one header.
func ValidatedRequestHeadersEndpoint() foundryhttp.Endpoint[foundryhttp.NoPath, RequestParameters, foundryhttp.NoBody, RequestHeadersResponse] {
	fields := RequestParametersValidationFields()
	endpoint := RequestHeadersEndpoint()
	endpoint = foundryhttp.ValidateQuery(endpoint, validation.Rules(fields.Search, validation.Optional(validation.MaxLength[string](80))))
	return foundryhttp.ValidateHeaders(endpoint, validation.Rules(fields.AppVersion, validation.NonBlank[string]()))
}
```

A package that already declares one of these names itself keeps its own
declaration, and the generator adds no selectors for that query.

Persistence models are never implicitly public responses. A row projection may
hydrate a separate DTO whose transport declaration is generated independently;
its SQL mapping remains handwritten. [Typed JSON payloads](json-models.md) retain
generated property-path contracts without generating persistence columns.

## Persisted binary fields

Binary model fields infer the shared codec and typed declaration roles.
See [binary model values](binary-models.md) for empty/NULL semantics, operations
and identity-key restrictions.
