# Request-aware validation messages

Built-in rules now carry a message key, typed declaration arguments and an English
fallback. HTTP renders them with the selected request locale. This changes human
text; status, issue code, JSON Pointer, order and truncation remain stable. Decoding
still returns 400 and rule rejection returns 422. Infrastructure failures retain
safe 500 responses.

<a id="agent-entry"></a>
## Agent entry

- [Configure request-aware messages](#recipe-configure-messages)
- [Translate rules and non-HTTP errors](#recipe-translate-rule)
- [Declare and load catalogs](localization.md#recipe-load-catalogs)
- [Register phone messages](phone.md#recipe-phone-messages)

<a id="recipe-configure-messages"></a>
## Configured applications

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `i18n`, `validation`.
In the examples, `localization` is the application's own package of message and
validation declarations.

Enable `settings.Features.Locales.Enabled` and configure its `Default`, `Locales`
and optional `Fallback`. The HTTP kernel automatically applies `http.Locale` and
registers `application.MessageDefinitions()`: the validation, HTTP and pagination
messages. An application that builds its own catalog declares the same set by
calling it, so a message the framework adds later is not missed.
Keep authored text in JSON catalogs. Load it with `i18n.ReadTemplates` and supply
`application.FeatureDeclarations.Catalog`; only your own additional message
signatures go in `Messages`. Pass deployment settings with locales enabled and
use their selected default and supported set:

<!-- compiled-source: tests/fixtures/consumer/configured/catalog.go#configured-catalog -->
```go
func CatalogApplication(ctx context.Context, deployment application.Settings, files fs.FS, messages []i18n.MessageDefinition) (*application.App, error) {
	selection := deployment.Features.Locales
	locales, err := i18n.NewLocaleSet(selection.Default, selection.Locales...)
	if err != nil {
		return nil, err
	}
	templates, err := i18n.ReadTemplates(ctx, files, locales)
	if err != nil {
		return nil, err
	}
	return application.New(deployment).Features(func(application.Services) (application.FeatureDeclarations, error) {
		return application.FeatureDeclarations{Messages: messages, Catalog: templates}, nil
	}).Build(ctx)
}
```

Built-in validation keys replace the `foundry.` rule prefix with `validation.`.
Every rule accepts a text `attribute`. Length/item bounds add numeric `min` or
`max`; file size adds numeric `bytes`; `validation.decimal_places` adds numeric
`places`. These select plural forms. Numeric bounds and divisors preserve their
exact declared text. Comparison/date bounds use text `other`, and
`validation.date_format` uses text `format`. Relative time rules have
parameter-free keys (`validation.after_now`, `after_or_equal_now`, `before_now`,
`before_or_equal_now`, `after_today`, `after_or_equal_today`, `before_today`,
`before_or_equal_today`), as do `validation.image_dimensions` and
`validation.unique_all`. Inspect `validation.MessageDefinitions()` for the
complete signatures.

`Dynamic` rules and `Hook` reports may choose a message at check time with
`validation.RejectWith(generatedMessage, args)`; it renders in the request locale
with the rule's declared message as English fallback, and its `attribute`/`other`
arguments must be text like other validation messages.
HTTP envelope keys are `http.error.<error_code>`; parameter-free decoding keys are
`http.input.type`, `key`, `null`, `required`, `unknown`, `value` and `length`.
Pagination labels its page number and size parameters with `http.pagination.page`
("Page") and `http.pagination.size` ("Page size").

A generated field's `WithLabel` supplies its public name; `WithLabelKey` selects
a parameter-free catalog message with that static name as fallback. Unlabeled
fields use their wire name in message text. Comparisons carry both field labels;
scalar collection items keep their parent label and original index paths.

Contract export and its check mode refuse label keys missing from an enabled locale and its supported parents. See [contract label findings](developer-tooling-and-testing.md#contract-labels) for the fix.

Explicit request locale wins, followed by `Accept-Language` and the configured
default. Catalog lookup tries that locale, then configured fallback, then the
rule's English text, even when English is not enabled. Error responses include
`Content-Language` for the selected audience and `Vary: Accept-Language`, alongside
`Cache-Control: no-store`. Individual missing messages can still contain English.
Successful responses retain their own language/cache policy.

<a id="recipe-translate-rule"></a>
## Typed overrides and non-HTTP use

A rule's translated message takes its arguments from a struct tagged `//foundry:message`:

<!-- compiled-source: tests/fixtures/consumer/localization/messages.go#rule-message-arguments -->
```go
// RuleArgs is approved declaration data, never submitted field contents.
//
//foundry:message key=profile.validation.name
type RuleArgs struct {
	Attribute string `json:"attribute"`
	Team      string `json:"team"`
}
```

The rule below validates another struct of the same package. `foundry generate`
produces `RuleArgsMessage()` and `WelcomeArgsValidationFields()` from the declarations:

<!-- compiled-source: tests/fixtures/consumer/localization/messages.go#welcome-message-input -->
```go
//foundry:message key=welcome
type WelcomeArgs struct {
	Name string `json:"name"`
}
```

The field rule attaches the message to `Name`:

<!-- compiled-source: tests/fixtures/consumer/localization/validation.go#translated-field-rule -->
```go
func NameRule() validation.Rule[WelcomeArgs] {
	return validation.Rules(validation.WithLabelKey(validation.WithLabel(WelcomeArgsValidationFields().Name, "Name"), "fields.name"), validation.WithTranslation(
		validation.WithMessage(validation.NonBlank[string](), "Enter your name."),
		RuleArgsMessage(), RuleArgs{Team: "Foundry team"},
	))
}
```

`WithMessage` is literal and wins over translations, including `{{braces}}`.
`validation.WithTranslation(rule, GeneratedMessage(), Args{...})` attaches the
existing generated `message.Message[Args]` contract. Go checks the argument owner
and preserves the rule's value type. These arguments are approved public
**declaration data**, captured once; never pass submitted passwords or other
secrets. Optional text `attribute` and `other` arguments receive bound labels.
Without a bound field, explicitly supplied arguments are preserved.
The rule's current English message remains the literal fallback. Call
`WithMessage` first to customize that fallback, or last for an unconditional literal.

See the executable [typed override](../../tests/fixtures/consumer/localization/validation.go)
and [configured HTTP acceptance](../../tests/fixtures/consumer/configuredprofile/localization_test.go).
Apply an override to `validation.Rules(field, ...)` for field-specific wording.
Custom rules use exactly the same `WithTranslation` function.

Register the generated message with the catalog owner and supply its placeholders
in every enabled locale. Do not use literal overrides for public localized errors.
The [catalog loading recipe](localization.md#recipe-load-catalogs) owns message
registration and JSON loading.

<!-- compiled-source: tests/fixtures/consumer/configured/catalog.go#localize-validation -->
```go
func CheckName(ctx context.Context, catalog *i18n.Catalog, locale i18n.LocaleID, name string) error {
	err := validation.Check(localization.NameRule(), ctx, localization.WelcomeArgs{Name: name}, validation.DefaultLimits())
	var rejected *validation.Errors
	if !errors.As(err, &rejected) {
		return err
	}
	localized, err := rejected.Localize(ctx, catalog, locale)
	if err != nil {
		return err
	}
	return localized
}
```

Direct `validation.Check` returns English diagnostics. CLI/worker callers can explicitly
use `rejected.Localize(ctx, catalog, locale)` to obtain an owned translated copy;
`LocalizeLabels` continues to change labels only. Rules, errors and catalogs can
be shared across concurrent locale requests without mutation.

For direct router assembly, include framework message definitions when creating
the catalog and apply `http.Locale(catalog)`. A directly wrapped router and the
configured HTTP kernel validate registered signatures before serving. When hiding
a router behind custom middleware, call `validation.ValidateMessages` on each
endpoint's validation description yourself. Missing optional signatures are fine;
registered conflicting signatures or parameterized field labels are errors.
Unknown placeholders and malformed templates fail catalog construction. Runtime
presentation failures retain safe English rejection diagnostics.

## Generated browser validation

`Spec.Translation` exports the same owned recipe used by Go. The generated client
renders its English fallback, including labels and bounds. Pass
`ClientOptions.validationMessages` with `{locale, translations, fallback?}` to
translate browser rule diagnostics. Templates use the same `{{argument}}` placeholders
and plural form names; labels are parameter-free strings. Invalid/missing client
translations use exported English text. `Intl.PluralRules` handles supported
numeric arguments; bounds beyond JavaScript's exact integer range or with more
than 20 fractional digits use English rather than rounding. Go catalog rendering
continues to select plural forms using exact decimal arguments. Render text with
the escaping required by your UI.

Browser localization does not execute unsupported rules: server-only rules remain
in `skipped` and `complete` stays false. The HTTP server remains authoritative. Strict client wire/codec errors retain their existing code-based diagnostics.

Regenerate exported frontend adapters with the same framework version. Rule
metadata now includes an additive `translation` field; older strict manifest
readers may reject it. The HTTP error DTO shape is unchanged, while human message
text deliberately becomes label-aware and locale-dependent.

## Acceptance

The final native `make verify` passed with required PostgreSQL, Redis, TypeScript
and real gopls checks, including independent consumers, compiler negatives and
current generation. Relevant framework and consumer races passed. The review
also tightened client output bounds and preserved explicit unbound message
arguments.
