# Typed validation

See [request-aware validation messages](validation-messages.md) for automatic HTTP
rendering, built-in translations, typed overrides and generated client presentation.

See [expanded rules and concurrent validation](validation-expanded.md) for the
full rule catalog, typed model lists and bounded concurrent database/API checks.

<a id="agent-entry"></a>
## Agent entry

- [Compose field rules](#recipe-compose-rules)
- [Check values outside HTTP](#recipe-check-values)
- [Write a custom rule](#recipe-custom-rule)
- [Label generated fields](#recipe-field-labels)
- [Refuse a field after validation](#recipe-reject-body-field)
- [Validate exact decimals](#recipe-decimal-precision)
- [Use advisory database checks](#recipe-database-rules)
- [Handle omitted and null fields](http-presence.md#recipe-presence)
- [Normalize phone numbers](phone.md#recipe-normalize-phone)

<a id="recipe-compose-rules"></a>
## Compose typed field rules

Foundry generates validation fields from `//foundry:dto` structs using the same
JSON names, promotion rules and field types as the DTO's transport descriptor.
Applications compose ordinary Go rule values and inject dependencies explicitly.
Validation leaves input values unchanged.

The [consumer HTTP validation fixture](../../tests/fixtures/consumer/httpvalidation/validation.go)
adds rules to an existing typed endpoint.

`dto`, `routes`, and `filters` below are application packages containing the request,
response, path and query declarations. Pass the application endpoint explicitly.

The URL and validation recipes use these concrete transport declarations; run `foundry generate` after declaring them.

`httpkernel` (called `routes` in validation) owns the path.

`models.Status` is the application's string-backed `//foundry:enum`, with `StatusActive = "active"` and `StatusDisabled = "disabled"`; generate its enum descriptor with the model package.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `contract`, `database`, `validation/database` as `databasevalidation`, `decimal`, `email`, `auth/emailverification`, `fault`, `http` as `foundryhttp`, `imaging`, `validation/imaging` as `imagingvalidation`, `auth/mfa`, `model`, `decimal/money`, `database/orm`, `auth/password`, `auth/passwordreset`, `storage`, `temporal`, `validation`, `value`.

<!-- compiled-source: tests/fixtures/consumer/httpkernel/path_declarations.go#user-path-declaration -->
```go
//foundry:path pattern=/users/{user}
type UserPath struct {
	User model.ID[models.User]
}
```

`httpquery` (called `filters` in validation) owns the query.

<!-- compiled-source: tests/fixtures/consumer/httpquery/floats.go#floating-url-types -->
```go
type Latitude float32
type Distance float64
type Distances []Distance

//foundry:query
type NearbyInput struct {
	Latitude  Latitude
	Maximum   value.Optional[Distance]
	Distances Distances `query:"distance"`
}

//foundry:path pattern=/positions/{latitude}
type PositionPath struct{ Latitude Latitude }
```

`httpdto` (called `dto` in validation) owns the request and response.

<!-- compiled-source: tests/fixtures/consumer/httpdto/dto.go#patch-presence -->
```go
//foundry:dto http=body
type UpdateUser struct {
	Email    value.Optional[string]                 `json:"email,omitzero"`
	Nickname value.Optional[value.Nullable[string]] `json:"nickname,omitzero"`
	State    value.Optional[models.Status]          `json:"state,omitzero"`
}
```

`UserResponse` is a response DTO with a typed ID, a text field and an enum:

<!-- compiled-source: tests/fixtures/consumer/httpdto/dto.go#user-response-contract -->
```go
//foundry:dto http=response
type UserResponse struct {
	ID    model.ID[models.User] `json:"id"`
	Email string                `json:"email"`
	State models.Status         `json:"state"`
}
```

Here `models.User` is your application model, and `models.Status` is its string-backed enum with the `StatusActive` member.

<!-- compiled-source: tests/fixtures/consumer/httpvalidation/validation.go#update-endpoint-type -->
```go
type UpdateEndpoint = foundryhttp.Endpoint[routes.UserPath, filters.NearbyInput, dto.UpdateUser, dto.UserResponse]
```

The application owns `Account` and `models.User` and any generated tables or identities used below.

Add labelled rules to the update endpoint:

<!-- compiled-source: tests/fixtures/consumer/httpvalidation/validation.go#validate-http-body -->
```go
func validatedUpdate(endpoint UpdateEndpoint) UpdateEndpoint {
	return foundryhttp.ValidateBody(endpoint,
		validation.Rules(validation.WithLabel(dto.UpdateUserValidationFields().Email, "Email address"), validation.Optional(validation.NonBlank[string]())),
		validation.Rules(validation.WithLabel(dto.UpdateUserValidationFields().Nickname, "Display name"), validation.Optional(validation.Nullable(validation.MinLength[string](2)))),
	)
}
```

`Email` remains `value.Optional[string]`; `Nickname` remains
`value.Optional[value.Nullable[string]]`. A rule for another value or DTO type
fails compilation. The application does not repeat JSON names or write selectors.
Models remain separate from request/response DTOs.

## Execution and HTTP responses

`ValidateBody`, `ValidateQuery`, `ValidatePath` and `ValidateHeaders` add rules
in declaration order. `ValidateInput` accepts a rule for the complete concrete
`http.Input[P, Q, B]`, including request-level custom checks. These functions return
independent endpoint declarations. Empty or invalid rule declarations fail
registration; they do not silently disable validation.

Foundry decodes input, executes rules, and calls the handler only after validation
passes. Body diagnostics include paths such as `/body/email`; query and path
rules use their corresponding source prefixes. Request-level checks can report
at the root. Business transactions remain explicit domain operations.

Rejected rules produce HTTP 422 with the shared `contract.Issue` fields `path`,
`code` and optional `message`/`label`/`label_key`. Messages and labels are
public text declared or chosen by the framework or the application; do not put
submitted values in them. A submitted map key can appear in `path`, and the
message for an unsupported locale key names that key.
`issues_truncated` reports when the issue cap stopped further checks. Decoding
errors remain 400; validation work/value bounds return 400, a cancelled or expired request
during validation returns 503 `unavailable`, and rule infrastructure or panic failures return 500 without field
details. A validation failure is distinct from an incomplete validation attempt.

The ordinary HTTP error writer also recognizes wrapped `*validation.Errors`.
An explicitly classified internal error keeps its cause private, even when the
cause contains validation errors. Neither arbitrary error text nor submitted
values become public messages.

## Descriptor functions

`Field[T, V]` and `Rule[T]` are immutable, methodless handles. Pass the
handle first to validation functions.

`validation.Rules(field, rules...)` attaches rules to a field descriptor.
`validation.Check(rule, ctx, input, limits)` executes the graph. Configure field
labels with `validation.WithLabel` or `validation.WithLabelKey`, and issue messages
with `validation.WithMessage`.

Inspect handles with `validation.FieldName`, `validation.DescribeRule` and
`validation.Select`. `validation.ValidateField` and `validation.ValidateRule`
validate declarations; `validation.CheckProhibitions` runs the prohibition phase.

Use `validation.Rules[Request, string]` or `validation.Check[Request]` as
function values. The handles have no methods, so there is no bound method value
to pass; capture the rule once in a function instead:

<!-- compiled-source: tests/fixtures/consumer/validationrules/rules.go#registration-input -->
```go
//foundry:enum
type OrganizationKind string

const (
	Personal OrganizationKind = "personal"
	Business OrganizationKind = "business"
)

//foundry:dto
type Registration struct {
	Kind    OrganizationKind       `json:"kind"`
	Email   string                 `json:"email"`
	Company value.Optional[string] `json:"company,omitzero"`
	Tags    []string               `json:"tags"`
}
```

Inputs: `rule validation.Rule[Registration]`.

<!-- compiled-source: tests/fixtures/consumer/validationrules/guide_recipes.go#bind-validation-rule -->
```go
bound := rule
check := func(ctx context.Context, input Registration, limits validation.Limits) error {
	return validation.Check(bound, ctx, input, limits)
}
```

An interface that requires a method needs an explicit application adapter type.

<a id="recipe-check-values"></a>
## Using rules outside HTTP

The rules below belong to the `UpdateUser` request DTO declared above;
`foundry generate` produces `UpdateUserValidationFields()`. Build the rule once and
check an input with it:

<!-- compiled-source: tests/fixtures/consumer/httpdto/validation_recipes.go#patch-rules -->
```go
func UpdateRules() validation.Rule[UpdateUser] {
	f := UpdateUserValidationFields()
	return validation.All(
		validation.Rules(f.Email, validation.Optional(validation.Bail(validation.NonBlank[string](), validation.Email[string]()))),
		validation.Rules(f.Nickname, validation.Optional(validation.Nullable(validation.MinLength[string](2)))),
	)
}
```

`CheckUpdate` validates an input outside HTTP:

<!-- compiled-source: tests/fixtures/consumer/httpdto/validation_recipes.go#check-update -->
```go
func CheckUpdate(ctx context.Context, input UpdateUser) error {
	return validation.Check(UpdateRules(), ctx, input, validation.DefaultLimits())
}
```

`validation.Check(rule, ctx, input, limits)` is usable from services, commands and jobs.
It returns nil only after every applicable check passes. Inspect
`*validation.Errors` with `errors.As`; `Issues()` returns an independent slice
and `Truncated()` describes the issue cap. `LimitError`, cancellation and internal
failures remain separate outcomes.

`All` checks children in order and accumulates bounded diagnostics. `Bail` stops
its own sequence after the first rejection; an enclosing `All` may continue
with other fields. `validation.Each` validates slice elements in order and includes their
indices in issue paths. `EachKey` and `EachValue` validate map keys and values in
ascending key order with entry paths such as `/labels/en`; they accept native
string or integer keys and reject key types with custom codecs. Configure
traversal, depth, issue and text limits through `validation.Limits`; HTTP uses
`EndpointLimits.Validation`.

A sequential tree of framework rules runs inline in the caller's goroutine. Valid input
allocates no issue storage and no JSON Pointer path strings; paths are built only
for rejected values. A tree containing an application callback (`Custom`,
`Dynamic`, `Hook`, a lookup, `Provide` or image measurement) runs in one owned
goroutine per `Check`.

For explicit adapters, `DefineField[T, V]` is the typed constructor used by
generation. Generated DTO fields are the normal application entry point.

## Presence, nulls and native values

- `Present[T]` requires an `Optional[T]` to have been supplied, including a zero
  or null inner value. `Optional` skips omission and validates present values.
- `Nullable` skips explicit null; `NotNull` rejects it. Compose wrappers for
  patches instead of inferring wire presence from ordinary Go zero values.
- `NonBlank` rejects [blank text](#text-that-can-be-stored) and never changes a
  value. `MinLength` and `MaxLength`
  count Unicode code points. `Matches` uses Go regular-expression semantics.
- `Min` and `Max` compare native or named numbers in their original type; integer
  comparisons do not pass through floating point. Floating-point bounds and
  values must be finite. `DecimalMin` and `DecimalMax` preserve exact decimals.
- `Compare` binds two fields with the same request and value types to a
  `Rule[Pair[V]]`. `Same` and `Different` provide scalar comparisons; custom pair
  rules support other concrete types. Rejections use the first field's location,
  and metadata retains the second field's declared name.

Generated selectors follow the actual JSON-winning Go field, including a field
promoted past an ignored shadow. A field promoted through an embedded pointer
adds an outer `Optional` to preserve the pointer's absence. When promoted fields
share a Go name, generated `Field_…` aliases retain their distinct Go paths;
inspect their generated comments and concrete types through gopls. Properties
must have an accessible Go selector and a type the generating package can name.

<a id="recipe-custom-rule"></a>
## Custom rules and metadata

`SingleLineName` is a custom rule with a translated message:

<!-- compiled-source: tests/fixtures/consumer/httpdto/validation_recipes.go#custom-translated-rule -->
```go
func SingleLineName() validation.Rule[string] {
	rule := validation.Custom(validation.Spec{ID: "rules.single_line_name", Message: "Enter a name on one line."},
		func(_ context.Context, name string) (bool, error) {
			return !strings.ContainsAny(name, "\r\n"), nil
		})
	return validation.WithTranslation(rule, localization.RuleArgsMessage(), localization.RuleArgs{Team: "Support"})
}
```

`localization` is the application's own package; it declares `RuleArgs` and
generates `RuleArgsMessage()`. Declare and register the typed arguments through
[translated rule messages](validation-messages.md#recipe-translate-rule). Reuse the
same domain rule across HTTP, console input and provisioning. Sign-in validation
checks format; account existence belongs to the credential verifier.

`Custom[T]` takes a `Spec` and `func(context.Context, T) (bool, error)`. Return
`(false, nil)` to reject input and an error when execution fails. Callbacks must
finish their work and observe cancellation; Foundry waits for their resource
ownership to end. Panics and `runtime.Goexit` become internal failures. Panics
in selectors and value methods are also internal failures. In a sequential tree
without application callbacks they run inline, so `runtime.Goexit` there ends
the caller's goroutine. Parallel workers contain an abnormal exit in their branch.

`Dynamic[T]` chooses the rejection message at check time. Its callback returns
the zero `Rejection` to accept, `validation.Reject(text)` for literal public
text, or `validation.RejectWith(generatedMessage, args)` for a typed catalog
message with check-time arguments such as a remaining quota. The spec supplies
the stable code and declared message; `Reject("")` uses that declared message.

`Hook[T]` runs an application callback after the preceding rules in its
sequence and receives a `*Report`. `report.Add("items", "3", "sku")` records an
issue at `/items/3/sku` relative to the hook's input; `AddRejection` adds a
check-time message. Place a hook after field rules in `Bail` when it needs them
to pass first. Reports are valid only during the call, respect the issue cap and
are not safe for concurrent use. Returned errors are execution failures.

Reuse a custom rule value when applying the same semantic ID to multiple fields.
Different definitions with one ID are rejected. Built-in `foundry.*` IDs are
reserved. `WithMessage` overrides a leaf's public text while retaining its rule
behavior and definition identity.

`validation.DescribeRule(rule)` returns owned metadata from the same rule tree
used by `Check`. Endpoints include this tree in `EndpointInfo.Validation`.
Custom rules and Go regular expressions are marked server-only. A rule whose Go value differs from
its wire form (a named type with its own codec, `json.Number`, `[]byte`) is also
marked `Transformed`: its bounds count the decoded value, so clients do not apply
them to the wire text. A rule on a carrier of that value (`Required`,
`RequiredNullable`, `Prohibited`, `ProhibitedNullable`, a `Locales`
requirement, a comparison of a `Pair`) is marked the same way, since it judges
the carried value.

<a id="publish-bounds"></a>
## Publishing bounds to clients

A custom rule publishes its bounds by composing built-in rules, which clients
read as [field limits](client-forms.md#recipe-field-facts) and the server enforces, so
a published bound is always applied.

Declare the application message and generate `UsernameArgsMessage`. The validator supplies the bound field label as `attribute`:

<!-- compiled-source: tests/fixtures/consumer/validationrules/username.go#username-message-arguments -->
```go
// UsernameArgs supplies the field label to the application's username-format message.
//
//foundry:message key=validation.username
type UsernameArgs struct {
	Attribute string `json:"attribute"`
}
```

`Username` builds a custom rule from a specification and a format check:

<!-- compiled-source: tests/fixtures/consumer/validationrules/guide_recipes.go#publish-username-bounds -->
```go
func Username(spec validation.Spec, check func(context.Context, string) (bool, error)) validation.Rule[string] {
	format := validation.WithTranslation(validation.Custom(spec, check), UsernameArgsMessage(), UsernameArgs{})
	return validation.Bail(validation.NonBlank[string](), validation.LengthBetween[string](5, 24), format)
}
```

Supply the custom specification and format check to `Username`.
`WithTranslation` wraps the custom leaf, not the composition. A bound failure
then reports the built-in code and message (`foundry.min_length`), and the custom
message remains for the format. A bound counts the submitted text, before any
trimming the check performs, so a value padded with spaces near the limit is
rejected. A sign-in request keeps its own composition without length bounds, so
a client never limits what someone may type to sign in.

A client marks a field required when Go rejects an empty value on the required
path — either because its framework wire codec rejects empty text (`model.ID`,
`decimal.Decimal`, `temporal.*`, `password.Plaintext` and the others under
[non-empty wire codecs](#non-empty-wire-codecs)) or because an enum, upload, or
rule rejects empty (see [field facts](client-forms.md#recipe-field-facts)).
Where an empty plain string must be refused, declare it. A password that is
verified rather than set takes no strength policy and must not be trimmed (a
password may consist of spaces). A decoded `password.Plaintext` field already
refuses empty text; for a value checked outside decoding,
`validation.PasswordValue[password.Plaintext](validation.PasswordOptions{MinLength: 1, MaxLength: password.MaxPasswordBytes})`
refuses only an empty one.

## Conditions, enums and collections

`When(condition, rules...)` runs a branch when its typed condition passes.
`Unless` runs it when the condition rejects. The condition's diagnostic stays
private; cancellation and infrastructure errors still fail the whole check.
Conditions and branches share the work budget. Reuse pure condition rules so
validation does not cause domain side effects.

These examples reuse the `Registration` DTO and `OrganizationKind` enum declared
under [Descriptor functions](#descriptor-functions).

These rules combine enum, conditional (`When` and `Unless`) and collection rules for a registration:

<!-- compiled-source: tests/fixtures/consumer/validationrules/rules.go#conditional-registration-rules -->
```go
fields := RegistrationValidationFields()
business := validation.Rules(fields.Kind, validation.OneOf(Business))
rules := validation.All(
	validation.Rules(fields.Kind, validation.Enum(Business.EnumDescriptor())),
	validation.Rules(fields.Email, validation.Email[string]()),
	validation.When(business, validation.Rules(fields.Company, validation.Bail(validation.Present[string](), validation.Optional(validation.NonBlank[string]())))),
	validation.Unless(business, validation.Rules(fields.Company, validation.Absent[string]())),
	validation.Rules(fields.Tags, validation.MinItems[[]string](1), validation.MaxItems[[]string](8), validation.Distinct[[]string](), validation.Each[[]string](validation.NonBlank[string]())),
)
```

`Company` is `value.Optional[string]`. `Absent` rejects every supplied value,
including an empty string or a nullable inner value. It specifically requires
omission. `Pointer` skips nil pointers and validates non-nil values; `NotNil`
requires a non-nil pointer. Ordinary pointers do not distinguish JSON omission
from null.

`OneOf` and `NotOneOf` retain native scalar types and exact integer values.
They own their membership lists and reject duplicate or invalid declarations.
`DistinctIgnoringCase` compares text elements after Unicode case folding and is
server-only.
`Enum` uses the existing generated descriptor, including its actual JSON cases.
`MinItems` and `MaxItems` accept ordinary or named slices; nil and empty slices
have length zero. `Distinct` checks scalar elements with native equality and
bounded work. It reports at the collection path. `validation.Each` reports element paths.
None of these rules normalize input.

## Format rules and wire representations

String rules include `Email`, `URL`, `IP`, `IPv4`, `IPv6`, `UUID`, `Date`,
`Time`, `DateTime`, `LocalDateTime` and `JSON`. Named string types retain their
type. `Email` accepts a single bare mailbox without display names, comments or
invisible characters. The framework's own mailers accept less: ASCII only, no quoted
part, at most 64 bytes before the `@` and 254 in all. Check an address that they send to
with a `validation.Custom` rule that calls `email.NewAddress(address, "")`, so that nobody
registers with an address that never receives mail. Use that rule where an address is set,
not at a sign-in: an account that already has another address could not sign in any more.
URL requires an absolute HTTP/HTTPS
URL with a hostname. These rules perform no DNS or reachability checks. `DateFormat[S](layout)` accepts text written exactly
in a Go reference-time layout such as `"02/01/2006"`; the value must format back
to the same text, and the layout itself must round-trip. IP literals reject zones and CIDR suffixes. UUID
and temporal checks reuse Foundry's parsers; UUID representation permits the nil
UUID. JSON uses the shared strict parser and rejects duplicate object keys.

Metadata marks Go-specific parser rules and native rules on custom wire-coded
scalars as server-only. For example, a named string may hold `"YES"` while its
JSON codec emits `"yes"`; native `OneOf` cannot claim to operate on both values
identically. `Enum` instead exports the descriptor's validated wire cases.
Collection metadata accounts for custom container codecs and base64 byte slices.
Detection does not invoke codecs; enum declaration validation executes them at
construction inside the owned callback boundary. Client generation must retain
these distinctions and the exact numeric metadata.

## Text that can be stored

Blank text shows nothing to a reader: it is empty or holds only white space,
invisible characters such as U+200B, U+FEFF and U+2800, and direction marks. One
visible character is enough, so an emoji or a Persian or Hindi word, which hold
invisible joiners, is not blank. `NonBlank`, `NonEmpty` and `Required` reject
blank text. The generated client decides the same.

Every built-in rule on text also rejects invalid UTF-8 and a NUL character, which
PostgreSQL text cannot hold. A field without any rule reaches the database codec,
which refuses such a value as an internal failure, so give each stored text field
at least a `MaxLength`. `Locales` checks the keys of the map and which locales have
text, not the texts themselves; give them their own rules with `EachValue`. The
password rules are the exception: a password is hashed and may hold any character.

Invisible characters inside visible text pass. Where a name is shown to other
people, refuse the characters that reverse the direction of the text around them:
`validation.NotMatches[string]("[\u202A-\u202E\u2066-\u2069]")`.

## Text formats and temporal comparisons

Use the optional [phone validation adapter](phone.md) for selected-region phone
checks. It leaves the input unchanged; use `phone.Parse` for E.164
normalization. The adapter shares that parser with service code and keeps phone
numbering metadata out of the base validation package.

`StartsWith` and `EndsWith` preserve exact case and the input's named string type.
`Alpha` follows Unicode Alphabetic characters; `AlphaNumeric` also accepts
Unicode Number characters. `Digits` accepts ASCII digits and preserves leading
zeros. Empty text passes these character-only rules; compose `NonBlank` when
the field must contain text. Unicode-table rules carry server-only metadata.

`Timezone` accepts UTC, installed IANA names and fixed `+/-HH:MM` offsets smaller
than 24 hours. It rejects empty and machine-dependent `Local`. The shared
`temporal.ParseTimeZone` returns an ordinary `*time.Location` for use with
`DateTime.LocalIn` and `LocalDateTime.In`. `temporal.LoadTimeZone` and query
timezone descriptors accept explicit named zones only. Named zones use Go's
configured timezone database; there is no implicit process-local fallback.

For concrete temporal fields, `Before`, `BeforeOrEqual`, `After` and
`AfterOrEqual` take same-type bounds. `BeforeField` and `AfterOrEqualField`
compare generated fields directly.

The application declares both temporal fields on one DTO:

<!-- compiled-source: tests/fixtures/consumer/validationrules/window.go#window-input -->
```go
//foundry:dto
type AvailabilityWindow struct {
	Start temporal.DateTime `json:"start"`
	End   temporal.DateTime `json:"end"`
}
```

`BeforeField` compares two temporal fields:

<!-- compiled-source: tests/fixtures/consumer/validationrules/window.go#compare-window-fields -->
```go
fields := AvailabilityWindowValidationFields()
return validation.BeforeField(fields.Start, fields.End)
```

Both fields retain `temporal.DateTime`. Mixing a date, local wall time or instant
fails compilation. Failures identify the first field; metadata retains both wire
names. Date and local date-time zeros represent absence and reject. Midnight and
the zero UTC instant remain valid values. Optional and nullable fields use their
explicit wrappers and value-level bound rules.

Instants compare in UTC without monotonic readings; calendar/local values compare
in their own calendar order without choosing an application timezone. Native
`time.Time` retains nanosecond precision within the framework's year range.
Foundry's temporal values retain their microsecond precision. Clients must
preserve the precision of the declared value. Bound rules capture a declared
value and do not read the current clock.

Inputs: `services application.Services`.

Relative rules read the clock at every check:

<!-- compiled-source: tests/fixtures/consumer/validationrules/guide_recipes.go#relative-time-rules -->
```go
future := validation.AfterNow[temporal.DateTime](services.Time())
dueDate := validation.AfterOrEqualToday[temporal.Date](services.Time())
```

`AfterNow`, `BeforeNow` and `BeforeOrEqualNow` accept
`time.Time`, `temporal.DateTime` and `temporal.LocalDateTime`; local values
compare with the current wall time in the service's timezone. `AfterToday`,
`AfterOrEqualToday`, `BeforeToday` and `BeforeOrEqualToday` also accept
`temporal.Date` and compare calendar dates with today in that timezone; instants
are first converted into it. Pass the application's `temporal.Service` so a
frozen test clock and the configured `TimeZone` apply. A zero `temporal.Service`
makes the declaration invalid instead of silently reading the host clock in UTC.
A clock failure is an execution failure. These
rules are server-only and have their own message keys, such as
`validation.after_now`.

## Required, prohibited and empty content

For presence-sensitive input, use the existing `Optional` and `Nullable` field
types. The rule retains those types and distinguishes their states:

<!-- compiled-source: tests/fixtures/consumer/validationrules/presence.go#presence-input-rules -->
```go
//foundry:dto http=body
type PresenceInput struct {
	Label     value.Optional[string]                 `json:"label,omitzero"`
	Nickname  value.Optional[value.Nullable[string]] `json:"nickname,omitzero"`
	Count     value.Optional[int]                    `json:"count,omitzero"`
	Active    value.Optional[bool]                   `json:"active,omitzero"`
	Forbidden value.Optional[value.Nullable[string]] `json:"forbidden,omitzero"`
	Tags      value.Optional[[]string]               `json:"tags,omitzero"`
}

func PresenceRules() validation.Rule[PresenceInput] {
	fields := PresenceInputValidationFields()
	return validation.All(
		validation.Rules(fields.Label, validation.Required(validation.MaxLength[string](40))),
		validation.Rules(fields.Nickname, validation.RequiredNullable(validation.MinLength[string](2))),
		validation.Rules(fields.Count, validation.Required(validation.Min(0))),
		validation.Rules(fields.Active, validation.Required[bool]()),
		validation.Rules(fields.Forbidden, validation.ProhibitedNullable[string]()),
		validation.Rules(fields.Tags, validation.Required(validation.Each[[]string](validation.NonBlank[string]()))),
	)
}
```

`Required` accepts `Optional[T]`; `RequiredNullable` accepts
`Optional[Nullable[T]]`. Both reject omission and empty content; the nullable
variant also rejects explicit null. Supplied numeric zero and false pass. Empty
means [blank text](#text-that-can-be-stored) or a collection with length zero.
Ordinary structs remain supplied values; domain constraints such as a valid date or non-nil model
identity are separate. Native values are inspected without invoking custom codecs.

Optional additional T rules run only after the presence/nonempty check succeeds
and bail at their first rejection. To override just the required message, use
`validation.WithMessage(validation.Required[T](), message)` or the nullable equivalent as a leaf and compose
subsequent checks with `Bail`/`Optional`/`Nullable`.

`Prohibited` accepts omission, empty or whitespace-only text and an empty
collection. `ProhibitedNullable` also accepts
null. Both reject supplied zero or false. `Absent` remains stricter: every supplied
value rejects, including null and empty text. Validation does not unset, trim or
otherwise alter values.

`Empty[T]` and `NonEmpty[T]` check native content without claiming wire presence.
They support concrete text, collection, numeric, boolean and struct values.
Unwrap Optional/Nullable/Pointer states with their typed adapters; ambiguous
wrappers, pointers and dynamic interfaces are rejected as declarations rather
than silently treating their zero values as absent. Nested optional states can
compose `Present`, `Optional` and the required rule for the inner value.

`When` and `Unless` retain typed conditional presence. The consumer's
`RequiredWithRules` composes generated trigger fields: when either optional count
or active flag is supplied, the label becomes required. Zero and false activate
that condition. No string field lookup or conversion to text is used.

Metadata carries the same empty-content category used at runtime and flags custom
wire encodings as server-only. These are checks of the decoded native value;
dynamic documents/custom transport representations need their own content rules.
Plain `omitempty` fields still cannot prove wire presence from their Go zero
value. Use explicit wrappers; additional ordinary-field presence metadata is not
provided.

### Non-empty wire codecs

String types whose Go wire contract declares `NonEmpty: true` on
`contract.Type` (emitted as `"non_empty": true` in the manifest) are
enforced by the framework itself at every decoding boundary:

- **JSON body decoding** (`contract.JSON.Decode`), **query parameter decoding**
  (`http.QueryParam` / `OptionalQueryParam` / `RepeatedQueryParam`), **path
  parameter decoding** (`http.Param`), **multipart text parts** (`http.TextPart`),
  and **request headers** (`http.HeaderParam`) reject the empty wire value `""`
  themselves, with the framework's ordinary `value` decode issue (HTTP 400
  `bad_request`) at the field's path, **before the type's own codec is called**.
- Because the framework enforces `NonEmpty: true` before invoking the codec,
  the published client fact and Go's runtime decoding cannot diverge — even if
  an application's custom JSON or text codec would otherwise accept `""`.
- Generated form bindings read `non_empty` directly from the manifest and
  publish `required: true` whenever presence is required on every path to the
  field, independently of validation rules (while keeping transformed-value
  rules unpublished).

The framework sets `NonEmpty: true` on every framework-owned scalar string
codec exportable in generated client contracts that rejects empty text:

- Formatted scalars (normalized automatically from `contract.Format`):
  `model.ID[M]`, `auth/mfa.EnrollmentID[M]`, `decimal.Decimal`, `temporal.Date`,
  `temporal.Time`, `temporal.DateTime`, `time.Time`, `temporal.LocalDateTime`,
  `temporal.Interval` (`[]byte` / `base64` accepts `""` and remains `false`).
- Non-formatted exportable framework string codecs: `auth/password.Plaintext`
  (a non-optional `password.Plaintext` field is therefore required without
  adding a separate validation rule), `auth/mfa.TOTPCode`,
  `auth/mfa.RecoveryCode`, `auth/challenge.Token[M, P]` (including
  `passwordreset.Token` and `emailverification.Token`), `email.Address`,
  `storage.ObjectKey`, `decimal/money.Currency`, `database/orm.Cursor[M]`
  (`pagination.CursorQuery`), and the auth refresh/MFA challenge credential
  wrappers.

Internal/non-transport framework text codecs (`database/migrate.Checksum`,
`jobs/archive.Cursor`, `lease.Token[K]`, `tracing.TraceID`, `tracing.SpanID`)
are intentionally excluded because they cannot be request fields of a generated
client: they do not implement `JSONContract()` (rejected in `//foundry:dto`)
and `http.TextQuery`/`http.TextPath` emits no automatic `URLScalarInfo` for
them (rejected by `manifest.Build` unless explicitly wrapped in
`http.DescribeURL`).

An application type with its own string codec may declare `NonEmpty: true`
through the public `contract.DefineJSONValue` or `contract.DefineScalar`
boundary (and `http.TextPath` / `http.TextQuery` / `http.TextPart` propagate it
automatically from `JSONContract()` when the type also implements
`encoding.TextMarshaler` and `encoding.TextUnmarshaler`). Declaring
`NonEmpty: true` means the framework rejects `""` on every JSON, query,
path, multipart text and header boundary before calling the application's codec.

The application scalar and its text/JSON codec are:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/codec_required.go#sku-scalar-codec -->
```go
type AppSKU string

func (s AppSKU) MarshalText() ([]byte, error) {
	if !strings.HasPrefix(string(s), "SKU-") || len(s) < 5 {
		return nil, fault.Invalid
	}
	return []byte(s), nil
}

func (s *AppSKU) UnmarshalText(data []byte) error {
	text := string(data)
	if !strings.HasPrefix(text, "SKU-") || len(text) < 5 {
		return fault.Invalid
	}
	*s = AppSKU(text)
	return nil
}

func (s AppSKU) MarshalJSON() ([]byte, error) {
	text, err := s.MarshalText()
	if err != nil {
		return nil, err
	}
	return json.Marshal(string(text))
}

func (s *AppSKU) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return fault.Invalid
	}
	return s.UnmarshalText([]byte(text))
}
```

`JSONContract` declares the non-empty wire codec of `AppSKU`:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/codec_required.go#nonempty-sku-contract -->
```go
func (AppSKU) JSONContract() contract.JSON[AppSKU] {
	typ := reflect.TypeFor[AppSKU]()
	id := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSONValue[AppSKU](contract.Schema{
		Root:  id,
		Types: []contract.Type{{ID: id, Kind: contract.StringKind, NonEmpty: true}},
	})
}
```

Without `NonEmpty: true`, an application custom codec does
not reject `""` at the framework boundary or mark a field required unless an
unconditional validation rule does. Schema compilation rejects `NonEmpty: true`
on non-string types, on `base64`, and on string enums that include `""` as a
case.

<a id="recipe-field-labels"></a>
## Field display names

Contract export and its check mode refuse label keys missing from an enabled locale and its supported parents. See [contract label findings](developer-tooling-and-testing.md#contract-labels) for the fix.

Declare the shared label key and presentation kind on the DTO field. Generated
validation selectors and client descriptors inherit this metadata:

<!-- compiled-source: tests/fixtures/consumer/clientcontracts/dto.go#client-field-label -->
```go
//foundry:query
type Filters struct {
	Search value.Optional[string] `query:"q" client:"kind=text,label=fields.search"`
	Tags   []string               `query:"tag"`
}
```

An HTTP rejection keeps its JSON Pointer and adds the selected label beside its
code and message. For a direct static label, call `validation.WithLabel(field, label)`.
For translated field overrides, use [typed validation messages](validation-messages.md#recipe-translate-rule). Labels are
static declaration text, never submitted input. They do not replace wire names
or interpolate values into messages. The same label is included in validation
metadata, including both field labels for a comparison. `WithLabelKey` and `Errors.LocalizeLabels` integrate with the delivered
[localization catalog](localization.md). `Errors.Localize` also renders shared rule messages; locale-enabled HTTP assembly does this automatically.

`WithLabel` returns an independent field and preserves its request/value types.
Scalar collection items inherit the collection field label. Nested fields use
their own labels; an unlabeled nested field does not inherit its parent's name.
Invalid or oversized labels fail declaration validation, and labels count toward
the existing aggregate metadata limit. Wire decoding errors omit the label.

<a id="recipe-reject-body-field"></a>
## A refusal after validation

Some refusals are known only when the domain does its work, such as an email
address that a unique constraint finds taken. `http.RejectBody` answers such a
refusal as a rule would: 422 with one issue at the path of the field, with the
label of the field and a message, so a form shows it beside the input.
`ErrEmailTaken` is the refusal of the application's service:

<!-- compiled-source: tests/fixtures/consumer/httpvalidation/rejection.go#reject-body-field -->
```go
func handleUpdate(service httpendpoints.Service) func(context.Context, httpendpoints.UpdateRequest) (dto.UserResponse, error) {
	return func(ctx context.Context, input httpendpoints.UpdateRequest) (dto.UserResponse, error) {
		user, err := service.Update(ctx, input)
		if errors.Is(err, ErrEmailTaken) {
			return user, foundryhttp.RejectBody(ctx, dto.UpdateUserValidationFields().Email,
				validation.Spec{ID: "users.email_taken", Message: "This email address is already used."}, validation.Reject(""))
		}
		return user, err
	}
}
```

The spec gives the stable code and the declared message, which is the same text in
every language, like the text of `validation.Reject(text)`. In an application with
several languages, pass `validation.RejectWith(generatedMessage, args)`: it is written
in the language of the request. The zero `Rejection` accepts input, so passing it is an
internal error. `RejectBody` takes a generated field of the body and names one field. For a
value in a list or a nested object, or for several values at once, return the error of
a `Hook` below a field named `body`:

<!-- compiled-source: tests/fixtures/consumer/httpvalidation/rejection.go#reject-body-items -->
```go
func RejectLines(ctx context.Context, order Order, taken []int) error {
	body := validation.DefineField("body", func(order Order) Order { return order })
	refused := validation.Hook(validation.Spec{ID: "orders.sku_taken", Message: "This item is already ordered."},
		func(_ context.Context, _ Order, report *validation.Report) error {
			for _, line := range taken {
				report.Add("lines", strconv.Itoa(line), "sku")
			}
			return nil
		})
	return validation.Check(validation.Rules(body, refused), ctx, order, validation.DefaultLimits())
}
```

The same `Hook` given to `ValidateBody` runs before the handler, so it can refuse only
what a lookup finds at that moment.

The field named `body` matters: `validation.Check` in a handler is for a value, not for
a request, and its paths start at the value you give it. `Check(rule, ctx, input.Body,
limits)` reports `/email`, where the endpoint's own rules report `/body/email`, and a
form does not find it.

<a id="recipe-decimal-precision"></a>
## Numbers and decimals

`CheckAmount` validates an exact decimal against a rule, and `WholeUnits` converts one to `int64` and fails when the value is not a whole number in range:

<!-- compiled-source: tests/fixtures/consumer/httpdto/validation_recipes.go#decimal-precision -->
```go
func CheckAmount(ctx context.Context, amount decimal.Decimal) error {
	return validation.Check(validation.DecimalMaxPlaces(2), ctx, amount, validation.DefaultLimits())
}

func WholeUnits(amount decimal.Decimal) (int64, error) {
	return amount.Int64()
}
```

`DecimalMin`, `DecimalMax` and `DecimalBetween` bound exact decimals.
`DecimalGreaterThan`, `DecimalGreaterOrEqual`, `DecimalLessThan` and
`DecimalLessOrEqual` compare two decimal fields through `Compare`.
`DecimalMaxPlaces(n)` limits significant fractional digits; decimals are
canonical, so `1.50` has one place. `DecimalMultipleOf(step)` requires an exact
integer quotient for a positive step such as `0.25`. Both publish the resulting
maximum decimal places as `limits.maxPlaces` in generated client descriptors
(keeping the stricter bound when both apply). None of these convert through
floating point.

When replacing a custom precision rule, retire its declaration and registration.
The native rule ID is `foundry.decimal_places`, with plural message
`validation.decimal_places` and numeric `places`. Translate it in every enabled
locale, regenerate catalogs and client metadata, and retain caller/message coverage.
`Decimal.Int64` rejects fractions and overflow instead of rounding.

For extension/content correlation and a single image inspection shared by format
and dimensions, see [upload kind validation](http-uploads.md#match-extension-and-content-together).

## Image dimensions

Import `validation/imaging` as `imagingvalidation`:

<!-- compiled-source: tests/fixtures/consumer/validationrules/upload_recipes.go#avatar-upload-rules -->
```go
avatar := validation.Bail(
	validation.FileMaxSize[foundryhttp.UploadedFile](5<<20),
	validation.FileContentTypes[foundryhttp.UploadedFile]("image/png", "image/jpeg"),
	imagingvalidation.Dimensions[foundryhttp.UploadedFile](imaging.DefaultLimits(),
		validation.DimensionConstraints{MinWidth: 128, MaxWidth: 4096, RatioWidth: 1, RatioHeight: 1}),
)
```

The rule reads at most `Limits.InputBytes` of the captured file and uses
`imaging.Inspect`; pixels are not decoded. Orientations that rotate by 90 degrees
swap width and height. An AVIF is measured before its clean-aperture crop.
Absent, oversized, unsupported or malformed files reject; open/read failures are
execution failures. `validation.Dimensions` accepts any `ImageMeasurer` for
other file sources.

Inputs: `engine *imaging.Engine`.

To include the configured native codecs, borrow the application's image engine:

<!-- compiled-source: tests/fixtures/consumer/validationrules/upload_recipes.go#engine-upload-dimensions -->
```go
dimensions := imagingvalidation.DimensionsWithEngine[foundryhttp.UploadedFile](engine,
	validation.DimensionConstraints{MaxWidth: 4096, MaxHeight: 4096})
```

This uses the engine's inspection, limits and lifecycle, including HEIF, JPEG XL
and other available native formats. The rule does not close the engine.
`NewEngineMeasurer` exposes the same adapter for `validation.Dimensions`.

<a id="recipe-database-rules"></a>
## Advisory database rules

Import `validation/database` as `databasevalidation`. The adapter composes the
ORM declarations and typed column handles:

<!-- compiled-source: tests/fixtures/goway/guideadapters/validation_recipes.go#database-rules -->
```go
func availableEmail(db database.Executor) validation.Rule[string] {
	return databasevalidation.Unique(db, models.Users.Query(), models.Users.Email)
}

func activeUsers(db database.Executor) validation.Rule[[]model.ID[models.User]] {
	return databasevalidation.ExistsAll(db,
		models.Users.Query().Where(orm.Eq(models.Users.Status, models.StatusActive)),
		models.Users.Key())
}
```

Custom uniqueness rules can borrow the same typed lookup. Supply the actor or
tenant constraint in `scopedUsers`; the adapter does not invent that scope.
Run cheap checks before this I/O and keep the database constraint authoritative.

<!-- compiled-source: tests/fixtures/consumer/httpdto/validation_recipes.go#typed-validation-lookup -->
```go
func EmailLookup(executor database.Executor, scopedUsers orm.Query[models.User]) databasevalidation.ModelLookup[models.User, string] {
	return databasevalidation.Lookup(executor, scopedUsers, models.Users.Email)
}
```

Each result is an ordinary `validation.Rule` with the field's concrete value
type. Bind it to generated DTO fields, or call `Check` directly; to answer a
refusal of the write itself beside its field, use
[`http.RejectBody`](#recipe-reject-body-field). Wrong model
owners, values and IDs fail compilation. Nullable database fields use their
non-null value type; compose `Optional`/`Nullable` around the rule for patch input.
Natural keys and exact decimals retain their existing model codecs.

Lookups issue parameterized `SELECT EXISTS` through the shared query compiler.
They do not hydrate models, run model observers, or open implicit transactions.
Inject the pool or an existing transaction with the required lifetime. Query
filters and soft-delete visibility remain explicit; use `WithTrashed` when a
unique constraint includes deleted records. Pagination, ordering and eager
loading fail declaration validation instead of silently narrowing a lookup.

These checks are advisory observations. Database unique/foreign-key constraints
and authorization still govern the write, including concurrent changes after
validation. For a non-empty batch, `ExistsAll` and `UniqueAll` observe the whole
batch once and bisect a failed batch. Both report an index only when that index
fails its own observation. The worst case is `2n-1` observations for `n` values,
before the work and issue limits apply. An extra half-batch check can reach a
tight `Limits.Checks` budget one observation earlier. Values are compared as
supplied. Any domain normalization should agree with persistence behavior.
Query failures and cancellation are execution
failures, never proof that a value is available. Metadata exports stable rule
IDs and safe messages, marks these checks server-only, and excludes SQL,
credentials and scoped values.

The adapter uses `orm.Lookup` for typed stored-field lookup and the base
`validation.Lookup[T]` interface for validation composition. This keeps ordinary
validation independent of SQL and permits other explicitly injected, typed
lookup implementations without a separate error or message system.
`databasevalidation.Lookup(db, source, field)` returns that typed lookup for use
with any base rule, including `validation.ExistsEach`.

## Check-time parameters

A rule tree is declared once, yet some scopes depend on the request: the row
being updated, or the tenant of the authenticated actor. Declare a typed
`validation.Slot` and provide its value per check instead of rebuilding rules:

<!-- compiled-source: tests/fixtures/goway/guideadapters/validation_recipes.go#validation-email-change -->
```go
type EmailChange struct {
	ID    model.ID[models.User]
	Email string
}

func updateRules(db database.Executor) validation.Rule[EmailChange] {
	current := validation.NewSlot[model.ID[models.User]]()
	email := databasevalidation.UniqueIgnoring(db, models.Users.Query(), models.Users.Email, models.Users.Key(), current)
	field := validation.DefineField("email", func(in EmailChange) string { return in.Email })
	return validation.Provide(current,
		func(_ context.Context, in EmailChange) (model.ID[models.User], error) { return in.ID, nil },
		validation.Rules(field, email))
}
```

`Provide` derives the value from the check context and the input at its level,
here the trusted `EmailChange.ID`, and makes it available to the rules below it. A derive
error is an execution failure. `slot.Value(ctx)` returns an error, never a zero
value, outside its `Provide`. `UniqueIgnoring` and `validation.Requires` record
that a rule reads a slot; `ValidateRule`, and therefore endpoint registration,
rejects the tree until an enclosing `Provide` supplies it. Derive exclusions
from trusted route or actor data, never from an untrusted body field alone.

`databasevalidation.Scoped(db, scope, field)` derives the whole model scope at
every check, for example from typed request metadata:

<!-- compiled-source: tests/fixtures/goway/modelguide/auth_recipes.go#validation-enabled-accounts -->
```go
func enabledAccounts(db database.Executor, enabled func(context.Context) (bool, error), accounts AccountTable) validation.Rule[int64] {
	lookup := databasevalidation.Scoped(db, func(ctx context.Context) (orm.Query[Account], error) {
		value, err := enabled(ctx)
		return accounts.Query().Where(orm.Eq(accounts.Enabled, value)), err
	}, accounts.Key())
	return validation.Exists(lookup)
}
```

The returned scope must satisfy the ordinary lookup restrictions; an invalid
scope or scope error fails execution and is never treated as a missing or
available value. A scoped lookup also serves the base `validation.ExistsAll`,
`validation.UniqueAll`, `validation.ExistsEach` and `validation.UniqueEach`.

## Transport and integrations

[JSON/query presence](http-presence.md), typed collection rules and
[multipart upload validation](http-uploads.md) are delivered. Their runtime
metadata is shared with endpoint inspection. Bounded image inspection is available through [imaging](imaging.md), and
[localization](localization.md) provides catalogs and label translation. Generated
clients execute supported rules and explicitly report skipped server checks.
Request-locale rule messages are described in
[validation messages](validation-messages.md).

The ORM examples are checked against the [compiled guide examples](../../tests/fixtures/goway/guideadapters) and the linked consumer sources.
