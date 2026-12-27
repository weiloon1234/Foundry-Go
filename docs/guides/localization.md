# Localization

See [request-aware validation messages](validation-messages.md) for automatic HTTP
rendering, built-in translations, typed overrides and generated client presentation.

Use one `i18n.LocaleSet` from application configuration for UI catalogs, model
translations and localized attachments. Translated model fields declared as
[model extension slots](model-extension-slots.md) follow the same catalog, and
`validation.Locales` checks locale-keyed request input against it. `i18n.Catalog` implements that same
`LocaleCatalog` interface. It is immutable, creates no background work and can be
injected with an ordinary foundation factory. Each operation receives its locale as
an argument or on the context; there is no process-wide current locale.

With `application.LocaleSettings` enabled, `Default` drives both content
resolution and message catalog fallback. Configure it as a member of `Locales`.
Standalone catalogs retain `i18n.CatalogOptions.Fallback` for an independently
selected message fallback.

<a id="agent-entry"></a>
## Agent entry

- [Declare typed messages](#recipe-declare-messages)
- [Declare a family of keys](#recipe-message-family)
- [Check that every locale is complete](#recipe-catalog-completeness)
- [Load JSON catalogs](#recipe-load-catalogs)
- [Format browser messages](client-contracts.md#recipe-browser-messages)
- [Read the selected request locale](#recipe-request-locale)
- [Declare enum and field labels](#recipe-feature-labels)
- [Load several trees and labels without a Go declaration](#recipe-catalog-trees)
- [Configure automatic HTTP selection](validation-messages.md#recipe-configure-messages)

<a id="recipe-declare-messages"></a>
## Declare typed messages

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `decimal`, `i18n`, `i18n/message`, `validation`.

`localization` is the application's own package that declares the message argument structs and their generated `…Message()` constructors.

The Go argument struct is the source of truth for parameter names and types:

<!-- compiled-source: tests/fixtures/consumer/localization/messages.go#typed-plural-message -->
```go
//foundry:message key=cart.items plural=count
type CartArgs struct {
	Name  string          `json:"name"`
	Count decimal.Decimal `json:"count"`
}
```

`foundry generate` emits `CartArgsMessage()`, `CartArgsJSON()` and
`CartArgsValidationFields()` in one owned file. `CartArgsMessage().Format` accepts
only `CartArgs`. It derives parameter metadata from the generated JSON graph;
there is no separate hand-maintained argument schema. Arguments must be required,
nonnullable scalar text, booleans, integers or exact decimals. Optional values,
floats, nested objects and custom JSON-contract parameters are rejected by
generation. Enum parameters retain their existing wire contract. `json:",string"`
is supported through the existing DTO codec rules.

<!-- compiled-source: tests/fixtures/consumer/configured/catalog.go#format-cart-message -->
```go
func FormatCart(ctx context.Context, catalog *i18n.Catalog, locale i18n.LocaleID, args localization.CartArgs) (i18n.Result, error) {
	return localization.CartArgsMessage().Format(ctx, catalog, locale, args)
}
```

`Message.Key()` supplies the shared typed `i18n.MessageKey`. `Definition()` and
`Description()` return owned message/argument metadata for contract exporters.
`Registration()` erases the argument type only during catalog assembly. Formatting
still checks the catalog's complete parameter and plural signature.

The message signature and per-parameter wire metadata are resolved once when the
generated message is defined. `Format` encodes arguments through the generated
JSON descriptor, which remains the single source of wire names, custom codecs and
quoting. For repeated rendering of the same arguments, `Bind` them once with an
English fallback template and call `PreparedMessage.Format`: it checks the catalog
signature without copying and renders already validated arguments. Plural rules use
language tags parsed once per catalog locale.

<a id="recipe-message-family"></a>
### A family of keys

Framework imports from `github.com/weiloon1234/Foundry-Go`: `i18n`, `i18n/message`.

Messages that take the same arguments share one struct. `keys=` replaces `key=`
and lists them, separated by commas without spaces:

<!-- compiled-source: tests/fixtures/consumer/localization/message_family.go#message-family -->
```go
//foundry:message keys=section.heading,section.summary
type SectionArgs struct {
	Place string `json:"place"`
}
```

`foundry generate` emits the key type `SectionArgsKey`, one constant for each key
(`section.heading` becomes `SectionArgsKeySectionHeading`),
`SectionArgsMessage(key)` and `SectionArgsRegistrations()`. `plural` and `kind`
apply to every key. Declare no separate key list: the registrations follow the
directive.

<!-- compiled-source: tests/fixtures/consumer/localization/message_family.go#message-family-use -->
```go
// SectionCatalog registers every declared section key at once.
func SectionCatalog(ctx context.Context, files fs.FS, locales i18n.LocaleCatalog) (*i18n.Catalog, error) {
	return message.Load(ctx, files, locales, i18n.CatalogOptions{}, SectionArgsRegistrations()...)
}

// SectionText takes the closed key type, so a string variable does not compile.
func SectionText(ctx context.Context, catalog *i18n.Catalog, locale i18n.LocaleID, key SectionArgsKey, place string) (i18n.Result, error) {
	return SectionArgsMessage(key).Format(ctx, catalog, locale, SectionArgs{Place: place})
}
```

A `string` or `i18n.MessageKey` variable does not compile where the key type is
expected. An untyped string literal does convert. A literal or an explicit
conversion that names no declared key selects an invalid message: `Format`,
`Bind`, `Definition` and catalog registration all return an error, so write the
constants. Convert received text only after comparing it with the constants.

Generation refuses `key=` together with `keys=`, a repeated or invalid key, two
keys that derive the same constant name and a generated name that handwritten
code already declares.

<a id="recipe-load-catalogs"></a>
## Load catalogs

Pass `os.DirFS` or a scoped `embed.FS` containing locale directories such as
`en/messages.json` and `ms/messages.json`. Loading is explicit and all-or-nothing.
One catalog can merge several files per locale. Directories normalize through the
existing BCP 47 locale parser and must belong to the configured supported set.

```json
{
  "cart": {
    "items": {
      "$plural": {
        "one": "{{name}} has one item",
        "other": "{{name}} has {{count}} items"
      }
    }
  }
}
```

`LoadMessages` loads the message catalog from the files and the supported locales:

<!-- compiled-source: tests/fixtures/consumer/configured/catalog.go#load-message-catalog -->
```go
func LoadMessages(ctx context.Context, files fs.FS, locales i18n.LocaleCatalog) (*i18n.Catalog, error) {
	return message.Load(ctx, files, locales, i18n.CatalogOptions{}, localization.CartArgsMessage().Registration())
}
```

Nested objects flatten with dots. Plain leaves are strings; plural leaves contain
only `$plural`. A plural declaration names its numeric Go parameter. `kind=ordinal`
selects ordinal rules; the default is cardinal. Forms are CLDR `zero`, `one`, `two`,
`few`, `many`, `other`; `other` is required and supplies an omitted category.
Rules use the locale of the selected translation, including fallback translations.
Decimal operands retain exact numeric value and use `decimal.Decimal`'s canonical
scale: `1.0` and `1` have the same plural semantics.

Rules come from the installed `golang.org/x/text/feature/plural` CLDR tables;
its `CLDRVersion` reports their version. Large integer/fraction operands retain
their rule-relevant digits through the package's
[operand API](https://pkg.go.dev/golang.org/x/text/feature/plural#Rules.MatchPlural),
without floating-point conversion or treating a large value as a small literal.

Templates accept only exact `{{parameter}}` placeholders from the declaration.
Substitution occurs once, so argument text containing braces is preserved. Output
is plain text and must be escaped for the destination HTML, URL or other context.
No expressions, functions or HTML trust are inferred from a translation.

Entries whose names start with a dot (`.DS_Store`, `.git`, `.gitkeep`) are ignored
at every level without being opened, as are regular files without a `.json`
suffix (`README.md`, editor backups). A `.json` file at the catalog root, nested
directories inside a locale, symlinks, unknown keys, unknown locales, duplicate
JSON keys, duplicate flattened keys, duplicates across files, locale aliases that
collide, malformed leaves and placeholders fail loading. Resource limits are 64
locales, 1,024 catalog files, 4,096 directory entries per directory, 1 MiB per
file, 16 MiB aggregate catalog data, 10,000 message declarations, 64 parameters
and 64 KiB per template/result. Inputs and metadata are copied.

Catalog validation errors use `fault.Invalid` with the locale, file and key where
known and a fixed reason. One example is
`invalid localization catalog (locale "ms", file "ms/cart.json", key "cart.items"): placeholder "nmae" is not a declared parameter`.
A duplicate key names the file that first defined it. Coordinates are quoted as
bounded ASCII; template text, JSON values and argument values are never included.
Declaration and argument errors similarly name the message key and parameter.
Filesystem callbacks are isolated and awaited through actual return. Directory
handles must implement `fs.ReadDirFile` so enumeration can be bounded; `embed.FS`,
`os.DirFS` and `os.Root.FS` support this. Choose `os.Root.FS` when the filesystem
root itself needs confinement against concurrent path replacement.

### Application-declared catalogs

`i18n.ReadTemplates(ctx, files, locales)` reads the same tree with the same
layout, limits and errors, but without message definitions, and returns the
templates by locale and key. An application can then declare keys of its own,
for example a parameter-free definition for each label its JSON catalog
defines, and compile both with `i18n.NewCatalog`, or pass the templates as
`application.FeatureDeclarations.Catalog` with the definitions in `Messages`.
A catalog built with `i18n.NewCatalog` translates the framework's own messages only
when it declares them too; otherwise they stay English.
`application.MessageDefinitions()` returns the set a configured application registers.
Compilation still rejects a placeholder the declaration lacks and plural forms on
a key declared without a plural parameter, naming the locale and key. Templates
from `ReadTemplates` carry no file names into those later errors.

<a id="recipe-catalog-trees"></a>
#### Several trees, and labels without a Go declaration

`application.CatalogDeclarations(ctx, locales, messages, trees...)` does this for
an application whose texts are in more than one tree. It returns the
`FeatureDeclarations` with the templates of all trees. `messages` are the
definitions with parameters; every other key of a tree becomes a definition
without parameters, so a new label needs only its text:

<!-- compiled-source: tests/fixtures/consumer/configured/catalog.go#catalog-trees -->
```go
func TranslatedApplication(deployment application.Settings, messages []i18n.MessageDefinition, shared, backend fs.FS) *application.Builder {
	return application.New(deployment).Features(func(application.Services) (application.FeatureDeclarations, error) {
		selection := deployment.Features.Locales
		locales, err := i18n.NewLocaleSet(selection.Default, selection.Locales...)
		if err != nil {
			return application.FeatureDeclarations{}, err
		}
		return application.CatalogDeclarations(context.Background(), locales, messages, shared, backend)
	})
}
```

A key that two trees write for one locale fails with `fault.Duplicate` naming the
key and the locale. A tree may translate the framework's own messages; their
definitions stay the framework's.

<a id="recipe-catalog-completeness"></a>
### Check completeness

Framework imports from `github.com/weiloon1234/Foundry-Go`: `i18n`.

A catalog accepts a missing translation and falls back at run time.
`i18n.CheckComplete` reports, for one application test, every declared key that a
configured locale lacks, every template whose key is not declared and every
template locale that is not configured:

<!-- compiled-source: tests/fixtures/consumer/localization/message_family.go#catalog-completeness -->
```go
// CheckTranslations is called from a test. files is one catalogue's merged tree,
// own are the application's definitions and builtIn are the framework's, from
// application.MessageDefinitions().
func CheckTranslations(ctx context.Context, locales i18n.LocaleCatalog, files fs.FS, own, builtIn []i18n.MessageDefinition) error {
	templates, err := i18n.ReadTemplates(ctx, files, locales)
	if err != nil {
		return err
	}
	return i18n.CheckComplete(ctx, i18n.Completeness{Locales: locales, Messages: own, BuiltIn: builtIn, Templates: templates})
}
```

Pass the templates of one catalog merged from all of its trees, as the
application loads them, not one tree at a time. A regional locale inherits its
supported parents. `BuiltIn` messages have English text in Go, so an English
locale may omit them, unless the default locale is another language whose
template English readers would then receive. Check the browser tree with the
definitions `i18n.DiscoverDefinitions` returns for it as `Messages`. When a browser
tree also translates framework messages, pass only those definitions as its
`BuiltIn`: every other one would be reported as missing. The error
lists at most 100 findings in key and locale order and counts the rest; it holds
keys and locales, never template text.

To require labels on validated request fields as well, see
[contract label findings](client-contracts.md#recipe-required-labels).

## Browser catalogs

See [generated browser message formatting](client-contracts.md#recipe-browser-messages).

<a id="recipe-request-locale"></a>
## Resolution and fallback

These recipes need no application model; the transport and helper types they use are declared or described on this page.

The same package also declares the welcome message:

<!-- compiled-source: tests/fixtures/consumer/localization/messages.go#welcome-message-input -->
```go
//foundry:message key=welcome
type WelcomeArgs struct {
	Name string `json:"name"`
}
```

`MessageCatalog` returns the application's catalog from its services:

<!-- compiled-source: tests/fixtures/consumer/configured/catalog.go#request-message -->
```go
func MessageCatalog(services application.Services) (*i18n.Catalog, error) {
	return services.Locales()
}

func WelcomeRequest(ctx context.Context, catalog *i18n.Catalog, name string) (i18n.Result, error) {
	locale, ok := i18n.RequestLocale(ctx)
	if !ok {
		return i18n.Result{}, errors.New("request locale is not selected")
	}
	return localization.WelcomeArgsMessage().Format(ctx, catalog, locale, localization.WelcomeArgs{Name: name})
}
```

Use the request selection already installed by the HTTP locale middleware.
`message.FormatRequest(ctx, catalog, message, args)` and
`catalog.RequestLabel(ctx, key)` do that selection: they use the locale on the
context, else the catalog default. Argument typing, template fallback and refusals
are those of `Format` and `Label`, so a selected locale that this catalog does not
support is refused. The text is plain and is not escaped. Use `WelcomeRequest` above
only where a missing selection must be an error:

<!-- compiled-source: tests/fixtures/consumer/localization/request_recipes.go#request-locale-format -->
```go
// Greet formats in the request's locale, or the catalog default without one.
func Greet(ctx context.Context, catalog *i18n.Catalog, name string) (string, error) {
	result, err := message.FormatRequest(ctx, catalog, WelcomeArgsMessage(), WelcomeArgs{Name: name})
	return result.Text, err
}

// ReadyLabel resolves a parameter-free catalog label in the same locale.
func ReadyLabel(ctx context.Context, catalog *i18n.Catalog) (string, error) {
	return catalog.RequestLabel(ctx, "enum.localization.status.ready")
}
```

Background work, such as a job or a mail, has no request. `Catalog.Resolve`
matches a stored locale, or selects the default when the stored value is empty,
unsupported or malformed; record the result on the context so later formatting
uses it:

<!-- compiled-source: tests/fixtures/consumer/localization/request_recipes.go#stored-locale -->
```go
// ForRecipient selects a stored locale for a job or mail: the supported locale
// or its nearest parent, else the catalog default.
func ForRecipient(ctx context.Context, catalog *i18n.Catalog, stored i18n.LocaleID) (context.Context, error) {
	locale, err := catalog.Resolve(string(stored), "")
	if err != nil {
		return nil, err
	}
	return i18n.WithLocale(ctx, catalog, locale)
}
```

Formatting with an explicit locale stays available through the
[typed message formatter](#recipe-declare-messages).

`Catalog.Resolve(preferred, acceptLanguage)` first considers an explicit locale,
then quality-sorted language candidates, then the configured default. Supported
parent tags can satisfy regional or extension tags; unrelated sibling locales
are not chosen. Malformed and zero-quality candidates are ignored. The header is
bounded to 8 KiB and 64 candidates. This is locale selection, not HTTP 406
negotiation: when none matches, the default is used.

`i18n.WithLocale(ctx, catalog, locale)` accepts only supported IDs.
`i18n.RequestLocale(ctx)` reads that request-local selection. HTTP applications can
use `http.Locale(catalog)` with the existing middleware API, or
`http.LocaleWith(catalog, http.LocaleNegotiation{QueryParameter: "lang", Cookie: "locale", Preferred: userLocale})`
to consult an explicit query parameter, a locale cookie and an application
preference (such as the authenticated user's stored locale) before the context
locale and Accept-Language. The query selector is request metadata: typed
endpoints ignore it unless they declare a parameter of the same name, and a
signed link still verifies when it is appended. Each value is matched against the catalog; malformed
or unsupported values defer to the next source, while a `Preferred` error is
returned as the shared error response. An authenticated preference needs the
actor, so install `LocaleWith` on the authenticated route or scope, inside its
authentication middleware; there it overrides a global `Locale`. Response cache and
`Vary: Accept-Language` policy remain explicit because the response may also depend
on a user's stored preference. The framework's `LocaleSet` and `*Catalog` run no
application code, so `WithLocale` and `SnapshotLocales` read them directly without
an isolation goroutine; other `LocaleCatalog` implementations remain isolated.

`LocaleSet.Match(id)` is the one parent-locale rule. It returns `id` when it is
supported, otherwise the first supported locale of this list:

1. a parent tag: `en-GB` → `en`, `zh-Hant-TW` → `zh-Hant`;
2. the language with the script that the tag implies: `zh-CN` → `zh-Hans`,
   `zh-TW` and `zh-HK` → `zh-Hant`;
3. the bare language, unless the tag names another script than that language
   implies: `zh-Hans` → `zh` and `sr-Cyrl` → `sr`, but `zh-Hant` never `zh` and
   `sr-Latn` never `sr`.

It never selects an unrelated sibling. With `zh-CN` and `zh-TW` supported, `zh`
and `zh-HK` match nothing; name the scripts instead, `zh-Hans` and `zh-Hant`. The
implied scripts come from CLDR through `golang.org/x/text/language`. In a browser,
`matchLocale(tag)` of the generated client applies the same rule to the exported
catalog. `MatchTag` parses
external text first, and `MatchAcceptLanguage` applies the header rules above.

UI lookup tries the requested locale, its supported parents, then the configured
`CatalogOptions.Fallback` (the default locale when omitted). With `en-GB`, `en`
and default `ms` supported, an `en-GB` request uses an `en-GB` translation, then
`en`, then `ms`. It does not try arbitrary other supported locales.
`Result.Fallback` identifies a fallback translation. When a registered message is
absent in the whole chain, `Result.Missing` is true and `Text` contains its key.
This is a successful, diagnosable missing translation; it does not log argument
values. An undeclared dynamic key or incompatible arguments is a configuration
error. Model-content `LocaleSet.Fallbacks` uses the same parents: requested,
supported parents, the default, then the remaining supported locales in lexical
order.

## Locale preferences

`i18n.LocaleResolver[S]` selects a locale for a typed subject — an HTTP request,
an authenticated user or a notification recipient — from ordered steps, then the
catalog default. This example uses an application-owned recipient:

<!-- compiled-source: tests/fixtures/consumer/localization/resolver_recipes.go#locale-recipient -->
```go
// Recipient supplies a saved preference and the request language header.
type Recipient struct {
	Locale         i18n.LocaleID
	AcceptLanguage string
}
```

Inputs: `ctx context.Context`, `catalog *i18n.Catalog`, `recipient *Recipient`.

<!-- compiled-source: tests/fixtures/consumer/localization/resolver_recipes.go#resolve-recipient-locale -->
```go
resolver, err := i18n.NewLocaleResolver(catalog,
	i18n.ContextLocale[*Recipient](),
	i18n.Preferred("user", func(ctx context.Context, r *Recipient) (i18n.LocaleID, bool, error) {
		return r.Locale, r.Locale != "", nil
	}),
	i18n.AcceptLanguage(func(r *Recipient) string { return r.AcceptLanguage }),
)
if err != nil {
	return ctx, i18n.Resolution{}, err
}
// The returned Resolution's Locale is supported; its Source is "context", "user",
// "accept_language" or "default" ("user" is this application's source name).
// WithResolvedLocale also attaches the supported locale to the context.
return resolver.WithResolvedLocale(ctx, recipient)
```

`ContextLocale` uses a locale recorded by `WithLocale`. `Preferred` adapts an
explicit or stored preference under an application source name (a semantic
identifier; `context`, `accept_language` and `default` are reserved). An unsupported
stored locale falls back to its nearest supported parent or
defers to the next step. A stored ID that is malformed or not canonical, such as
`en_US` or `en-us`, is treated as no preference: the step defers and
`Resolution.Ignored` names the first such step, so one bad profile value never breaks
that user's requests. Normalize input with
`ParseLocale` before storing it. `AcceptLanguage` reads a header value from
the subject with the bounds and quality rules above. Mail and notification
delivery typically use a recipient preference without a header step.

Every call takes one supported-locale snapshot. Lookup failures, contained
panics and cancellation return an error instead of silently selecting the
default. Lookups run as application callbacks with panic containment but no
goroutine, must honor `ctx` and be concurrency-safe. A resolver accepts at most
16 distinct steps, is immutable and can be shared across requests and workers.

Dynamic applications explicitly supply `i18n.MessageDefinition` and call
`Catalog.FormatDynamic` with typed `Text`, `Number` and `Boolean` arguments. They
receive runtime signature checks rather than generated Go argument typing.

<a id="recipe-feature-labels"></a>
## Feature labels

An enum declares its labels with `//foundry:enum labels=...`:

<!-- compiled-source: tests/fixtures/consumer/localization/messages.go#enum-labels -->
```go
//foundry:enum labels=enum.localization.status
type Status string

const (
	Draft Status = "draft"
	Ready Status = "ready"
)
```

Field labels belong on [DTO declarations](validation.md#recipe-field-labels).
Keep their default-language source in the shared JSON catalog. Reuse semantic
keys; catalog placement and which locales an application enables remain app policy.
The generated client gets the labels of each enum that it uses
[without a registration](client-contracts.md#recipe-enum-labels).

- `//foundry:enum labels=enum.account.status` emits a label key for each actual
  constant, using its snake-case Go name. Unannotated enum output remains unchanged.
  When constants repeat their type's name, as in a shared enums package,
  `//foundry:enum labels=projects.status trim_type=true` drops it from the keys:
  `ProjectStatusDraft` gets `projects.status.draft`. Every case must then begin
  with the type name followed by a capitalized word or digit, or generation fails
  naming the constant. Case names in descriptors and the manifest stay the Go
  names.
  `Descriptor.LabelDefinitions()` contributes parameter-free catalog entries once
  per distinct key, so explicit cases can share a label;
  `Definition().Cases` includes the same labels and exact wire values. `Label` and
  `LabelKey` reject unknown enum values. A descriptor validates once per
  `Describe` result; retain it for repeated label lookups.
- Generated validation fields support `WithLabelKey(message.Key())`. Descriptions
  and issues retain that key separately from the JSON Pointer. `Errors.LocalizeLabels`
  returns copied diagnostics and keeps the static label if its registered
  translation is missing. That method leaves rule messages unchanged; `Errors.Localize` also renders them from shared recipes.
- `Permission.WithLabelKey` contributes `PermissionDescription` metadata while
  preserving its exact registered policy identity and fresh authorization behavior.
  A label never grants a permission.
- Datatable dependencies can use the catalog as `Locales` and `catalog.Label` as
  `Labels`. Exports keep their explicitly recorded locale.

The independent [localization consumer](../../tests/fixtures/consumer/localization/messages.go)
and its [tests](../../tests/fixtures/consumer/localization/localization_test.go)
contain generated-message, enum, validation, permission and concurrent HTTP usage.
