# Expanded rules and concurrent validation

Foundry keeps the request and field types through ordinary Go functions. This
expansion compares common needs with the [Laravel rule catalog](https://laravel.com/docs/12.x/validation#available-validation-rules),
while reusing existing Foundry presence wrappers, model queries, error handling,
metadata and generated fields. The [validation guide](validation.md) owns the
base execution contract.

## Rule coverage

| Need | Foundry API |
| --- | --- |
| Consent | `Accepted[bool]`, `Declined[bool]`; named booleans work too |
| Text case and characters | `ASCII`, `Alpha`, `AlphaNumeric`, `AlphaDash`, `Lowercase`, `Uppercase` |
| Length and numeric codes | `MinLength`, `MaxLength`, `Length`, `LengthBetween`, `MaxBytes`, `Digits`, `MinDigits`, `MaxDigits`, `DigitsBetween` |
| Text membership | `Contains`, `DoesntContain`, `StartsWith`, `EndsWith`, `DoesntStartWith`, `DoesntEndWith`, `Matches`, `NotMatches` |
| Formats | Existing email, URL, IP, UUID, JSON and temporal rules; `HexColor`, `MACAddress`, `ULID`, `Timezone`, Go-layout `DateFormat` |
| Allowed values | `OneOf`, `NotOneOf`, `Enum` |
| Numbers | `Min`, `Max`, `Between`, integer `MultipleOf`, `Positive`, exact `DecimalMin`, `DecimalMax`, `DecimalBetween`, `DecimalPositive`, `DecimalMaxPlaces`, `DecimalMultipleOf` |
| Related values | `Compare` with `GreaterThan`, `GreaterOrEqual`, `LessThan`, `LessOrEqual` or their `Decimal…` equivalents; `Confirmed` with two typed fields; existing `Same`, `Different` and temporal field comparisons |
| Current time | `AfterNow`, `BeforeNow`, `BeforeOrEqualNow`, `AfterToday`, `AfterOrEqualToday`, `BeforeToday` and `BeforeOrEqualToday`, reading an injected `temporal.Service` at check time |
| Collections | `Items`, `ItemsBetween`, `MinItems`, `MaxItems`, `ContainsItems`, `ExcludesItems`, `Distinct`, `DistinctIgnoringCase`, `DistinctBy`, `validation.Each` |
| Maps | `EachKey`, `EachValue` in ascending key order with entry paths; `Locales` for locale-keyed maps |
| Password strength | `Password[string]` or `PasswordValue[password.Plaintext]`, using `PasswordOptions` |
| Presence and conditions | `Required`, `RequiredNullable`, `Present`, `Absent`, `Prohibited`, `ProhibitedNullable`, `Optional`, `Nullable`, `NotNull`, `Pointer`, `NotNil`, `Empty`, `NonEmpty`, `NonBlank`; compose `When`/`Unless` instead of string field names |
| Model observations | `databasevalidation.Exists`, `Unique`, batched `ExistsAll`/`UniqueAll`, per-element `ExistsEach`/`UniqueEach`, `UniqueIgnoring` and check-time `Scoped` lookups |
| Remote/application checks | Context-aware `Custom[T]`, `Dynamic[T]` messages, `Hook[T]` reports, `Lookup[T]`, `BatchLookup[T]`, `AnyLookup[T]`, slots and bounded `Parallel` |
| Files | Existing `FilePresent`, size, content type and extension rules, `FileKinds`; `imagingvalidation.Dimensions` and `imagingvalidation.Kinds` inspect images through [imaging](imaging.md) |

Go DTO types already enforce boolean/integer/string/list shape. `Optional` retains
wire presence; zero and false are values. `When(condition, validation.Rules(field, Required...))`
expresses required-if; `Unless` expresses required-unless. Conditions themselves
use typed fields and rules. Validation never removes fields or normalizes input;
use the existing request preparation hook for explicit normalization.

Text lengths count Unicode code points. Digits are ASCII text so leading zeros
survive. Case checks accept uncased characters and do not modify input. Empty
text passes character-class rules; add presence or length constraints. Integer
multiples use exact remainder, including values beyond JavaScript's safe integer
range. Floating-point divisors deliberately do not compile. Password defaults
are 12–128 code points with optional letter, mixed-case, number and symbol checks;
byte bounds still apply. No password or input is copied into metadata or messages.
Password strength does not verify an existing credential or contact a breach API.

## Concurrent I/O

Framework imports from `github.com/weiloon1234/Foundry-Go`: `database`, `http` as `foundryhttp`, `model`, `database/orm`, `validation`, `validation/database` as `databasevalidation`.
In the examples, `models` is the application's model package, `dto` its DTO package, and `UpdateEndpoint` the endpoint of its update route declared in [typed validation](validation.md#recipe-compose-rules).

Parallel branches wrap an endpoint's body rules:

<!-- compiled-source: tests/fixtures/consumer/httpvalidation/async.go#validation-expanded-async-router -->
```go
func asyncValidatedUpdate(endpoint UpdateEndpoint, lookup validation.Lookup[string]) UpdateEndpoint {
	fields := dto.UpdateUserValidationFields()
	return foundryhttp.ValidateBody(endpoint, validation.Parallel(
		validation.Rules(validation.WithLabel(fields.Email, "Email address"), validation.Optional(validation.Bail(validation.Email[string](), validation.Unique(lookup)))),
		validation.Rules(fields.Nickname, validation.Optional(validation.Nullable(validation.Lowercase[string]()))),
	))
}
```

Pass `databasevalidation.Lookup(db, models.Users.Query(), models.Users.Email)`
as the typed lookup to this function. Go request handlers already
run independently; no async/await keyword or future is needed. Rules receiving a
context can call database or HTTP clients directly. `Parallel` runs independent
branches concurrently, defaulting to four per `Check`; `ParallelLimit` accepts
1–64. The independent [consumer](../../tests/fixtures/consumer/validationrules/expanded.go)
and [HTTP example](../../tests/fixtures/consumer/httpvalidation/async.go) are executable.

`All`, `Bail` and each field's rule chain preserve their existing sequential
semantics. Put cheap syntax checks before I/O in `Bail`. Use a concurrency-safe
pool/client for parallel branches. A shared transaction or other serial resource
belongs in a sequential group. Callbacks and selectors must not mutate input or
unsafely share state; immutable rules can serve concurrent requests.

All branches share one check budget. Bounded waves merge diagnostics in declaration
order regardless of completion order; the public issue cap still applies. Each
wave can retain at most concurrency times the remaining issue cap, also bounded
by the shared check budget. Nested parallel groups execute sequentially within
their admitted branch, keeping concurrency bounded across the tree. Conditions
share the same budget. An infrastructure failure from any admitted branch takes
precedence over ordinary rejection, even after enough field issues were collected.

Cancellation stops further waves and flows into callbacks. Already admitted
callbacks retain their capacity until actual exit, including after panic/Goexit;
an uncooperative callback can delay return. Give outbound clients suitable
timeouts and honor the provided context. Validation does not abandon goroutines.

## Named database connections

Resolve each pool during construction with
`services.Databases.Connection(name)`, where `name` is a
`database.ConnectionName`, and handle the selection error. Pass that pool as the
first argument to `databasevalidation.Exists`, `Unique` or `ExistsAll`. Each rule
retains its selected executor; `Parallel` can check different connections in the
same validation tree without changing either connection's default.

`Custom[T]` callbacks and `Lookup[T]` implementations can retain several concrete
pools or typed repositories. Pass the rule's context to every query. A failed
selected connection remains an execution error, never a fallback to the default
connection or evidence that a value is available. Checks using one transaction
should stay sequential. Checks across connections do not create a distributed
transaction or a shared database snapshot.

The [independent PostgreSQL consumer](../../tests/fixtures/consumer/model_validation_named_postgres_test.go)
exercises built-in, batched and custom rules against distinct named pools with
different isolated schemas with [passing-test cleanup](contributing.md#postgresql-acceptance).
It checks concurrent query ownership, cancellation,
pool reuse and isolation after a selected connection closes.

## Batched model lists

See the [compiled example at its owner](validation.md#advisory-database-rules).

`orm.ValueLookup.AllExist` owns execution. It combines up to 64 parameterized
existence predicates per statement using the shared AST/compiler. This retains
SQL equality for every input, including codec representations and database
collation; it never compares a count of Go keys with SQL distinct counts. A list
of 130 valid values takes three statements, not 130. Execution stops at the
first batch with a missing value. Empty lists succeed without I/O; combine with
`MinItems` when selection is required. Duplicate inputs are allowed; use
`Distinct` separately. The validation adapter charges every item against its work
limit before I/O.

Each missing value is reported at its own index path, such as `/user_ids/3`,
with the collection's label. Valid lists cost only the batched observation
above. When it rejects, the rule checks each half and recurses into the halves
that fail. It reports a missing value only when that value's own observation
fails. A list of n values takes at most 2n−1 observations, subject to the issue cap
and work budget. The issue does not distinguish a nonexistent value from one
outside the caller's scope.

For lists of objects, select one field per element:

<!-- compiled-source: tests/fixtures/goway/guideadapters/validation_recipes.go#validation-expanded-assignment -->
```go
type Assignment struct{ Assignee model.ID[models.User] }

func assignees(db database.Executor) validation.Rule[[]Assignment] {
	field := validation.DefineField("assignee_id", func(a Assignment) model.ID[models.User] { return a.Assignee })
	return databasevalidation.ExistsEach(db,
		models.Users.Query().Where(orm.Eq(models.Users.Status, models.StatusActive)),
		models.Users.Key(), field)
}
```

`UniqueAll` and `UniqueEach` require that no value is stored, using batched
`IN` observations (`orm.ValueLookup.AnyExist`) and the same per-element paths.
They do not detect duplicates inside the request; add `Distinct`/`DistinctBy`.
Base `validation.ExistsEach`/`UniqueEach` accept any `BatchLookup`/`AnyLookup`,
including `databasevalidation.Lookup` and `Scoped`.

Filters, named executor/transaction ownership and soft-delete scopes are retained.
Updates exclude the trusted current model ID with `UniqueIgnoring` and a
[check-time slot](validation.md#check-time-parameters), or with a typed
`Where(orm.Ne(key, id))` predicate on the source when the ID is fixed at
declaration. Never derive that exclusion from an untrusted field alone.
Validation observations do not reserve values or replace
write authorization, unique constraints or foreign keys. Separate batches can
observe changes unless the supplied transaction provides the desired snapshot.

## Metadata and deliberate boundaries

Rules without browser support carry server-only metadata. Range and length
compositions reuse client rules. Parallel metadata remains logical `All`; scheduling is not a wire contract.
Generated clients validate supported children and report `complete: false` with
skipped rule IDs for server-only checks. The server always applies the full tree.

Automatic DNS/reachability checks, password-breach services, file-content decoding,
and current-password authentication are not implicit effects of format rules.
Use the relevant injected service/custom rule for those application requirements.
Rules do not implement Laravel's dynamic string coercions or field exclusion.
[Request-aware validation messages](validation-messages.md) describes
translation and built-in message overrides.


The ORM examples are checked against the [compiled guide examples](../../tests/fixtures/goway/guideadapters) and the linked consumer sources.
