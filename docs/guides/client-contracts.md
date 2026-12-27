# Client contracts and TypeScript

<a id="agent-entry"></a>
## Agent entry

- Export: [Registered contracts](#recipe-export-contracts), [Standalone JSON Schema](#recipe-type-json-schema)
- Require: [A label on every validated field](#recipe-required-labels)
- Inspect access: [Guard alternatives and OpenAPI](#recipe-guard-contracts), [Validation bounds in OpenAPI](#recipe-openapi-bounds)
- Select: [Portal surfaces](#recipe-select-surfaces)
- Decode: [Received values](#recipe-received-values), [Schema handles](#recipe-schema-handles)
- Label: [Enum metadata](#recipe-enum-labels)
- Localize: [Client options and catalog locales](#recipe-localized-client), [Message formatting](#recipe-browser-messages)
- Configure: [Public browser environment](#recipe-public-environment)
- Coordinate credentials: [Session locks and failures](#recipe-session-coordination)
- Inspect fields: [Descriptors](client-descriptors.md#recipe-field-descriptors), [Validation bounds in OpenAPI](#recipe-openapi-bounds)
- Consume: [Portal entries](#recipe-portal-entries)
- Encode: [Typed request headers](#recipe-request-headers), [Precision, presence and locales](#recipe-wire-values)
- Connect: [Fetch transport](#recipe-fetch-transport), [Upload progress](#recipe-upload-progress), [Realtime lifetime](#recipe-realtime-lifecycle), [Resume after a lost connection](#recipe-realtime-resume), [Shared connection for hints](#recipe-realtime-share)
- Sign in: [Auth declarations](#recipe-declare-portal-session), [Portal sessions](#recipe-portal-session)
- Query tables: [Generated bindings](#recipe-table-bindings)
- Handle errors: [Operation narrowing](http-application-errors.md#recipe-client-narrowing)
- Edit forms: [Exact input values](client-forms.md#recipe-form-values)

## Overview

Further reading: [Export ownership](#export-from-the-application), [Validation metadata](#validation-and-ui-metadata).

`contract/manifest` collects the application's **registered** HTTP endpoints,
WebSocket channels, notification outputs, datatables, locale definitions, enums
and permissions. DTO descriptors own public fields. Database models and private
notification inputs do not automatically become public schemas. OpenAPI 3.1.1
and TypeScript are adapters over this one manifest.

<a id="recipe-export-contracts"></a>
## Export from the application

Assemble the same registries the application uses, then call
`manifest.Build(ctx, manifest.Sources{HTTP: router, Realtime: &realtime, ...})`.
Obtain `realtime` with `websocket.DescribeClient(channels, websocketConfig)` so
the protocol, replay and resource limits describe the running configuration.
The other optional sources are `Notifications`, `Tables`, `Catalog`, `Locales`,
`Frontend`, `PublicConfig`, `Enums`, `Permissions` and explicitly public
`Schemas`. Metadata discovery does not run
endpoint handlers, notification renderers, permission checks or table queries.
`Enums` stays empty in most applications: `Build` finds the
[labels of every enum](#recipe-enum-labels) that an exported type, a request
parameter or a table filter uses.

`Build` validates schema identities, references, wire shapes, access descriptors,
operation names and feature metadata. Conflicting definitions or ambiguous
camel-cased names are errors. `Snapshot()` and `JSON()` return owned copies.
`manifest.Decode(data)` validates a saved manifest without loading application
code. The decoder rejects unknown versions, duplicate JSON keys, unknown fields,
broken references and oversized/deep documents. The manifest carries typed
request headers beside the operation, guard, presentation and typed-error
contracts. Every operation has a `headers` array of typed request headers; header-free operations use `[]`.
The TypeScript runtime reserves `Headers` and
`RequestHeaderLimits`; public schemas with those names receive qualified generated
names.
Names are canonical and sorted, with case-insensitive duplicates and reserved
transport names rejected. Header values are scalar, without repetition or defaults. Regenerate saved manifests and clients
together. [Typed descriptors](client-descriptors.md) expose operation/field lookup
and explicit semantic hints through the same contract.

<a id="recipe-guard-contracts"></a>
## Guard alternatives and OpenAPI

`AuthenticationInfo.AnyOf` exports a nonempty `any_of` array. Each branch contains
`required_scopes`, `required_permissions`, or both. Every name within a branch is
required. One complete branch admits the request. A single `AllOf` rule exports
flat fields. A declaration cannot contain both forms. The manifest rejects
invalid names, duplicates, empty branches and excessive requirement totals.
Projections and raw-route inspection preserve the same grouped metadata.

OpenAPI 3.1.1 emits one Security Requirement Object per alternative using the
actual bearer, cookie or ticket scheme. A branch requiring editorial write scope
and permission has role labels `scope:editorial.write` and
`permission:editorial.write` on that scheme. Another security object can require
the approve pair. Each required refresh-cookie credential stays in every
alternative. Guarded alternatives never include an anonymous `{}` object.

These are Foundry-specific non-OAuth role labels, permitted by the
[OpenAPI 3.1.1 security requirement contract](https://spec.openapis.org/oas/v3.1.1.html#security-requirement-object).
They are not token values, OAuth scopes or extra credentials. Scheme descriptions
explain the encoding, while `x-foundry-authentication` retains the exact typed
scope/permission distinction. Generic tooling may display the labels without
understanding the live policy or ordered failure semantics.

Generated `operation(name).metadata.route.authentication` exposes readonly grouped
metadata. Its flat and grouped requirement types are mutually exclusive. The
manifest, generic metadata snapshots, operation descriptors and selected client
surfaces share one source. This metadata describes server checks; it cannot
prove that a browser may perform an operation. The server still evaluates current
permissions and resource policies.

An entry whose operations name a scope or permission also exports
`operationRequirements(operation)` and `meetsRequirements(requirements, held)`.
The first returns the alternatives of one operation, any of which suffices, with
the names as literal types; an operation that names none returns one empty
alternative, which says nothing about sign-in. The second asks your own actor
logic whether a name is held, so a full-access rule stays yours:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#operation-requirements -->
```typescript
export function canListMembers(actor: { readonly full_access: boolean; readonly permissions: readonly string[] }): boolean {
  return sdk.meetsRequirements(sdk.operationRequirements("membersSecure"), {
    permission: (name) => actor.full_access || actor.permissions.includes(name),
  });
}
```

A misspelled operation or permission name fails to compile, as does a required
permission the actor's permission type does not have. This only decides what a
UI shows; the server still authorizes every request.

Regenerate saved manifests, OpenAPI and TypeScript with the same framework pin.
The reader accepts manifest version 14.

## Generate the client

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `cli`, `contract`, `contract/manifest`, `datatable`, `enum`, `http` as `foundryhttp`, `i18n`, `notifications`, `openapi`, `typescript`, `websocket`.

Generate into an existing, dedicated client directory, from the manifest built below:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/guide_export.go#export-contracts -->
```go
func ExportClient(ctx context.Context, source *manifest.Manifest, dir string) (typescript.Report, error) {
	return typescript.Generate(ctx, source, typescript.Options{
		Dir:     dir,
		OpenAPI: openapi.Options{Title: "Consumer", APIVersion: "1"},
	})
}
```

Inputs: `ctx context.Context`, `router *foundryhttp.Router`, `realtime websocket.ClientDescription`, `notices *notifications.Registry`, `tables *datatable.Registry`, `catalog *i18n.Catalog`, `frontend fs.FS`, `publicConfig []manifest.PublicSetting`, `permission auth.PermissionDescription`, `dynamic`, `labelSchema`, `ownerIndex` and `quotedFloats` (each a `contract.Schema`).

Pass every registered contract input to one build:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/contracts.go#manifest-sources -->
```go
return manifest.Build(ctx, manifest.Sources{
	HTTP:          router,
	Realtime:      &realtime,
	Notifications: notices,
	Tables:        tables,
	Catalog:       catalog,
	Frontend:      frontend,
	PublicConfig:  publicConfig,
	Permissions:   []auth.PermissionDescription{permission},
	Schemas:       []contract.Schema{dynamic, labelSchema, ownerIndex, quotedFloats},
})
```

Export and freshness checks must use the same source selection and generation
options. A partial registry produces a partial client; use a separate output
directory when that is intentional.

`typescript.Render(source)` and `openapi.Render(source, options)`
also return bytes without publishing. An application export command can save
`source.JSON()` and use the framework CLI:

```sh
foundry contracts --manifest public-contract.json --dir frontend/src/generated \
  --title 'Shop API' --api-version 1
foundry contracts --manifest public-contract.json --dir frontend/src/generated \
  --title 'Shop API' --api-version 1 --check
```

Instead of hand-writing that export command, mount the built-in one. It resolves
the sources from the application when it runs:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/guide_export.go#export-command -->
```go
func ClientExportCommand(sources typescript.Sources) (cli.Declaration, error) {
	return typescript.ExportCommand("contracts:export",
		openapi.Options{Title: "Consumer", APIVersion: "1"}, sources)
}
```

`typescript.Sources` is a callback receiving `context.Context` and
`foundation.Resolver`. Resolve the router, realtime description and other
registered sources from the application in that callback. Register the declaration
with the application's CLI commands, then run
`app contracts:export --dir frontend/src/generated [--prefix contracts] [--check]`.

The default output is the client entry `contracts_foundry.gen.ts`, the shared
runtime modules it imports (`contracts_runtime_foundry.gen.ts` and
`contracts_runtime_realtime_foundry.gen.ts`), `contracts_manifest_foundry.gen.json`
and `contracts_openapi_foundry.gen.json`. `--prefix` changes their shared prefix.
Import an entry module; the runtime modules' exports are not a stable API. There
are no timestamps, absolute source paths or runtime npm imports in the generated
modules. They require ES2022 and DOM types. Enable `strict`,
`exactOptionalPropertyTypes` and `noUncheckedIndexedAccess` in the consuming
project; the modules also compile with `isolatedModules` and
`verbatimModuleSyntax`. `typescript.Render` still returns one self-contained
module with the runtime inlined.

Client JSON limits count containers, values and object names, matching Go. For
example, `{"key":"value"}` uses three nodes; a two-node budget rejects it on
both encode and decode. Byte, depth and schema-work limits remain independent.

<a id="recipe-required-labels"></a>
### Require field labels

Set `RequireFieldLabels: true` in the sources to make `manifest.Build`, and so
the export command and its `--check` mode, refuse a validated request field
without a label key. It is off by default and does not change the manifest. Each
finding names the route, the request location and the field path:

```text
contracts: [label-untranslated] route admins.create body field /email: has no label; add `client:"label=<message key>"` to the field's struct tag, or wrap a handwritten field with validation.WithLabelKey. Foundry guide: developer-tooling-and-testing#contract-labels
```

A comparison needs a label on both of its fields. A static `validation.WithLabel`
name alone is not a label key, because it cannot be translated. Rules on a whole
value or on collection items need no label of their own. At most 100 fields are
listed and the rest are counted.

<a id="recipe-type-json-schema"></a>
### Standalone JSON Schema for one contract

When a tool definition (such as an MCP tool), a form builder or an external
validator needs a JSON Schema for one Go contract type without building a full
client manifest, call `openapi.JSONSchema`:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/guide_export.go#type-json-schema -->
```go
func PayloadJSONSchema(ctx context.Context, catalog *i18n.Catalog) ([]byte, error) {
	schema, err := PayloadJSON().Description()
	if err != nil {
		return nil, err
	}
	return openapi.JSONSchema(ctx, schema, catalog)
}
```

`openapi.JSONSchema` renders a deterministic Draft 2020-12 JSON Schema document
(`"$schema": "https://json-schema.org/draft/2020-12/schema"`). The root type's
schema members appear at the top level (matching its OpenAPI component,
including `x-foundry-type-id` and presentation extensions), and `"$defs"` holds
only the definitions reachable from the root through `#/$defs/<name>`
references; the root itself appears in `"$defs"` only when a reachable type
refers back to it.

Pass `nil` for `catalog` when the schema declares no label or help keys. When
any field declares a label or help key, pass the application's `*i18n.Catalog`;
`JSONSchema` checks those keys with the same `label-untranslated` rule as
`manifest.Build` without embedding or copying the catalog's message
definitions.

<a id="recipe-select-surfaces"></a>
## Portal surfaces

An application with several portals declares one surface per portal, so each
bundle carries only its own operations, channels and schemas:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/surfaces.go#portal-surfaces -->
```go
var PortalSurfaces = []typescript.Surface{
	{Name: "browser", Routes: []foundryhttp.RouteID{"browser"}, Auth: &typescript.SurfaceAuth{Guard: "browser_accounts", Login: "browser.login", Refresh: "browser.refresh", Logout: "browser.logout", Profile: "browser.profile", Identifier: "login_id"}},
	{Name: "members", Paths: []string{"/members"}},
	{Name: "live", Routes: []foundryhttp.RouteID{"account.show"}, Channels: []websocket.ChannelID{"updates"}, Guards: []auth.GuardName{"client_accounts"}},
}
```

`typescript.Options.Surfaces` takes the same declarations. Each surface publishes
`contracts_<name>_foundry.gen.ts` beside the full entry, with the same API
restricted to its selection, which combines four kinds of entry:

- `Routes` and `Channels` select the ID itself and every ID continuing it after
  a dot: `admin` selects `admin.login` and `admin.orders.list`, not
  `administration.list`.
- `Paths` selects routes below a literal path prefix by whole segments:
  `/api/admin` selects `/api/admin/orders/{id}`, not `/api/administration`. A
  prefix has no parameters or trailing slash, and `/` selects every route. This
  suits applications whose route IDs are named by feature rather than portal.
- `Guards` selects every channel declared for a guard, such as
  `websocket.Private(id, rooms, adminGuard, authorize)`, so a portal picks up its
  guard's new channels without listing them. The guard must guard some route or
  channel in the manifest, but need not have a channel yet. Public channels have
  no guard; select them by ID. Operations are selected by path or ID, since a
  portal's login and refresh routes are public.

The embedded manifest is a projection (`manifest.Manifest.Project`) containing:

- the selected operations and channels and the schemas they reach;
- the tables explicitly named by selected operations' `TableOperation` bindings,
  together with those tables' schema dependencies;
- notifications' inbox deliveries, and realtime deliveries on selected channels;
- built-in errors plus the application definitions referenced by selected
  operations, and their reachable details schemas;
- the enums that those schemas use, and those that no schema uses;
- the application-wide locales, permissions, public browser settings and explicit
  schemas.

Every entry describes all messages, because routes do not tell which texts a
portal shows. At run time the client reads only the plural rule of a message, so
a bundler leaves all other message definitions out of an application that uses
neither `manifestJSON` nor `contractMetadata()`. The generated client never
contains the texts themselves: import only the catalogue files that a portal
shows.

Metadata-only tables remain available in the full manifest; a selected surface
retains a table only through an explicit operation binding.

`contractMetadata()` returns that projection. Schema names are the full
manifest's in every entry, and identity brands and runtime classes come from the
shared modules, so values pass between entries of one directory. A surface
without channels neither imports the realtime module nor exports
`createRealtime`. Surface names follow the prefix pattern and are unique ignoring
case. `manifest`, `openapi` and names beginning with `runtime`
are reserved, and at most 64 surfaces are allowed. Every `Routes`, `Channels`
and `Paths` entry must select something, every guard must be known, and a
surface must contain an operation or a channel. Removing a surface removes its
file.

The runtime modules have no top-level side effects, so bundlers drop the runtime
features an application does not import.

The remaining bundle cost is the core runtime: lossless codecs, request validation and
the HTTP invoker.

To publish the generated directory as a workspace package, map the entries
through `exports` and block the runtime modules, which entries import by
relative path:

```json
{
  "exports": {
    ".": "./dist/generated/contracts_foundry.gen.js",
    "./portal/runtime": null,
    "./portal/runtime*": null,
    "./portal/*": "./dist/generated/contracts_*_foundry.gen.js"
  },
  "sideEffects": false
}
```

Node's `*` matches at least one character, so `./portal/runtime*` does not block
`./portal/runtime`; keep both keys. Keep the pattern under a subpath such as
`./portal/`, since a bare `./*` would also expose every other file of the
package. `sideEffects: false` lets a bundler resolve a shared name such as
`APIError` imported from the full entry straight to the runtime module, without
the full entry's operation table.

<a id="recipe-portal-entries"></a>
### Consume portal entries

`full` is the entry module `./contracts_foundry.gen.js` and `members` the portal entry `./contracts_members_foundry.gen.js` that the `members` surface above generates. The operation, schema and field names in the TypeScript blocks of this guide (`membersIndex`, `itemsEcho`, `Clientcontracts_Payload` and their fields) belong to the example application's generated client and stand for your own; `sdk` is its entry module, `import * as sdk from "./contracts_foundry.gen.js"` (the path of the generated file in your client source). A portal entry restricts the same API to its selection:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/surfaces.ts#portal-entries -->
```typescript
export function listMembers(api: members.API): Promise<full.Operations["membersIndex"]["response"]> {
  // A surface exposes only its selected operations, and its schemas keep the
  // full entry's names and identity brands.
  return api.membersIndex({});
}

export function isAPIError(error: unknown): boolean {
  // Runtime classes come from the shared modules, so every entry has one class.
  return error instanceof full.APIError && error instanceof members.APIError;
}
```

## Operation documentation, examples and servers

Document an endpoint with `http.Documentation(http.RouteDocumentation{Summary,
Description, Tags, Deprecated})` as a route option. Documentation is
bounded (`MaxRouteSummaryBytes`, `MaxRouteDescriptionBytes`, `MaxRouteTags`),
never changes routing or access, and is exported with the manifest. OpenAPI
receives `summary`, `description`, `tags` (plus a sorted top-level tag list) and
`deprecated`; the TypeScript `API` interface receives the summary and description
as TSDoc, with `@deprecated` for a deprecated route. The route ID remains the
OpenAPI `operationId`.

`http.BodyExample(endpoint, value)` and `http.ResponseExample(endpoint, value)` take values of the
endpoint's own request and response types and encode them immediately through
the same JSON contracts, so an example can never disagree with the declared
schema; an example that fails its contract makes the endpoint invalid. OpenAPI
publishes them as the media type `example`. `openapi.Options.Servers` adds
server entries: absolute `http`/`https` URLs without credentials, query or
fragment, or paths such as `/api`.

<a id="recipe-openapi-bounds"></a>
## Validation bounds in OpenAPI

OpenAPI states the plain bounds of the operation's own rules as standard keywords,
so Swagger UI and other generators see them: `Min` and `Max` as `minimum` and
`maximum`, `MinLength`, `MaxLength`, `MaxBytes` and `Password` as `minLength` and
`maxLength`, `MinItems` and `MaxItems` as `minItems` and `maxItems`, and
`NonBlank` as `minLength` 1. They stand beside the `$ref` of a parameter, a form
field or a property of a request DTO, also for list items and nested DTOs. The
page size of a paginated list gets the limits of its configuration.

A property of a request DTO has no such keyword when the DTO also appears
elsewhere in the document, such as in a response, or when the operations that send
it do not all have the same bounds for the whole DTO: one component describes
every place that refers to it. Declare a separate request DTO when partners need
the limits. Conditional rules, decimal bounds and your own rules are never
keywords, and neither are bounds of a value whose URL or form text has a custom
syntax (`http.DescribeURL`): that text can be longer or shorter than the value. An
operation with a preparation hook (`http.PrepareEndpoint`) has bounds for its path
parameters only: its rules judge the query, header and body values that the hook
returns, which can differ from what was sent. `x-foundry-validation` on the
operation always holds the complete rules.

## Ownership, checking and recovery

The shared generator publisher owns every generated file through a version 2
`.foundry-gen.json`. Keep it with the generated outputs. This client directory
must be separate from directories owned by Go generation. A prefix rename
deletes obsolete, unchanged owned files; unrelated files remain untouched.
Edited, orphaned, symbolic-link or conflicting outputs are rejected. The input
manifest is limited to 16 MiB; each artifact is limited to 48 MiB, enough for a
client module that embeds the largest accepted manifest.

`--check` is read-only, including on first use and after interruption. Ordinary
publication recovers an interrupted batch through the existing confined,
hash-checked journal. Recovery alone uses:

```sh
foundry generate --recover --dir frontend/src/generated
```

The client journal cannot authorize writes to application Go sources. Individual
replacements are atomic; the entire set is recoverable rather than one atomic
filesystem transaction. See [generator ownership](model-generation.md#commands-and-ownership)
for process guards, retained backups and edit-conflict handling.

<a id="recipe-wire-values"></a>
## Values and wire precision

Generated `Operations` and `ContractTypes` expose the public types. Operation
methods use registered IDs converted to stable camel-cased names, for example
`items.echo` becomes `api.itemsEcho(request)`. Schema symbols use the Go type's
own name, including generic arguments (`Page_Invoice` for `Page[Invoice]`,
`List_Invoice` for `[]Invoice`), without its package path, so moving a package
keeps its names. When two types share a name, both are qualified with trailing
package path elements (`Billing_Invoice`, `Archive_Invoice`); names that would
shadow a declaration of the generated TypeScript module, such as `Map` or
`Payload`, are qualified the same way. A type for which no readable name can be
used gets a stable digest name (see
[Readable, deterministic names](#readable-deterministic-names)). Adding a
same-named type can therefore rename an existing symbol; clients that must be
immune to that select types by identity, for example
`ContractTypes["example.com/app/billing.Invoice"]`.

| Go contract | TypeScript value | JSON wire |
| --- | --- | --- |
| Narrow integer, float32/64 | `number` with declared bounds | JSON number |
| 64-bit integer, native 64-bit int/uint | Decimal `string` | Exact JSON integer token |
| `json.Number` | Numeric `string`, exponent retained | Exact JSON number token |
| Exact decimal | `string` | JSON string |
| UUID/model ID | Branded `string` by full source identity | JSON string |
| Natural string key | `string` | JSON string |
| Date/time/interval | `string`, original precision retained | JSON string |
| `[]byte` | Canonical base64 `string` | JSON string |
| Optional field | Property may be omitted | Omitted property |
| Nullable field | Value may be `null` | JSON null |

Required nullable fields must still be present. An optional field's explicit
`undefined` is rejected. `json:",string"` retains its quoted wire behavior while
the client uses the underlying semantic value. Quoted integers use decimal
digits with an optional minus sign for signed types. The decoder rejects
surrounding whitespace, leading zeros, plus signs, fractions and exponents.
Go and the SDK can accept different quoted float32 spellings near overflow when
the decimal has hundreds of digits. Go rounds decoded values to float32 while
the SDK generally retains a JavaScript binary64 number, so a tiny negative
value can decode as negative zero in Go and remain nonzero in the SDK.
Model brands prevent mixing
identities at compile time; use `contractValue(typeID, value)` to validate and
brand an external value. Branding is not authorization.

The SDK's bounded parser and encoder preserve existing Go numeric wire formats
without passing complete payloads through JavaScript's `JSON.parse` or
`JSON.stringify`. Do not preparse transport responses: a rounded integer cannot
be recovered. `encodeContract` and `decodeContract` expose the same codecs for
standalone DTOs. Explicit dynamic JSON uses `import("./generated/contracts_foundry.gen.js").JSONNumber` for exact numeric tokens
and `JSONValue` for its tree. String-keyed maps use owned objects without inherited
properties; typed map keys retain their canonical domain syntax. An explicit map
schema without a key descriptor accepts arbitrary string names while retaining its
declared value type, nullability and wire limits in both Go and TypeScript.

The generated `Locale` type is the union of the exported locale catalog's
supported locales (`"en" | "ms"`), or `string` when no catalog is exported. A
request map keyed by `i18n.LocaleID`, such as translated slot input, is a
`LocaleMap<V>`: TypeScript rejects a locale outside the catalog, and descriptors
bind its entries with `.at(locale)` and `.element()`. The server still validates
locales against its current catalog. Received values keep `string` keys, because
a newer server may support more locales than the client was generated with; a
schema reachable from server output that contains such a map therefore has a
`...Received` variant. OpenAPI keeps its open object keys.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#wire-values -->
```typescript
export function wireValues(body: sdk.Operations["itemsEcho"]["request"]["body"]) {
  const request: sdk.Operations["itemsEcho"]["request"] = {
    path: { key: "9223372036854775807" },
    body: { ...body, large: "9223372036854775807", amount: "1234567890.12", optional: null },
  };
  return request;
}
```

A locale map is typed by its element, and `field(...).at(locale)` and `.element()` address one entry of a locale-keyed map or a list in the request body:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#locale-fields -->
```typescript
export function localeFields() {
  const titles: sdk.LocaleMap<string> = { en: "Hello", ms: "Helo" };
  const operation = sdk.operation("itemsEcho");
  const title = operation.field("body", "titles").at("en");
  const tag = operation.field("body", "tags").element();
  return { titles, title, tag };
}
```

<a id="recipe-received-values"></a>
## Tolerant server output

Deployed clients, especially mobile applications, often outlive the server
version they were generated from. Responses, error envelopes, server events and
presence payloads therefore decode tolerantly by default:

- unknown object properties are ignored and omitted from the decoded value;
- an unknown enum value decodes as an `UnknownEnumValue` carrying the schema ID
  and the raw wire value, instead of failing the whole payload;
- a map entry keyed by an unknown enum case is omitted.

Everything else remains strict: required properties, types, formats, numeric
bounds and resource limits still fail with `ContractError`. Requests and
published events are always encoded strictly, so an `UnknownEnumValue` cannot be
sent back. Each schema reachable from server output that can contain enum values
has a generated `...Received` type, used by `Operations[...]["response"]`,
`ErrorResponse` and event handlers. Narrow it before reuse:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#received-values -->
```typescript
export function receivedValues(item: sdk.Operations["itemsEcho"]["response"]) {
  const state = item.state instanceof sdk.UnknownEnumValue
    ? item.state.value
    : item.state;
  const newerLocale: string | undefined = item.titles?.["fr"];
  return { state, newerLocale };
}
```

Set `strictResponses: true` in `ClientOptions` (or `strictEvents: true` in
`RealtimeOptions`) to reject unknown properties and enum values instead.
`decodeReceived(type, input)` applies tolerant decoding to a standalone value;
`decodeContract` stays strict. Calls and realtime parse the embedded manifest
once, on first use rather than at import. Descriptor inspection parses its own
copy once, and each `contractMetadata()` call parses it again.

## Enums, schemas and error codes

<a id="recipe-enum-labels"></a>
### Enum declaration merging and label helpers

Each exported enum emits a union type and a same-named constant with `cases`
and, when labels are declared, `labels`. Label keys come from Go enum metadata.
Partial labels retain their partial mapping; wide integer cases stay strings.

An enum with [declared labels](localization.md#recipe-feature-labels) needs no
registration. With a `Catalog`, `manifest.Build` adds the definition of each such
enum that the exported types, parameters and table filters use, and `cases` keeps
the order of the Go constants. Every label then needs a translation in each
enabled locale, like [all other labels](developer-tooling-and-testing.md#contract-labels).
A portal entry has only the enums that it uses. List a definition in
`Sources.Enums` for an enum that nothing exported uses, or to keep the source
order of one without labels, whose `cases` are otherwise sorted by value.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#enum-labels -->
```typescript
export function enumLabels(state: sdk.Status | sdk.UnknownEnumValue, messages: sdk.ValidationMessages) {
  const choices = sdk.Status.cases;
  const label = sdk.enumLabel(sdk.Status.labels, state, key => sdk.formatMessage(messages, key));
  return { choices, label };
}
```

`enumLabel` accepts string or numeric enum values, including integer filter values
encoded as strings. It looks up the supplied mapping without limiting it to the
closed `cases` list. An empty label key is present and goes to the translator.
Unmapped cases use their raw string representation; `UnknownEnumValue` retains
its lossless raw text. Do not replace generated metadata with a frontend label map.

<a id="recipe-schema-handles"></a>
### Named schema constants and brand identities

Use the permitted portal entry's schema handles for runtime snapshots, standalone
codecs and value validation. Keep missing and invalid bootstrap snapshots distinct
in application state. Decode only an explicit public DTO; never serialize server
configuration or duplicate its defaults.

Each entry module exports `schemas`, a frozen map of declared schema names to their Go type-path strings, filtered to types reachable by that surface:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#schema-handles -->
```typescript
export function schemaHandles(input: string) {
  const decoded = sdk.decodeContract(sdk.schemas.Clientcontracts_Payload, input);
  const checked = sdk.contractValue(sdk.schemas.Clientcontracts_Payload, decoded);
  const encoded = sdk.encodeContract(sdk.schemas.Clientcontracts_Payload, checked);
  const descriptor = sdk.schema(sdk.schemas.Clientcontracts_Payload);
  return { decoded, encoded, descriptor };
}
```

`newIdentity<Owner>(owner, id?)` brands a UUID string as `Identity<Owner>`. When `id` is omitted, it generates a fresh UUID v4 via `crypto.randomUUID()`. It validates canonical UUID syntax (any version, any letter case) and rejects the nil UUID.

### Application error codes

Each client exports an `ErrorCode` constant and type for its projected catalog.
Full clients include all registered definitions. Portal entries retain built-ins
and application errors referenced by their selected operations, even when the
application has no detailed errors. Regeneration can remove previously exported
members: remove the unused import/access, or declare the error on an operation
the portal really uses.

For example, a client can use a built-in code:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#validation-error-code -->
```typescript
export function isValidationFailure(error: unknown): boolean {
  return error instanceof sdk.APIError && error.code === sdk.ErrorCode.ValidationFailed;
}
```

Error codes defined in the manifest are transformed to PascalCase keys (e.g. `validation_failed` → `ValidationFailed`). If two error codes in the manifest collide on the same PascalCase key, code generation fails with a conflict error.

Each operation has the union of its errors at `Operations[...]["error"]`, and
`isOperationError` narrows a caught error to it. Every entry exports the guard for its
own operations. See [client narrowing](http-application-errors.md#recipe-client-narrowing),
also for code that handles the errors of any operation. The client has checked
`error.response` before it throws an `APIError`, so do not test its fields by hand.

### Strict operation errors

Manifest v14 carries optional `error_presentation` metadata on a strict
operation. Its `shape` refers to a closed object with one required string
property. Its `map` contains 17 framework sources on a strict operation, or
22 when the operation supports idempotency. The operation's `errors` list continues to reference the framework sources and its
direct declarations. A mapping-only target enters the error catalogue and the
selected portal's projection. It does not become a direct handler error.
`no_store: true` records an effective cache policy.

OpenAPI describes the legal wire codes at each HTTP status and omits content
for HEAD. Shared statuses admit the headers their producers can send. For
example, an idempotent 503 can carry `Retry-After` from overload, idempotency or
maintenance, or omit it. `APIError.retryAfterSeconds` has the wait in seconds,
from 1 through 86,400, which is the longest that rate limits, sign-in locks and
maintenance can ask for. It is `undefined` without the header or with another value.

Generated TypeScript uses each operation's legal status/code combinations for
both decoding and `isOperationError` narrowing. A valid body-bearing error
produces an `APIError` shared by the full and projected client entries. The
`response` contains the operation's declared property, such as `code` or
`reason`. Two scopes can use the same DTO with different mappings. If both
operations allow the same status and bytes, either guard can recognize that
response.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/error-shape.ts#strict-client-narrowing -->
```typescript
export function retryService(error: unknown): boolean {
  if (!sdk.isOperationError("serviceProbe", error)) return false;
  return error.response.code === "temporarily_unavailable" && error.status === 503;
}
```

The decoder requires JSON with exactly one occurrence of the required member
and checks its value against the received status. Wrong media types, duplicate
or extra members, an unexpected code, or an exceeded response budget produce a
`ResponseContractError` carrying the received status. The checks also apply
when `strictResponses` is disabled. HEAD keeps its bodyless contract.

Strict decoding reads the body once and bounds accepted bytes and JSON work.
Sixty-four consecutive empty chunks fail the operation. A custom transport
must let a pending body read finish when the caller's signal aborts or the
runtime calls `close()`. The runtime invokes the response closer once.
`requestTimeoutMs` bounds the wait for headers. Use the caller's signal to
cancel a body read.

An error decoder never retries a mutation. Follow the server's replay policy
and retain the same key and input when reconciling an idempotent submission.
Only committed successes and allowlisted headers are retained. Current
admission failures and duplicate waits use the current request's error
presentation. A stricter success budget can make an older result unreadable.
That key then reports unavailable without running the committed handler again.
[Roll out strict HTTP errors](../compatibility.md#strict-http-error-presentation)

<a id="recipe-table-bindings"></a>
### Typed datatable descriptors

Generated entry modules export a frozen `tables` registry for surfaces that define datatables, together with typed identifiers and row helper types. `api` is the generated client (`sdk.API`); the table IDs (`reports.members`, `reports.orders`) belong to the example application:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/table-bindings/types.ts#table-registries -->
```typescript
export function query<Id extends sdk.QueryTableId>(api: sdk.API, id: Id, input: sdk.TableQueryInputs[Id]): Promise<sdk.TableQueryOutputs[Id]> {
  return sdk.tableQueries[id](api, input);
}
export function exportTable<Id extends sdk.ExportTableId>(api: sdk.API, id: Id, input: sdk.TableExportInputs[Id]): Promise<sdk.TableExportOutputs[Id]> {
  return sdk.tableExports[id](api, input);
}
export function download<Id extends sdk.DownloadTableId>(api: sdk.API, id: Id, input: sdk.TableDownloadInputs[Id]): Promise<sdk.TableDownloadOutputs[Id]> {
  return sdk.tableDownloads[id](api, input);
}
```

Each descriptor in `tables` carries:

- `id`: unique table identifier string.
- `columns`: readonly array of `TableColumn<Row>` with `name` typed strictly as `keyof Row & string`, the `label` message key, `kind` derived from Go `datatable.ColumnKind`, `nullable`, `sortable`, `searchable`, `exportable`, and declared filter `operators`. Enum columns carry `kind: "enum"` and reference the enum's value object through `enum`. Read allowed values from `column.enum.cases` and optional label keys from `column.enum.labels`. Integer enums use numbers up to 32 bits and decimal strings for wider integers. Without registered enum metadata, the value object carries schema-owned cases without labels.
- `defaultSort`: readonly array of `TableSort<keyof Row & string>`.
- `exports`: boolean flag indicating whether the table supports export operations.

Read the allowed values and label keys of a table's enum columns:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/table-bindings/types.ts#table-enum-metadata -->
```typescript
export function tableEnumChoices() {
  const choices: { value: string | number; label: string }[] = [];
  for (const column of sdk.tables["reports.numeric_levels"].columns) {
    if (column.kind !== "enum") continue;
    switch (column.name) {
      case "level":
        for (const value of column.enum.cases) {
          choices.push({ value, label: sdk.enumLabel(column.enum.labels, value, key => key) });
        }
        break;
      case "wideLevel":
        for (const value of column.enum.cases) {
          choices.push({ value, label: sdk.enumLabel(column.enum.labels, value, key => key) });
        }
        break;
    }
  }
  return choices;
}
```

Enum label resolution follows the [enum label owner](#recipe-enum-labels).

A table's row type is a DTO declared with `//foundry:dto role=row`; its
descriptor and the generated row type are the same as for any response DTO, and
only the Go-side column bindings differ (see the [datatable guide](datatable.md)).

Declare associations in Go with `datatable.QueryEndpoint`, `BindTicketExport`,
`BindFileExport`, and `DownloadEndpoint`. These helpers attach
`contract.TableOperationBinding` to the endpoint. Scoped or unrelated route IDs
work because route names and shared schemas have no association semantics.
Unannotated routes do not create table helpers.

Each table has at most one query, export, and download operation across the full
manifest. Ticket and direct-file exports share the export slot. Manifest Build
and Decode reject conflicting slots and invalid payload contracts before export.
Queries use the exact table request and a plain canonical numbered page response;
status-tagged response alternatives are not a canonical page. A custom object
with only a `data` array is insufficient.

The metadata registry has the mapped type `Tables`. `TableRow<Id>` and
`TableReceivedRow<Id>` index separate declared and received row maps; received
rows admit unknown enum values. `TablePageReceived<Row>` derives from the
canonical pagination schema, including non-null data, links, and lossless counts.
`TableMetadata<Row>` contains columns, sort, ID, and export capability. Its optional
`filters` lists what the table filters by beside its columns (`Spec.Filters` and
`Spec.RequestFilters`): name, message key of the label, kind, operators and enum cases.
Render them next to the column filters and send the name as the filter's `column`.
Call operations through `tableQueries`, `tableExports`, and `tableDownloads`.
Each registry is one mapped type over its own table IDs, preserving correlation
when indexed by a generic ID. There are no operation methods on `tables`.
A missing slot has no key in its operation registry. `tableExportKinds[id]` is
`"ticket"` or `"file"`, narrowed per exporting table. Tickets retain the exact
application response; files and downloads return `FileResult`, whose caller owns
`close()`.

Request a ticket, download the file with it, and close the file when the caller is done:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/table-bindings/types.ts#table-download -->
```typescript
export async function downloadMembers(api: sdk.API, use: (file: sdk.FileResult) => Promise<void>): Promise<void> {
  const ticket = await sdk.tableExports["reports.members"](api, { body: { format: "csv", request: {} } });
  const file = await sdk.tableDownloads["reports.members"](api, { query: { ticket: ticket.url, format: "csv" } });
  try {
    await use(file);
  } finally {
    await file.close();
  }
}
```

Helpers retain the complete operation input, including required path and query
fields. They do not parse ticket URLs, issue automatic downloads, or retry tickets.
Client projections retain only tables named by selected bindings. Selecting a
public download route alone retains metadata and a `tableDownloads` entry; selecting a
ticket export does not implicitly include its download. Metadata-only tables
remain in the full client. `exports` describes server capability, so check operation-registry key
availability in the selected client before offering an action.

Uniform application adapters can use a checked optional export view without
weakening the generated registries. `api` is the generated client, `tableMemory` the application's own store of remembered table state, and the `ContractTypes` keys name the example application's Go types:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/table-bindings/types.ts#table-adapter -->
```typescript
type Request = sdk.ContractTypes["github.com/weiloon1234/Foundry-Go/datatable.Request"];
type TableExportRequest = sdk.ContractTypes["foundry.test/consumer/clientcontracts.TableExportRequest"];
type TableExportResource = sdk.ContractTypes["foundry.test/consumer/clientcontracts.TableExportResource"];
type ExportFormat = TableExportRequest["format"];
type TablePage<Row> = sdk.TablePageReceived<Row>;
interface TableMemory { readonly page: number }
interface StoreApi<T> { getState(): T }
interface TableSource<DeclaredRow, ReceivedRow = DeclaredRow> {
  readonly metadata: sdk.TableMetadata<DeclaredRow>;
  query(request: Request, signal?: AbortSignal): Promise<TablePage<ReceivedRow>>;
  readonly export: ((format: ExportFormat, request: Request) => Promise<TableExportResource>) | undefined;
  readonly memory: StoreApi<TableMemory> | undefined;
}
type AdminExportTransports = {
  readonly [Id in sdk.QueryTableId]?: (client: sdk.API, input: { readonly body: TableExportRequest }, options?: sdk.CallOptions) => Promise<TableExportResource>;
};
const exportTransports: AdminExportTransports = sdk.tableExports;
export function adminTable<Id extends sdk.QueryTableId>(api: sdk.API, tableMemory: StoreApi<TableMemory>, id: Id): TableSource<sdk.TableRow<Id>, sdk.TableReceivedRow<Id>> {
  const descriptor = sdk.tables[id];
  const exportCall = exportTransports[id];
  return {
    metadata: descriptor,
    query: (request, signal) => sdk.tableQueries[id](api, { body: request }, signal ? { signal } : {}),
    export: exportCall ? (format, request) => exportCall(api, { body: { format, request } }) : undefined,
    memory: tableMemory,
  };
}
```

The assignment rejects incompatible export protocols on query tables. The app
owns its UI state and ticket handling. The independent
[complete adapter fixture](../../tests/fixtures/consumer/clientcontracts/testdata/table-bindings/types.ts)
checks the declared/received row relationship, exact outputs, and absent keys.

Surfaces without tables omit the `tables` constant. The framework runtime remains strictly decoupled from UI and state management libraries (such as Zustand, table sources, or display formatters).

### Readable, deterministic names

TypeScript contract generation names types with human-readable, deterministic identifiers:

- **Entity IDs**: `model.ID[T]` produces `<Entity>ID` (e.g., `OrderID`, `UserID`). When cross-package type name collisions occur, names qualify with package elements (e.g., `Reporting_MemberID`, `Consumer_MemberID`, `Models_UserID`).
- **Anonymous Structs**: An anonymous struct held by a field produces `<Owner><Field>`, from the field's JSON name. An element of a `[]struct{...}` or `[N]struct{...}` field takes that name without its trailing `s`, or with `Item` added when it does not end in `s` (e.g., `ReportItem` for `report.items []struct{...}`). The element and its slice or array get digest names instead when the package path of the holding struct sorts after `go:`, as `myapp/report` does, and can get them when the holding struct is anonymous.
- **Collections**: Generic slice and map kinds produce deterministic identifiers:
  - `[]T` → `List_<T>` (e.g., `List_Filter`, `List_String`)
  - `[N]T` → `Array_<N>_<T>` (e.g., `Array_2_String`)
  - `map[K]V` → `Map_<K>_<V>` (e.g., `Map_Int64_String`, `Map_Status_String`)
  - `i18n.LocaleMap[V]` → `LocaleMap_<V>` (e.g., `LocaleMap_String`)
  - `value.Nullable[T]` → `Nullable_<T>`
- **Form, multipart and query inputs**: they have no exported name. Name one yourself beside the call: `type ProfileUpload = Operations["uploadsProfile"]["request"]["body"]`.
- **Reserved Primitives**: When Go primitive wrappers clash with reserved global types, deterministic names apply (e.g., `GoString` for Go `string`, `GoError` for Go `error`).
- **Digest names as last resort**: A type gets a digest name when no readable name can be used: each candidate collides, is reserved or is over 64 bytes, or the type is unnamed and none can be derived from its shape or holder, as for a `[]byte` or `any` field or an anonymous struct that a field holds through a pointer, `value.Optional`, `value.Nullable`, an unnamed map or a nested slice.

<a id="recipe-request-headers"></a>
## Typed request headers

Declared application headers appear in the generated operation's `headers`
member, using canonical wire names. The member is required when any header is
required; optional fields preserve omission. Operations without declared headers
keep their existing request signature. For the
example endpoint that declares a `q` query field, an `X-App-Version` header and an `X-Sequence` header holding an int64, the generated request accepts:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#request-headers -->
```typescript
export async function requestHeaders(api: sdk.API) {
  await api.headersInspect({
    query: { q: "active" },
    headers: { "X-App-Version": "2.4.0", "X-Sequence": "9223372036854775807" },
  });
}
```

Scalar types remain concrete: wide integers use lossless strings, identifiers
retain their owner brands, and enums retain their cases. Empty string, zero and
false are supplied values. Omission is distinct from null or explicit undefined;
invalid supplied values fail before transport. Keys are exact and case-sensitive
in this typed object, so `x-app-version` is rejected rather than treated as an alias.

The client uses scalar formatting without URL escaping. Values must contain
ASCII text, with HTAB allowed inside the value. Leading/trailing spaces or tabs,
controls and non-ASCII text are rejected; custom formatters are never silently
trimmed. `limits.Headers` bounds each value and the aggregate canonical-name plus
value bytes, as well as fields and values. Raw transport headers do not count
against this declared subset.

`ClientOptions.headers` and `CallOptions.headers` still carry raw credentials and
other transport headers. A raw name matching any declared header is rejected
case-insensitively, even if the optional typed field was omitted. Typed values
cannot override authentication, Content-Type or Idempotency-Key. The transport
receives an owned lowercase header map; caller objects are unchanged.

Validation uses semantic values under `headers`, alongside `path`, `query` and
`body`. `operation("headersInspect").field("headers", "X-App-Version")` exposes the
same field and `/headers/X-App-Version` issue path. Preparation and custom rules
retain incomplete-validation reports. Projected clients retain types used only
by headers.

OpenAPI emits each application header with `in: header`, its scalar schema and
requiredness, `style: simple`, and `explode: false`. The parameter description
records ASCII framing, duplicate-line rejection and the declared budgets.
Authentication schemes and Idempotency-Key remain separately owned. Configured
proxy and third-party middleware inputs must not be declared as application
headers; the static reserved-name policy does not infer those application choices.

## Injected HTTP transport

`createClient(transport, options)` owns endpoint paths, query defaults/cardinality, typed request headers,
JSON, URL-encoded form and multipart encoding, declared status checks, payload limits and errors.
The transport owns network I/O, credentials and cancellation. Use the optional
`fetchTransport` exported by every generated client entry when Fetch and Web
Streams are available.

The doc comment of each `API` method, which an editor shows on hover, states the
HTTP method, the path, who may call it and the error codes that the application
declares for it, for example
`PUT /pages/{page}. Guard admin with scope and permission pages.manage. Errors: pages.slug_taken.`

<a id="recipe-fetch-transport"></a>
### Connect Fetch

Pass the transport to `createClient`; the credentials option decides whether the browser sends cookies:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/fetch-transport.ts#fetch-client -->
```typescript
export function browserClient() {
  const transport: HTTPTransport = fetchTransport;
  return createClient(transport, { credentials: "include" });
}
```

<a id="recipe-upload-progress"></a>
### Show upload progress

Fetch cannot tell how much of a request was sent. Pass `onUploadProgress` to the
call, and `fetchTransport` sends this one request with `XMLHttpRequest`:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/fetch-transport.ts#upload-progress -->
```typescript
type ProfileUpload = Operations["uploadsProfile"]["request"]["body"];

export function uploadProfile(api: API, body: ProfileUpload, bar: HTMLProgressElement): Promise<UploadReply> {
  return api.uploadsProfile({ body }, {
    onUploadProgress: ({ sent, total }) => {
      bar.max = total;
      bar.value = sent;
    },
  });
}
```

`total` is the size of the whole request body in bytes. A multipart body includes
its framing, so `total` is a little more than the size of the file. `sent` goes from
0 to `total`. The server still has to answer after that, so wait for the promise
before you show success. If the access token had to be renewed, the request is sent
again and `sent` starts at 0 again. An error that the callback throws is reported to
the page like any error of an event listener, and the upload goes on.

The result, its limits, the errors, `signal` and the credentials are the same as
without the callback. The callback is never called, and the request still works:

- for a JSON, form or stream body; only a multipart body, a `Blob` and raw bytes report;
- for an operation that answers with a file, an event stream or a redirect;
- with `credentials: "omit"`;
- where `XMLHttpRequest` does not exist, for example in Node.js or a service worker.

Show a bar without a value until the first call. For an upload to another origin the
browser always sends a CORS preflight when progress is reported, so that origin must
allow it. A custom transport receives the callback as `HTTPRequest.onUploadProgress`,
with the response limit in `maxResponseBytes`, and may ignore both.

### Transport behavior

`fetchTransport: HTTPTransport` forwards the method, headers, body, abort signal
and credentials. It sets `duplex: "half"` only for a `ReadableStream` request
body. Responses stream without buffering or decoding. The exception is an upload
with `onUploadProgress`: the browser collects its whole answer first, up to the
response limit. Iteration cancels the reader and releases its lock on exit.
`close()` cancels an active reader, or an unlocked response body before iteration;
the iterator releases an active reader's lock when it exits. A response without a
body yields no chunks.

`ClientOptions.requestTimeoutMs` sets the Fetch time limit from sending a request
to receiving response headers. The default is 30,000 milliseconds; `0` disables
it. Values must be whole milliseconds from 0 through 2,147,483,647. Configure a
portal through `createPortalSession(fetchTransport, { clientOptions: {
requestTimeoutMs: 15_000 } })`, or pass the option directly to `createClient`.
The limit applies only when the request body is absent or a string. Blob uploads
and ReadableStream request bodies are exempt. The timer clears when headers
arrive; response body streaming still uses the existing byte limits. Caller
`signal` cancellation works both before headers and during response streaming.

A timeout aborts Fetch and rejects with a native `DOMException` whose `name` is
`"TimeoutError"`. For GET/HEAD its message is `"Request timed out before response
headers"`; other methods add `"; outcome is unknown"`. This is a transport failure,
not an `APIError` or proof that a mutation was rolled back. Reconcile an unknown
outcome before retrying. The runtime never retries a timeout: authentication retry
requires an actual 401 response. Other Fetch failures and caller abort reasons
retain their identity.

Custom transports receive `HTTPRequest.requestTimeoutMs` and must implement this
header deadline and the same body exemptions themselves. Direct `fetchTransport`
calls use the same default when the field is absent.

The adapter forwards `HTTPRequest.redirect` and falls back to `"error"` when it
is absent. Generated clients declare `"follow"` for ordinary operations
and `"manual"` for redirect operations, so those values override the fallback.
Retain a custom `HTTPTransport` if every request must reject
redirects.

To inject a custom transport, pass any `HTTPTransport` to
`createClient` or `createPortalSession`. It supplies raw response bytes or text
and a `close()` method under the same contract.

The framework embeds `typescript/runtime/fetch.ts` with its other runtime sources.
`typescript.Generate` and `contracts:export` publish it inside
`<prefix>_runtime_foundry.gen.ts`; the full entry and surface entries re-export
`fetchTransport`. `typescript.Render` includes it in its self-contained output.
No additional generated file is required. Keep the entry and its runtime siblings
together during publication.

Application package exports remain application-owned. To replace a local
`client/src/fetch-transport.ts` while preserving a package's `./fetch` import,
delete the local adapter and point that package export at the compiled entry:

```json
{
  "exports": {
    "./fetch": {
      "types": "./dist/generated/contracts_foundry.gen.d.ts",
      "import": "./dist/generated/contracts_foundry.gen.js"
    }
  }
}
```

Call options accept an `AbortSignal` and headers. Shared headers and credential
mode belong in client options. Configure bearer headers or cookie credentials
according to the exported access metadata; the SDK never stores login secrets.
Use the server's CSRF policy for cookie-authenticated writes. Optional auth and
required permissions remain explicit metadata, not client-side access grants.

Unknown/custom URL syntax requires an explicit `urlCodecs` adapter, except that of
[cursors](http-cursor-pagination.md), which are sent as the server wrote them. Built-in
path/query codecs validate width, enum cases, room identity, cardinality and
escaping. Signed operations require `signedURL` obtained from the server; the
SDK checks the declared origin/path/domain query and preserves the signed URL's
bytes. Following the exported link policy it accepts absolute links on the
origin of `baseURL` (none without a `baseURL`), origin-relative links (sent
below `baseURL`), permanent links when the route permits them, and declared
ignored parameters such as `utm_source`. With a path in `baseURL`, an absolute
link must carry that path and a relative link must not. It never creates
signatures or exports signing keys.

`APIError` carries the status, code and decoded error body, if present. The body
uses the framework envelope or the operation's declared strict error shape.
`ContractError` reports invalid inputs, unexpected statuses and malformed network
payloads. A failure found after the server answered (an undeclared status, a
malformed error envelope, wrong media type or a body, file or event stream that
breaks its contract) is its subclass `ResponseContractError`, carrying the received
`status` (0 when the transport reported no integer status). The request may already
have taken effect, so reconcile before retrying. Input checks that run before the
transport throw `ContractError` without sending a request. An intermediary
returning HTML or a mismatched error code/status cannot silently become a typed DTO. Transport failures remain transport failures. No
automatic mutation retries occur in `createClient` itself. A cache adapter must resolve a JSON `304` to
its stored representation and successful status before returning it to the SDK.

Forward every request field. `redirect` is `"manual"` for redirect operations and
`"follow"` otherwise; `duplex` is `"half"` when a raw body is a stream, which
`fetch` requires for a `ReadableStream` request body.

An operation declaring several success statuses (`JSONResponses`) returns
`StatusResult<S, T>`: `{ status, body }` with `status` typed as the union of its
declared statuses, for example `200 | 201`. Other statuses are rejected.
A redirect operation (`RedirectResponse`) returns `RedirectResult<S>`:
`{ status, location }`, where `location` is the relative target on the server's
origin; the SDK never follows it and rejects absolute or scheme-relative targets.
Browser `fetch` hides a manual redirect (an `opaqueredirect` with status 0); the
SDK reports that as a `ResponseContractError` with code `opaque_redirect`, so call
redirect operations from server-side or native clients, or navigate the browser
to the endpoint directly.

An event stream operation (`EventStreamResponse`) returns `EventStreamResult<T>`,
an async iterable of frozen `{ id?, name, data, retry? }` events. Consume it once
with `for await`; the response closes when iteration ends, or call `close()`.
Event data decodes tolerantly within `limits.Response`. Framing follows
`EventSource` (comments ignored, CR/LF/CRLF lines, an unterminated final event
discarded). The SDK does not reconnect; pass the last `id` as a `last-event-id`
call header to resume. The loop also ends without an error when the server
[ends the stream before it stops](http-streams.md#server-sent-events), so an
end does not prove that the stream is complete. A HEAD operation using this response contract closes the
response and returns `undefined`.

A raw request body (`RawRequestBody`) takes `{ data, mediaType }`. `data` is a
`Blob`, `ArrayBuffer`, typed array or `ReadableStream<Uint8Array>`; `mediaType` is
one of the declared media types and may be omitted when only one is declared.
The SDK bounds the body by `EndpointLimits.Raw.Bytes`, including a stream as it is
sent. Client-side validation is skipped (`skipped: ["raw_body"]`) because the
body is opaque; the server still applies its rules.

Multipart requests use `Upload` values containing a `Blob` and filename; the SDK
encodes text, repeated values, JSON fields and files from their descriptors.
JSON fields have no filename. MIME framing counts toward the request limit.
Seekable downloads admit native `206` ranges and `304` results. A `FileResult`
owns a bounded byte stream; consume it once and call `close()` in `finally`, or
close it without consuming it. Download transfer limits include multipart range
framing and remain independent of JSON limits.

Pagination parameters, defaults, validation, response metadata and navigation
links come from the registered [HTTP pagination](http-pagination.md) endpoint.
The client does not infer public page items from persistence fields or invent
another page model.

<a id="recipe-realtime-lifecycle"></a>
## Realtime lifecycle

`createRealtime(transport, options)` accepts an already-open connection whose
negotiated protocol equals exported `realtimeSubprotocol`, and closes one that
negotiated another. `openRealtimeSocket` opens it in a browser. The kind of channel
decides who owns the connection:

| The channel | Use |
| --- | --- |
| keeps no history: its event is a hint, and the page then reads by HTTP | [`shareRealtime`](#recipe-realtime-share), one connection for all such channels of a page |
| keeps history (`WithReplay`) | [`followRealtime`](#recipe-realtime-resume), one connection for each channel |
| has presence members, or the page publishes events | `createRealtime` on a connection of its own, as below |

Another environment supplies its own adapter: `protocol`, `send(text)`,
`listen(receive, closed)` returning a detach function, and `close()`. Forward raw
string/byte messages unchanged. Browser cookies are established by ordinary HTTP
authentication; an adapter must honor the server's origin and authentication policy.

Manifest version 14 carries realtime protocol 2, and `realtimeSubprotocol` is
`foundry.v2`. Regenerate the client with the same framework pin.
`subscribe()` resolves to a [result object](#recipe-realtime-resume).

A browser that authenticates with bearer tokens cannot set `Authorization` on a
WebSocket. Fetch a single-use ticket from the application's guarded ticket
endpoint (a generated operation like any other) for every connect and
reconnect, and pass it to `openRealtimeSocket(url, ticket, signal)`:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/realtime-lifecycle.ts#realtime-connection -->
```typescript
export async function withRealtimeConnection(
  url: string,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  signal: AbortSignal,
  use: (realtime: sdk.Realtime) => Promise<void>,
  onError: (error: Error) => void,
): Promise<void> {
  const transport = await sdk.openRealtimeSocket(url, await issueTicket(signal), signal);
  const realtime = sdk.createRealtime(transport, { onError });
  try {
    await use(realtime);
  } finally {
    realtime.close();
  }
}
```

The ticket is a credential, so `url` is a path such as `/ws` or an `http` or `https`
URL of the page's own origin, and `openRealtimeSocket` makes it `ws` or `wss`.
Another origin, a `ws:` or `wss:` URL and a URL with a user or password are refused
with `RealtimeError("url")` before a socket exists. Pass `undefined` as the ticket
when a cookie signs the connection in or its channels are public. A socket that does
not open rejects once with `RealtimeError("connect_failed")`, and an abort of the
signal rejects with its reason and closes the socket. The signal covers only the
opening. `shareRealtime` and `followRealtime` bound that wait; in a call of your own,
pass a signal that does, for example
`AbortSignal.any([signal, AbortSignal.timeout(10_000)])`.

An adapter of your own offers `realtimeProtocols(ticket)`. Without a ticket it
returns only `realtimeSubprotocol`; an
empty or non-token ticket throws `RealtimeError("ticket")`. The ticket travels in
`Sec-WebSocket-Protocol`, never the URL, and the server negotiates only
`realtimeSubprotocol`. `issueTicket` calls the application's guarded generated
ticket operation with the supplied signal and returns its ticket string. Endpoint names and response
DTOs remain application-owned. Each invocation obtains a fresh ticket; no ticket
is retained for reconnect.

Operations that read, set or clear a browser
[refresh cookie](tokens.md#browser-refresh-cookies) carry `refresh_cookie` in
the manifest; a cookie logout's is `optional`, since it also succeeds without the
cookie. Keep the client's default `credentials: "same-origin"` (or
`"include"` for a deliberately configured cross-origin deployment) so the
browser sends and stores that cookie; `"omit"` breaks the refresh flow.

Generated room handles expose only declared event directions:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/realtime-lifecycle.ts#realtime-room -->
```typescript
type Updates = ReturnType<sdk.Realtime["channels"]["updates"]>;
type UpdateListener = Parameters<Updates["on"]["updated"]>[0];

export async function withUpdatesRoom(
  connectionOwner: sdk.Realtime,
  roomID: sdk.Int64,
  render: UpdateListener,
  use: (room: Updates) => Promise<void>,
): Promise<void> {
  const room = connectionOwner.channels.updates(roomID);
  const off = room.on.updated(render);
  try {
    await room.subscribe({ replay: 4 });
    room.synced(await room.syncToken());
    await use(room);
    await room.unsubscribe();
    room.dispose();
  } catch (error) {
    // The caller authorizes closing every room if work or cleanup fails.
    connectionOwner.close();
    throw error;
  } finally {
    off();
  }
}

export async function publishUpdate(
  room: Updates,
  payload: Parameters<Updates["publish"]["relay"]>[0],
  onAccepted: () => void,
): Promise<void> {
  await room.publish.relay(payload, { onAccepted });
}
```

`updates` is a channel with history, so its handle starts unsynced after a `fresh`
answer. This helper holds no state to load first and declares the handle synced at
once with `room.synced(await room.syncToken())`; an application that holds state
loads it between the two calls, as the [loop below](#recipe-realtime-resume) does.
Pass a callback to `withRealtimeConnection` that calls `withUpdatesRoom` and
awaits the application's room work. `publishUpdate` shows the typed client event;
its accepted callback reports admission, while the returned promise waits for
the final acknowledgement. The room helper owns the selected room and requires
authority to close the entire connection on failure. After normal work it awaits
successful unsubscribe before disposing the idle room. If subscribing, application
work or cleanup fails, it deliberately closes the connection and rethrows that
error. It does not attempt disposal after failed unsubscribe: the room may still
be subscribed, or connection closure may already have disposed it. Closing an
already-closed connection is safe. The listener is detached in either case.
The connection helper also closes its owned connection when application work exits.

A component borrowing a shared connection must delegate cleanup to the retained
connection owner. This helper is suitable there only when that owner authorizes
closing every room on failure. Otherwise the owner must retain the failed room
handle and its error for reconciliation and a later unsubscribe attempt, or decide
to close the connection; local disposal cannot release an active subscription.
Do not abort a protocol operation just to remove one room: an in-flight abort
closes the shared connection.

The example names come from the independent consumer fixture; your registrations
determine your methods. Owned private rooms require an explicit subject key.
Presence exposes only the registered member DTO, a public member identifier and
connection count. Event/presence payloads are frozen before callback delivery.
Synchronous and asynchronous callback failures are reported through `onError`
without corrupting protocol state; failures in the error observer are contained.
Listeners added during delivery begin with subsequent frames, and closing the
client stops the remaining callbacks for that frame.
Subscribe/publish completion is correlated to the actual acknowledgement;
an intermediate accepted response does not mean delivery is complete.

Replay, frame, presence, subscription and deduplication limits come from the
server configuration. History is bounded by its retention, not guaranteed delivery,
and HTTP stays the truth. `createRealtime` does not reconnect or retry; an aborted
or timed-out in-flight operation closes the connection so it cannot leave an
untracked server subscription. `close()` rejects pending operations and releases
timers, listeners and handles. Dispose unused room handles to release their
capacity. For a new connection without one of the loops below, create a new client
and resume from the position or deliberately request replay.

<a id="recipe-realtime-share"></a>
### One connection for the hints of a page: `shareRealtime`

A channel without history says that something changed, and the page then reads its
state by HTTP. `shareRealtime` owns one connection for all such channels of a page,
because the server limits the connections of an account and of an address. Create it
once, outside the components:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/realtime-lifecycle.ts#realtime-share -->
```typescript
export function connectPage(
  url: string,
  session: TokenSession,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  onError: (error: Error) => void,
): sdk.RealtimeShare<sdk.Realtime> {
  return sdk.shareRealtime({
    session,
    onError,
    open: async (signal) =>
      sdk.createRealtime(await sdk.openRealtimeSocket(url, await issueTicket(signal), signal)),
  });
}

export function followNotices(
  live: sdk.RealtimeShare<sdk.Realtime>,
  roomID: sdk.Int64,
  refetch: () => void,
  hide: () => void,
): () => void {
  return live.follow({
    channel: (realtime) => realtime.channels.notices(roomID),
    attach: (room) => {
      room.on.changed(refetch);
    },
    onSubscribed: refetch,
    onDenied: hide,
  });
}
```

A component calls `follow` when it appears and the returned function when it goes,
for example as the cleanup of a React effect:

- The connection opens with the first follower and closes `timeouts.idle` (5,000 ms)
  after the last one stopped, so a page change or a remount keeps it. A follower that
  joins later is subscribed on the open connection. Followers of the same channel and
  room share one subscription, and the room is unsubscribed when its last follower stops.
- One connection carries at most `limits.subscriptions` channels and rooms, which is
  `MaxSubscriptions` of the server (64 by default), and a room at most as many handlers
  for one event. A follower beyond that is told nothing: `onError` receives
  `capacity_exceeded`, and the follower tries again until a place is free. So follow
  once for a list, not once for each of its rows.
- `attach` registers the `on.*` handlers before every subscribe. `onSubscribed` runs
  after every successful subscribe, so also after a reconnect: read the state there,
  because the events of the gap are lost. An event that arrives between the subscribe
  and `onSubscribed` reaches its handler, which can therefore run first.
- After the returned function is called, the follower's handlers and callbacks never
  run again.
- A refused channel (`forbidden`) ends its followers with `onDenied` and leaves the
  others alone. A refused person ends all of them: a 401 or 403 of `open`, or
  `unauthenticated`. Nothing asks again for a follower that ended; call `follow` again
  when the person may have gained access.
- With `session`, a [token session](#recipe-portal-session), the connection belongs to
  one sign-in. When the session's version changes, it closes, an event of the earlier
  account no longer reaches a handler, and the followers are subscribed again for the
  next sign-in. Nothing connects while signed out. A follower stays when the account
  changes. If its room or its callbacks belong to one account, stop it yourself and
  follow again. Without `session`, stop the followers yourself when the account changes.
- A failed connection is tried again after a random time up to `backoff.base` (10,000
  ms), then up to twice as long each time until `backoff.max` (60,000 ms), so the tabs
  of a restarted server do not return in one moment. A connection that stayed open for
  `timeouts.stable` (60,000 ms) starts again at `base`. When `open` rejects with an
  error that carries `retryAfterSeconds`, such as the `APIError` of a 429, that wait
  comes first and the random time on top. It counts up to a minute, because
  maintenance can announce hours and end sooner.
- `timeouts.connect` (15,000 ms) bounds `open`. The server's `operation_ms` limit bounds
  each subscribe. A subscribe that fails for another reason than a refusal, such as
  `unavailable`, is tried again on the same connection.

`onError` receives every failure. An error that `open`, a handler, `attach` or
`onSubscribed` threw arrives unchanged. A refused subscribe and the reason a connection
stopped arrive as a `RealtimeError`. An error that `onError` throws itself is ignored.
Do not pass the same `onError` to `createRealtime` too, or it sees one failure twice. A
change of the session and the closing of an idle connection are no errors.

The compiler refuses a channel with history, which has `followRealtime`, and a presence
channel, whose member list belongs to the answer of one subscribe.

<a id="recipe-realtime-resume"></a>
### Subscribe results, resume and `followRealtime`

`subscribe()` resolves `{ status, members }` on a channel without history, where
`status` is always `"fresh"`, and `{ status, head, members }` on a channel with
history, where `status` is `"fresh"`, `"resumed"` or `"resync"` and `head` is a
string or `undefined`. `SubscribeOptions` is `{ signal }`. A channel with history
also takes `{ replay, signal }` or `{ resume, signal }`, never both; a channel
without history refuses `replay`, `resume` and every member of the handle below at
compile time. The server-side meaning of the three statuses is in the
[WebSocket guide](websocket.md#resumable-subscriptions).

The handle of a channel with history owns the state a resume depends on:

- It is unsynced after a `fresh` or `resync` answer, after a live `resync` frame,
  after a handler fails and after its inbox overflows. `onUnsynced(handler)`
  reports each cause (`"fresh"`, `"resync"`, `"live_resync"`, `"handler_failed"`,
  `"overflow"`), once per cause even while the handle is already unsynced. Events
  that arrive while it is unsynced are held and applied in order, one at a time,
  after `synced`. Nothing reaches an `on.*` handler of a channel with history until
  the handle is synced, so an application that never calls `synced(token)` (and does
  not use `followRealtime`) receives no event. The held events are bounded by
  the server's `DeduplicationEntries` (default 256, `limits.deduplication_entries` in
  the manifest): one more makes the handle unsynced with `"overflow"` and drops the
  held events, so load and call `synced` promptly. In `followRealtime` an overflow
  ends the attempt.
- `syncToken(options)` waits for the handlers in flight and returns a token;
  `synced(token)` declares the loaded state current and throws `RealtimeError`
  `stale_sync` if any cause happened since the token was taken. A handler that
  ignores its signal makes `syncToken` reject with `settle_timeout` after
  `timeout` (30,000 ms by default); closing the connection rejects it with
  `closed`.
- Event handlers of a channel with history return a promise that covers all of
  their work, and the compiler refuses a handler that returns nothing. It cannot
  check that the promise covers the work, so enable a no-floating-promises lint
  rule. A handler receives `info.signal`, which aborts at every cause and at close:
  pass it to the fetches the handler starts. A handler that throws or rejects makes
  the handle unsynced with `"handler_failed"` and its event is dropped, since the
  next load covers it. Handlers must be idempotent: a replayed event may already be
  reflected in the loaded state, and so may a live event at or before the `head` of
  the `subscribed` answer (the answer and the stream travel separately). The
  position is the id of the last event whose handlers completed, with no comparison
  against older ids, so such an event moves it back; a later resume then replays
  more, never less.
- Register every handler (`on.*` and `onUnsynced`) before `subscribe`: an event that
  arrives with no handler registered counts as processed and moves the position.
- `position` is the id of the last event of the handle's own scope whose handlers
  all completed, and is offered only while the handle is synced (otherwise
  `undefined`), and it is `undefined` while synced when no event has completed
  since a `"fresh"` answer on a scope that retains nothing (the answer has no
  `head`). After `"resumed"` it is the id that was sent, until a newer event
  completes. After `"fresh"` or `"resync"` it is the answer's `head` only once
  `synced(token)` succeeded. A broadcast never becomes a room handle's position.
  After `unsubscribe` or `close()` it keeps the value it had if the handle was
  synced at that moment, and is `undefined` otherwise.

Two assumptions make the position safe, and the application owns both. The load that
follows `syncToken` must reflect at least the `head` the server answered: publish
events after the database commit and read from the primary, because a load that
misses an event at or below `head` lets a later resume skip it. And a handler's
promise must cover its work, because the position moves when the promise settles.

`followRealtime` owns the reconnect loop for one channel with history: it opens a
connection, subscribes with the safe position (a fresh start sends `replay: 0`,
since the load is the source of truth), loads while events wait, closes the socket on
every path and reconnects after a jittered, doubling backoff. When `open` or `load`
rejects with an error that carries `retryAfterSeconds`, such as the `APIError` of a 429,
the next attempt waits at least that long, or a minute when it names more, because
maintenance can announce hours and end sooner:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/realtime-lifecycle.ts#realtime-follow -->
```typescript
export function keepUpdatesSynced(
  url: string,
  roomID: sdk.Int64,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  refetch: (signal: AbortSignal) => Promise<void>,
  apply: Parameters<ReturnType<sdk.Realtime["channels"]["updates"]>["on"]["updated"]>[0],
  onError: (error: Error) => void,
  signal: AbortSignal,
): Promise<void> {
  return sdk.followRealtime({
    signal,
    onError,
    load: refetch,
    open: async (attempt) =>
      sdk.createRealtime(await sdk.openRealtimeSocket(url, await issueTicket(attempt), attempt), { onError }),
    channel: (realtime) => realtime.channels.updates(roomID),
    attach: (room) => {
      room.on.updated(apply);
    },
  });
}
```

`open` supplies the ticket, the socket and `createRealtime`; `channel` selects the
handle; `attach` registers handlers and receives the handle without `subscribe`,
`unsubscribe`, `synced`, `syncToken`, `settled` and `dispose`; `load` is the HTTP
read and must stop when its signal aborts. The loop settles when `signal` aborts.
`onError` receives the error that ended each attempt, never the follower's own
closing or an abort of `signal`: an application error (open, load, attach) unchanged,
anything else as a `RealtimeError` whose code is `connect_timeout`,
`subscribe_timeout`, `load_timeout`, `settle_timeout`, `unstable`, `overflow` or the
reason the connection stopped (`closed`, `malformed`, `listen_failed` and the like).
A refused subscribe (`forbidden`, `unauthenticated`, `unavailable`) arrives as a
`RealtimeError` carrying the server's code, and the loop retries with backoff: a
permanent refusal does not end `followRealtime`, so the application aborts `signal`.
When the same `onError` is also passed to `createRealtime`, as in the block, that
client reports its own errors (a malformed frame, a failed send) there as they
happen, and the loop reports the error that ended the attempt: one failure can be
seen in both.
`timeouts` (each a safe integer from 1 through 2,147,483,647) are `connect`, `subscribe`, `load`, `settle` and `stable` (15,000,
15,000, 30,000, 30,000 and 10,000 ms by default), `backoff` is `base` and `max` (250
ms and the larger of 30,000 ms and `base`) and `maxReloads` is 5. `followRealtime` validates them when called
and rejects at once with a `RealtimeError` unless every timeout and `backoff.base`
is at least 1, `backoff.max` is at least `backoff.base` and `maxReloads` is at least
1. `maxReloads` counts the reloads after the first load of an attempt. Reloads are spaced by the same delay as reconnects; the delay and the reload
count return to their start only after a connection stayed synced for
`timeouts.stable`, and after `maxReloads` unsync-induced loads without that, the
attempt ends with `unstable` and reconnects. A load or handler that ignores its
signal is waited for, up to `timeouts.settle`, before the next connection or load
starts, so it cannot write after a newer load; it stalls the loop instead.

Without the loop, a manual resume follows the same rules: keep the handle's
`position`, resubscribe with it, and load under a token unless the answer is
`"resumed"` (`Updates` is declared in the `realtime-room` block above):

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/realtime-lifecycle.ts#realtime-manual-resume -->
```typescript
export async function syncUpdatesOnce(
  room: Updates,
  resume: sdk.RealtimeResumePosition | undefined,
  load: (signal: AbortSignal) => Promise<void>,
  onUnsynced: (reason: sdk.RealtimeUnsyncedReason) => void,
  signal: AbortSignal,
): Promise<sdk.RealtimeSubscriptionStatus> {
  const off = room.onUnsynced(onUnsynced);
  try {
    const answer = await room.subscribe(resume === undefined ? { replay: 0, signal } : { resume, signal });
    if (answer.status !== "resumed") {
      const token = await room.syncToken({ signal });
      await load(signal);
      room.synced(token);
    }
    return answer.status;
  } catch (error) {
    off();
    throw error;
  }
}
```

The block syncs once, and its `onUnsynced` listener stays registered on success (it is
removed only on failure), so a second call on the same handle adds another listener.
After the first sync the caller repeats `syncToken`, the load and `synced(token)`
whenever `onUnsynced` fires, and again when `synced` throws `stale_sync` (a cause
happened during the load); events stay held until it does. `followRealtime` does this
for the application, with the spacing and `maxReloads` bound above.

`Realtime.closed` is a promise that resolves once, with the first reason the client
stopped. A replayed frame outside a subscribe's replay window closes the client with
`protocol`.

<a id="recipe-declare-portal-session"></a>
## Portal sign-in sessions

Declare `Surface.Auth` alongside the portal's route selection. The referenced
login, refresh, logout, and profile routes must all belong to the surface. See the [compiled surface declaration](#recipe-select-surfaces), whose browser
surface supplies these route identities and the `login_id` identifier.

`Identifier` is the case-sensitive JSON property name in the login body. It must
exactly match a non-secret manifest property; generation performs no case folding
or Go-field-name conversion. The emitted `signInIdentifier` and
`authDescriptor.identifier` use that same name, typed as `keyof PasswordCredentials`.
The login body must declare exactly one password field. A property counts when it is
declared with `client:"kind=password"` or its JSON name ends in `password` in any
case. The identifier cannot be such a field.

Session helpers supply the login body and empty requests for refresh, logout,
and profile. Generation rejects path inputs, required query parameters, required headers, signed
URLs, idempotency keys, and additional bodies these helpers cannot supply.
Optional query parameters and headers remain available through direct client calls.

The profile route must use the declared guard. Login uses `TokenCookieResponse`;
refresh pairs `RefreshTokenCookie` with `TokenCookieResponse`; logout pairs
`RefreshTokenCookieLogout` with `ClearRefreshCookie`. All three share one
`http.DefineRefreshCookie` declaration with a `__Host-` name. See
[browser refresh cookies](tokens.md#browser-refresh-cookies) for the server's cookie protections.

The surface entry exports `PasswordCredentials`, `signInIdentifier`,
`authDescriptor`, and `createPortalSession`. The descriptor binds the surface's
typed client operations and includes no cookie name, UI messages, or catalog keys.
Its session helper imports the separate
`<prefix>_runtime_auth_foundry.gen.ts` module. Generation emits that module only
when at least one surface declares `Auth`; other entries do not import it.

<a id="recipe-portal-session"></a>
### Own a portal session

This function restores a saved session, signs in, signs out and returns the profile, then disposes the session:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#portal-lifecycle -->
```typescript
export async function portalLifecycle(transport: HTTPTransport, baseURL: string, login: string, password: string) {
  const portal = createPortalSession(transport, { clientOptions: { baseURL } });
  try {
    await portal.restoreSession();
    const profile = await portal.signInWithPassword({ login_id: login, password });
    await portal.signOut();
    return profile;
  } finally {
    portal.session.dispose();
  }
}
```

<a id="recipe-session-coordination"></a>
### Session lifetime and failures

For custom cookie-changing work, hold the same credential lock as renewal.
Ordinary callers can use the [portal helpers](#recipe-portal-session), which
already hold that lock; do not wrap those helpers in another credential lock.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/auth.ts#credential-lock -->
```typescript
export async function lockedSignOut(portal: ReturnType<typeof createPortalSession>) {
  await portal.session.runCredentials(async () => {
    await portal.credentials.browserLogout({});
    portal.session.signOut();
  });
}
```

Capture the session version before asynchronous auth UI work and discard a
result belonging to an earlier identity:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/auth.ts#session-version -->
```typescript
export async function currentProfile(portal: ReturnType<typeof createPortalSession>) {
  const version = portal.session.version();
  const profile = await portal.api.browserProfile({});
  if (portal.session.version() !== version) return undefined;
  return profile;
}
```

Handle coordination failure as a distinct application state:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/auth.ts#coordination-failure -->
```typescript
export async function restoreProfile(portal: ReturnType<typeof createPortalSession>) {
  try {
    return { kind: "restored", profile: await portal.restoreSession() } as const;
  } catch (error) {
    if (error instanceof SessionCoordinationError) return { kind: "coordination-failed" } as const;
    throw error;
  }
}
```

The example imports `SessionCoordinationError` from the generated auth module.
A packaged client can expose that symbol through its own `./auth` entry; the
package name and subpath are application choices. Show localized failure copy
without exposing storage details.

While the server gives no answer, `restoreSession()` rejects with that error,
`status()` stays `unknown` and subscribers are not notified. The person is not signed
out: offer another try then, not the sign-in page.

Use the login DTO's JSON keys for credentials. This example follows the
[client-contract consumer](../../tests/fixtures/consumer/clientcontracts/browser_auth.go),
whose `Email` field has `json:"login_id"` and whose surface declares
`Identifier: "login_id"`. Declaring `Identifier: "Email"` fails generation.
`portal.api` is the authenticated client; `portal.credentials` is the plain
client used by cookie operations.
The transport must honor generated request credentials and release response
bodies through `close()`.

Access tokens stay in memory. The browser alone stores the HttpOnly refresh
cookie. A session coalesces concurrent renewals in a tab, uses Web Locks to
serialize renewal and login/logout cookie writes across tabs of its guard, and
shares access-token transitions over BroadcastChannel. Without Web Locks,
serialization covers only the current tab, so a tab that loads while another tab
is renewing reports signed-out until that tab shares the new token. When that renewal
gets no answer, the next call of the loading tab asks the server itself.

Of the answers to a renewal, only a 401 of the refresh route ends the session, in every
tab of the guard. A renewal without such an answer (offline, a time-out, a 429 of a rate
limit, a 502 during a restart, a 503 during maintenance) rejects the call that needed the
token with that error and keeps the session: the next call asks the server again. A refresh cookie is
single-use, so a cookie that the lost renewal used up is answered with 401 then. An
operation whose route declares no authentication is sent without a token instead, so a
public page also loads while the session cannot renew. A
sign-in or sign-out without an answer stays signed out until the next sign-in. When
`signOut()` rejects, the server can still have the session: say so on the page that
follows, and offer `signOut()` again. It is safe to repeat.

Renewal's `refreshTimeoutMs` includes lock acquisition; a renewal that takes
longer rejects with a `TimeoutError`. See
[portal renewal waits](browser-sessions.md#generated-portal-renewal-waits) for
custom lock obligations and granted-work ownership.

The authenticated transport renews and retries a replayable request once when
the guard returns a 401 whose `WWW-Authenticate` header includes a bare `Bearer`
challenge. This also covers HEAD and strict error policies. The caller receives
declared application 401s directly.
Handlers must never return the framework's `unauthenticated` error after
committing an effect. Reserve the bearer challenge for credential rejection
before handler work, because the client resends the challenged request after
renewing. Foundry's CORS middleware exposes `WWW-Authenticate` automatically for
allowed origins. If a proxy or custom middleware supplies CORS headers, include
`WWW-Authenticate` in `Access-Control-Expose-Headers`. Streams are never
retried. Explicit Authorization headers pass through.
Credential versions prevent a request from replaying under a later login;
a superseded sign-in or restoration profile throws `SessionChangedError` from the
auth runtime without assigning an HTTP status or UI message. Subscribers are
notified when the identity changes, even if a newer renewal supersedes the
sign-in message; renewals of the same identity remain silent.

`runCredentials` invalidates the previous identity and persists an uncertain
transition under the shared lock before invoking login/logout work. Finish that
work with `signIn` or `signOut`, as the portal helpers do. If the initial metadata
write fails, the server operation is not sent. A failed server operation or
completion write leaves the session signed out; a failed publication clears its
in-memory token and invalidates pending profiles even when old metadata remains
readable. That session requires a successful local credential publication before
it can adopt credentials again. Applications own error presentation and disposal.

Browser coordination defaults to localStorage and stores only revision, identity,
status and the `renewal` mark, never tokens. Storage access is deferred until an operation
needs it, so constructing a portal or token session and reading page status work
when the browser denies storage. Getter, read or write denial rejects credential
operations (including sign-in and refresh/restoration) with the auth runtime's
exported `SessionCoordinationError`. It clears in-memory bearer tokens and
invalidates pending profiles, with no storage values or underlying error details
in the error. Denial never falls back to independent browser tab state; a
successful local credential publication is required to recover. A stored record that
is no transition has to be removed from localStorage first; a sign-in does not
replace it.

Custom coordination must provide synchronous
shared reads and writes under the same credential lock. Custom read/write failures
use the same redacted `SessionCoordinationError` and clear local credentials. Direct synchronous
`signIn`/`signOut` calls do not acquire that lock; custom integrations should use
`runCredentials` around server credential changes. An `uncertain` record without
`renewal` keeps every tab, also one without messages, from renewing with a cookie that
an unanswered sign-in or sign-out may have changed. Outside a browser, default coordination is session-owned memory.

<a id="recipe-public-environment"></a>
## Public browser configuration

Mark browser-visible scalar or enum fields in a `//foundry:config` declaration
with `config:",public"` and a full environment key, which must be a JavaScript
identifier. Existing configuration paths
can precede `,public`. See the [public configuration declaration](generated-configuration.md#public-browser-configuration)
for the compiled Go tags and generated metadata owner.

Pass the generated `SettingsPublicConfig()` to `manifest.Sources.PublicConfig`.
This exports declaration metadata and public fallbacks, without reading runtime
settings. Secret fields cannot be public. Treat descriptions and fallbacks as
browser-visible data. Setting names and environment keys must be valid unquoted
TypeScript identifiers; Unicode ones such as `displayCafé` are valid.

The generated entry exports `PublicEnv`, `publicEnvSchema`, `decodePublicEnv`,
and `findPublicEnvProblems`. Boolean and numeric settings decode to their
TypeScript scalar types; enums decode to their declared cases. Local and imported
enums read those cases from their enum descriptor, including its alias and
ignored-constant rules. Enum fields infer `kind=enum` without an explicit tag.
A locale setting uses the catalog's `Locale` union when locale metadata is available. The supported
kinds are `string`, `boolean`, `number`, `enum`, `locale`, `format_locale`, `currency`, and
`time_zone`; `max` limits string length and is refused on other kinds.

`locale` requires exact catalog membership; without an exported catalog it accepts
any well-formed locale. Use `format_locale` for Intl date,
number and money formatting independently of that catalog: `en-MY` can be a
formatting locale even when messages only support `en` and `ms`. It requires a
string field and emits TypeScript `string` (`string | undefined` with `optional`).
Non-optional fallbacks must be canonical BCP 47 tags validated by Go's
`golang.org/x/text/language`; malformed or noncanonical fallbacks are rejected.
Supplied browser values must be accepted by `Intl.getCanonicalLocales`.

The bare `optional` flag is allowed for every kind. It makes the generated
property's type `T | undefined`. Missing, empty, or whitespace-only values decode
to `undefined`. A supplied value keeps the kind's validation. An optional setting
cannot declare a non-empty `fallback`; generation and manifest validation reject
that combination.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#public-environment -->
```typescript
export function publicEnvironment(rawEnvironment: Record<string, string | undefined>) {
  const problems = sdk.findPublicEnvProblems(rawEnvironment, "VITE_");
  if (problems.length > 0) throw new Error(problems.join("\n"));
  const settings = sdk.decodePublicEnv(rawEnvironment);
  const dates = new Intl.DateTimeFormat(settings.formatLocale ?? settings.defaultLocale, {
    timeZone: settings.timeZone,
  });
  return { settings, dates };
}
```

Supply the build tool's public environment object as `rawEnvironment`.
`findPublicEnvProblems` reports unknown prefixed keys and invalid values without
printing their values. `decodePublicEnv` trims strings, uses declared fallbacks
for missing or blank non-optional values, and returns a frozen object. Invalid
supplied values throw an error naming the key without printing the value.
Generation rejects fallbacks outside the setting's declared type, including
missing non-optional enum fallbacks and locale fallbacks outside the catalog.
Supply a valid fallback for every non-optional, non-string setting; plain strings
may use the empty string. Locale validation checks membership in the same catalog
used by the emitted `Locale` union.

Go owns absence and fallback behavior; frontends use decoded values directly.
In this example, a blank `VITE_TIME_ZONE` lets `Intl` use the viewer's browser
zone. A supplied, validated zone fixes the display zone.

<a id="recipe-browser-messages"></a>
## Browser catalogs

Import the following functions and the `ValidationMessages` type from the
generated client entry. Supply the selected locale and `catalogTranslations` of
its JSON catalog files as `messages`, with an explicit fallback catalog.
Generated clients format the same JSON with the runtime renderer that localizes
validation messages, so a browser applies Go's placeholder, plural and fallback
rules without a second implementation:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/messages.ts#browser-typed-messages -->
```typescript
export function cartMessages(messages: ValidationMessages) {
  return [
    formatMessage(messages, "cart.items", { count: 2, name: "Ada" }),
    formatMessage(messages, "cart.items", { count: "2.5", name: "Ada" }),
    formatMessage(messages, "fields.name"),
  ];
}
```

`lockoutMessage` formats a catalog message with a plural argument:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/messages.ts#browser-text-message -->
```typescript
export function lockoutMessage(messages: ValidationMessages) {
  return formatText(messages, "auth.lockout", { minutes: 5 }, { plural: "minutes" });
}
```

- `catalogTranslations(files)` flattens one locale's catalog files under the Go
  rules: semantic keys, string or `$plural` leaves with known forms including
  `other`, bounded text and no key defined twice. A violation throws
  `ContractError` naming the file index and key. The same `messages` object can
  be passed as `ClientOptions.validationMessages`.
- `formatMessage(messages, key, args)` formats a key the exported catalog
  declares. `CatalogMessageKey` and `CatalogMessageArguments` type its key and
  arguments, so a misspelled key or missing argument fails to compile. The
  plural parameter and its kind come from the declaration.
- `formatText(messages, key, args, { plural, pluralKind })` formats a key only a
  frontend catalog defines, naming its plural argument explicitly.

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/messages.ts#browser-frontend-messages -->
```typescript
export function frontendMessages(messages: ValidationMessages) {
  return [
    formatFrontendMessage(messages, "ui.welcome", { name: "Ada" }),
    formatFrontendMessage(messages, "ui.farewell"),
    formatFrontendMessage(messages, "auth.notice", { attempts: 3 }),
  ];
}
```

Frontend-only catalog discovery and plural signatures follow [frontend message metadata](#frontend-message-keys).

`formatFrontendMessage` checks keys and arguments exported from frontend-only
catalogs. The message formatters use the fallback catalog and return the key when
no text renders. Number arguments may be numbers or exact decimal strings.

For locale selection and validation messages, see [localized client options](#recipe-localized-client).

In an application with [portal surfaces](#portal-surfaces),
import `formatMessage` and `contractMetadata` from the portal's own entry. Its
embedded manifest is the portal's projection, while the full entry's carries
every operation and schema into the bundle. `catalogTranslations` and
`formatText` come from the shared runtime, so any entry's export is the same
function.

## Frontend message keys

Pass a filesystem of frontend JSON catalogs to `manifest.Sources.Frontend`, with
one directory per supported locale, such as `en/ui.json` and `ms/ui.json`.
Provide the locale set through `Sources.Catalog` or `Sources.Locales`. A filesystem
root containing a `frontend` directory is also accepted. Applications can embed
`lang/frontend` and pass a sub-filesystem rooted there.

```json
{
  "ui": {
    "welcome": "Hello, {{name}}!",
    "farewell": "Goodbye"
  }
}
```

`i18n.DiscoverDefinitions` discovers keys and placeholder arguments through the
existing catalog reader. Every configured frontend locale must have a catalog
directory.
The manifest stores definitions in `Locales.FrontendMessages`; translation text
stays in application catalogs. Plural messages use the existing `$plural` form
map. The map requires `other` and accepts `zero`, `one`, `two`, `few`, and
`many`. Export reports unknown forms with the locale, file, and key.
A key with `$plural` forms in one locale needs them in every locale that defines
it: export refuses a plain string there, naming the locale, file and key.
Across all plural forms and locales for a key, discovery requires exactly
one distinct placeholder and types that argument as numeric. Forms can omit or
repeat that placeholder. Multiple placeholders are ambiguous, including when one
is named `count`, and cause export to fail with a diagnostic naming the key.
For plural messages with additional arguments, move the message to the shared
catalog and declare its numeric argument with `MessageDefinition.Plural`.

The generated `FrontendMessageKey` union and `FrontendMessageArguments` interface
keep frontend keys separate from Go-declared `CatalogMessageKey` values.
See [browser message formatting](#recipe-browser-messages) for calls and fallback behavior.

<a id="recipe-localized-client"></a>
## Configure locale and validation messages

`catalogLocales` describes the Go-configured locale set, not the catalog folders
present in the frontend. Use the chosen translation catalog's locale for
`Accept-Language` and pass that catalog as `validationMessages`:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#localized-client -->
```typescript
export function localizedClient(transport: sdk.HTTPTransport, messages: sdk.ValidationMessages) {
  const locale: sdk.Locale | undefined = sdk.catalogLocales?.default;
  const supported: readonly sdk.Locale[] = sdk.catalogLocales?.supported ?? [];
  const api = sdk.createClient(transport, {
    headers: { "Accept-Language": messages.locale },
    validationMessages: messages,
  });
  return { api, locale, supported };
}
```

A browser reports a tag such as `en-GB` or `zh-TW`, which is seldom a supported
locale itself. `sdk.matchLocale(tag)` returns the supported locale that the server
selects for the same tag, or `undefined`; see
[locale resolution](localization.md). Do not compare the first letters of a tag:
`zh-TW` needs `zh-Hant`, not `zh`.

Application helpers such as `clientOptions(translations)` may wrap these options;
they are not generated SDK functions. Formatting locale is independent of the
translation language; [public environment decoding](#recipe-public-environment)
retains that distinction. See [browser catalogs](#recipe-browser-messages)
for catalog loading and translation formatting.

## Validation and UI metadata

`validateRequest(operationName, request)` uses the same codec and portable rule
metadata as calls. It returns `issues`, `complete` and `skipped`. Presence,
length/count, exact numeric bounds, enum membership, comparisons and supported
format rules run locally. Database/application rules and unsupported portable
rules are reported as skipped. A report with `complete: false` is partial even
when no issues were found. The server always remains the validation authority.

`contractMetadata()` returns an owned lossless JSON tree containing locale IDs,
message argument definitions, enum case labels, permission labels, validation
trees, rendered notification payload references and datatable columns/filters.
Numeric metadata tokens use `import("./generated/contracts_foundry.gen.js").JSONNumber`. Locale metadata describes contracts;
it does not bundle translations. The runtime's `catalogTranslations`,
`formatMessage` and `formatText` format an application's own JSON catalogs; see
[browser catalogs](localization.md#browser-catalogs). Permission labels and table
capabilities support UI presentation; server authorization still decides access.

React and Vue can share the generated module and one transport adapter. Keep
network ownership in each component's lifecycle:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/testdata/guide-recipes.ts#request-lifecycle -->
```typescript
export function startRequest(
  api: sdk.API,
  request: sdk.Operations["itemsEcho"]["request"],
  receive: (value: sdk.Operations["itemsEcho"]["response"]) => void,
  report: (error: unknown) => void,
): () => void {
  const controller = new AbortController();
  void api.itemsEcho(request, { signal: controller.signal }).then(receive, (error: unknown) => {
    if (!controller.signal.aborted) report(error);
  });
  return () => controller.abort();
}
```

Call `startRequest` when the component starts the request and call its returned
cleanup function when the component releases it. Aborted requests do not call `report`. For realtime handle and connection
cleanup, use the [realtime lifecycle recipe](#recipe-realtime-lifecycle).

## Versioning and acceptance

The manifest carries inbound idempotency key/replay policy, closed tagged unions, URL-encoded forms and request
preparation metadata. See
[typed forms and request lifecycle](forms-request-lifecycle.md).
The manifest version and exported realtime protocol version are independently
checked. An old generated client remains compatible when existing operation IDs,
paths, statuses, access, payloads and events retain their contracts. Adding an
unrelated operation is compatible. With the default tolerant decoding, adding
response/event properties or enum values an old client can receive is also
compatible; clients created with `strictResponses`/`strictEvents` still need
coordination. Renaming/removing a used endpoint, changing required fields,
types or statuses, adding union variants an old client can receive, or changing
request contracts requires coordinated clients or an application API version
boundary. Manifest version is the document format, not a promise that every
application change is compatible.

The independent `tests/fixtures/consumer/clientcontracts` fixture contains strict
TypeScript positive/negative contracts, codec adversarial cases and real HTTP/
WebSocket interoperability, including an older generated client's existing
operation against a newer server, surface clients and minified bundles.
Framework maintainers can install the pinned compiler and esbuild with
`npm ci --prefix tools/typescript --ignore-scripts`, select absolute
`FOUNDRY_TEST_NODE` and `FOUNDRY_TEST_TYPESCRIPT` (the compiler's `lib/tsc.js`), and
run `make typescript-check`. The full `make verify` acceptance gate sets
`FOUNDRY_TEST_TYPESCRIPT_REQUIRED=1` itself and needs both paths and
`FOUNDRY_TEST_GOPLS`. Installation is tooling only;
generated clients have no npm runtime dependency.

`make benchmark-typescript` measures the Go renderer with validated frozen
manifests: 8 DTOs/16 routes, 128 DTOs/256 routes, eight client surfaces over the
larger manifest, and a 512-object reference chain ending in an enum. It also
isolates schema naming for that chain. Manifest construction, OpenAPI and
filesystem publication are outside the renderer's timed loops. A separate
`BenchmarkGenerateCheck` includes the larger manifest's eight surfaces, OpenAPI,
manifest JSON and the publisher's read-only current-file check. Initial
publication is outside its timed loop. The default is five
one-second samples; `TYPESCRIPT_BENCH_COUNT` and `TYPESCRIPT_BENCH_TIME` override
those settings. The fixture test checks repeat output and logs complete output
hashes with `go test -v ./typescript -run '^TestRenderPerformanceFixtures$'`.
Received-type naming walks the schema graph's reverse references once for enum
values and once for locale-keyed maps. Recursive DTOs and shared references keep
their existing names and tolerant decoding rules. Embedded runtime text is
parsed once per process; each render owns its output and manifest snapshot.
Surface selection and validation remain in `manifest.Project`.

The benchmarks measure steady state: CLI startup, first-use initialization and
fresh-file publication are not timed. Allocated bytes describe allocation volume,
not peak memory.

Inbound idempotency uses the [same runtime policy](idempotent-operations.md) for its
required typed client key and safe outcomes.

For forms, the generated [field binder](client-forms.md) uses the same
descriptors and validation metadata. The application owns the form values and
any UI adapter.
