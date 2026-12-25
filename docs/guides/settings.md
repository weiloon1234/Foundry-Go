# Settings

<a id="agent-entry"></a>
## Agent entry

- [Declare and register settings](#recipe-declare-settings)
- [Seed, read and write settings](#recipe-write-settings)
- [Change a part of a setting](#recipe-change-settings)
- [Upgrade stored versions](#recipe-upgrade-settings)

<a id="recipe-declare-settings"></a>
## Declare and register settings

These settings are application data, with explicit typed declarations
and migrations. They are separate from deployment configuration and secrets.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `contract`, `database`, `extensions`, `settings`.
`Signup` is declared under [change a part of a setting](#recipe-change-settings) and
`MailPortRegistration` under [versions and upgrades](#recipe-upgrade-settings).

<!-- compiled-source: tests/fixtures/consumer/configured/runtime_settings.go#declare-runtime-setting -->
```go
var SiteName = settings.Define("site.name", 1, contract.StringJSON[string](),
	settings.Presentation{Label: "Site name", Group: "site", Public: true})

func SettingsApplication(ctx context.Context, deployment application.Settings) (*application.App, error) {
	deployment.Features.Extensions.Enabled = true
	return application.New(deployment).Features(func(application.Services) (application.FeatureDeclarations, error) {
		return application.FeatureDeclarations{Settings: []settings.Registration{SiteName.Registration(), Signup.Registration(), MailPortRegistration()}}, nil
	}).Build(ctx)
}
```

Use the same declared key in registration and calls. Its name, version and JSON
codec cannot be replaced by a lookalike declaration. Structured settings use a
generated DTO's JSON contract; primitive helpers live in `contract`.
`contract.DynamicJSON()` is the explicit unrestricted JSON option. Values are
snapshotted canonically and decoded afresh, preserving integer precision and
avoiding shared mutable maps/slices. A value is limited to 256 KiB.

Configured assembly registers the keys in `FeatureDeclarations.Settings` and
borrows the configured extension store. It requires
`Features.Extensions.Enabled`; the build fails when settings are declared without
it. Its migration set already includes
`settings.Migrations()`; do not register it twice. Resolve the manager with
`services.Settings()`. For advanced standalone assembly, apply
`settings.Migrations()` through the ordinary migration runner in the
[extension store](model-extensions.md#shared-owners)'s schema. The manager borrows
that store and its bounded operation/shutdown lifetime. It creates no background
goroutines or database resources of its own.

<a id="recipe-write-settings"></a>
## Seed, read and write settings

`Create` fails if the key exists. `Ensure` creates it if absent and preserves an
existing value and version. `Set` updates an existing value, returning
`database.NotFound` for a missing key. `Upsert` atomically creates or updates the
value and version, preserving existing presentation. `EnsureIn`, `SetIn` and
`UpsertIn` join the caller's transaction through a savepoint; parent rollback
includes settings. Transactional seeders use `EnsureIn` with their supplied `tx`
to initialize defaults without replacing existing admin values:

<!-- compiled-source: tests/fixtures/consumer/configured/runtime_settings.go#seed-runtime-setting -->
```go
func SeedSiteName(ctx context.Context, tx *database.Tx, manager *settings.Manager) error {
	return SiteName.EnsureIn(ctx, tx, manager, "My site")
}

func ReadSiteName(ctx context.Context, manager *settings.Manager) (string, error) {
	return SiteName.GetOr(ctx, manager, "Unnamed site")
}

func SaveSiteName(ctx context.Context, manager *settings.Manager, name string) error {
	return SiteName.Upsert(ctx, manager, name)
}

func SaveSiteNameIn(ctx context.Context, tx *database.Tx, manager *settings.Manager, name string) error {
	return SiteName.UpsertIn(ctx, tx, manager, name)
}
```

The joined methods reject a nil transaction or one from another database pool.
No operation automatically retries an uncertain commit.

`Get` returns an omitted optional only for a missing row. `GetOr` uses its default
only in that case and validates/snapshots that default with the same codec.
Corrupt stored data, incompatible versions and invalid presentation return errors.

<a id="recipe-change-settings"></a>
## Change a part of a setting

`Get` followed by `Set` loses a change: two requests read the same value, and the second
write replaces the first one. Make three calls in one transaction instead. `EnsureIn`
creates a missing row and locks the row until the transaction ends, also when it changes
nothing, so a second caller waits there. `GetOr` then reads the current value, and
`SetIn` writes the changed one. The same order serves a value whose previous state goes
into an audit record:

<!-- compiled-source: tests/fixtures/consumer/configured/runtime_settings.go#change-runtime-setting -->
```go
//foundry:dto
type SignupRules struct {
	Open       bool `json:"open"`
	InviteOnly bool `json:"invite_only"`
}

var Signup = settings.Define("site.signup", 1, SignupRulesJSON(),
	settings.Presentation{Kind: settings.JSON, Label: "Sign-up", Group: "site"})

// SwitchSignup changes one part of the stored rules and keeps the others. It reports whether
// this call changed it, so that the caller records only real changes.
func SwitchSignup(ctx context.Context, tx *database.Tx, manager *settings.Manager, open bool) (bool, error) {
	defaults := SignupRules{InviteOnly: true}
	if err := Signup.EnsureIn(ctx, tx, manager, defaults); err != nil {
		return false, err
	}
	rules, err := Signup.GetOr(ctx, manager, defaults)
	if err != nil || rules.Open == open {
		return false, err
	}
	rules.Open = open
	return true, Signup.SetIn(ctx, tx, manager, rules)
}
```

`GetOr` reads outside the transaction, on a second connection of the pool:

- Call it after `EnsureIn`. A value that was read earlier can be out of date.
- Give it the default of `EnsureIn`, because it does not see a row that this transaction
  has just created. After `SetIn` it still returns the old value until the commit.
- Keep the recipe for rare changes, such as those of an administrator. When as many callers
  as the pool has connections change the setting at once, none is left for `GetOr`. It fails
  after the pool's acquire timeout and its transaction rolls back, and until then every
  other request waits for a connection too.

Change several settings always in the same order, because two transactions that lock them
in opposite orders deadlock.

## Cached reads

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Inputs: `store *extensions.Store`.

Hot settings can opt into a per-process read cache owned by the manager:

<!-- compiled-source: tests/fixtures/consumer/configured/settings_cache_recipes.go#cache-site-name -->
```go
return settings.New(store,
	SiteName.RegistrationWith(settings.Options[string]{Cache: 30 * time.Second}))
```

`Get`, `GetOr`, `Find`, `settings.Load` and `settings.LoadGroup` then serve a
validated snapshot without a database query until the entry is older than `Cache`
(at most `MaxCacheTTL`, one hour), and decode a fresh value on every call. Every
write through the same manager (`Create`, `Ensure`, `Set`, `Upsert`, `Configure`,
`ResetPresentation`, `Remove`, `Reconcile`) invalidates the entry before and after
the write; joined writes (`EnsureIn`, `SetIn`, `UpsertIn`) invalidate again after
the caller's transaction commits, so a concurrent read cannot keep the old value.
Other processes, and changes made outside the manager, become visible after at
most `Cache`: that is the staleness bound for multi-process deployments.
`manager.Invalidate(keys...)` drops entries explicitly, for example after a SQL
migration. Keys without `Cache` read the database each time. The cache is bounded
by the registered keys and holds no process-global state. The cache measures TTL
from the start of the read using the extension store's clock.

<a id="recipe-upgrade-settings"></a>
## Versions and upgrades

Increment a key's version when its stored JSON changes shape, and declare how
older values convert:

<!-- compiled-source: tests/fixtures/consumer/configured/runtime_settings.go#upgrade-runtime-setting -->
```go
var MailPort = settings.Define("mail.port", 2, contract.IntegerJSON[int64](),
	settings.Presentation{Kind: settings.Number, Group: "mail"})

func MailPortRegistration() settings.Registration {
	return MailPort.RegistrationWith(settings.Options[int64]{Upgrades: []settings.Upgrade[int64]{
		settings.UpgradeFrom(1, contract.StringJSON[string](), func(_ context.Context, old string) (int64, error) {
			return strconv.ParseInt(old, 10, 64)
		}),
	}})
}

func ReconcileSettings(ctx context.Context, manager *settings.Manager) (settings.Reconciliation, error) {
	return settings.Reconcile(ctx, manager)
}
```

The previous codec decodes the stored value; the result is re-encoded and
validated by the current codec. Reads convert an older row in memory, so a
deployment keeps working before the conversion is persisted. A stored version
with no declared upgrade, or newer than the declaration (a rolled-back
deployment), makes reads fail with `fault.Conflict`.

`settings.Reconcile(ctx, manager)` makes that an explicit startup step instead of
a failure on every later read. Run it after migrations when starting serve and
worker processes, and treat an error as a boot failure. In one transaction it
persists declared upgrades and refreshes declaration-owned presentations. If any
row is incompatible it writes nothing, returns `fault.Conflict`, and lists the
setting names in `Reconciliation.Incompatible`. With an error, `Upgraded` and
`Presented` are populated only when the error confirms the commit. It reads presentation columns
first and loads one value at a time for upgrades. Upgrade functions are
application code: keep them deterministic and free of I/O; panics are contained.

## Presentation

Presentation supports text, textarea, number, boolean, select, multiselect, email,
URL, color, date, datetime, file, image, JSON, password and code widgets. The
widget does not replace the value codec's validation. `Parameters` is an
explicitly dynamic JSON object of at most 16 KiB. The password widget masks
presentation only; this table does not encrypt values.

A presentation written from a declaration follows changes to that declaration.
`Ensure` refreshes the presentation and preserves the value. `Reconcile` can
also upgrade the value. `Configure` sets a persisted override that takes
precedence over the declaration.
`Record.Configured()` reports the override, and `ResetPresentation` restores the
declared presentation. Rows created before
the `000002_add_presentation_ownership` migration are treated as configured and
keep their stored presentation until `ResetPresentation` is called.

## Listing and batches

`Find` returns a record with presentation and timestamps. Records have no implicit
JSON serialization; decode through the typed key or deliberately use
`DynamicValue`. Listing selects only this manager's registered keys (at most
1000), ordered by group, sort order and name. `Filter` supports a stored group, a
literal name prefix and explicit `PublicOnly`; private settings are excluded when
`PublicOnly` is true. Callers still own endpoint authorization.

`ListPage(ctx, manager, filter, cursor, limit)` returns one bounded page
(`DefaultPageSize` 100, at most 1000) after a `Cursor` of group, sort order and
name; continue with `Page.Next`, which is zero after the last page, or build a
cursor from a record with `settings.After`. A page retains at most 4 MiB of JSON,
including values after upgrades. If a later row exceeds the remaining budget or
its conversion fails, the page returns the admitted rows. The cursor resumes at
the rejected row. A conversion failure on the first row returns an error.
`List` reads consecutive pages in separate snapshots. It fails with
`fault.Conflict` when the result exceeds `MaxLoadBytes` (64 MiB); use `ListPage`
for larger administrative listings.
`Groups` reads presentation columns only and never loads values.

`settings.Load(ctx, manager, SiteName, MailPort)` reads several registered keys
with at most one query, serving cached keys from the cache.
`settings.LoadGroup(ctx, manager, "mail")` loads every key whose *declared* group
is `mail`, including keys without a stored row. Decode with
`MailPort.From(ctx, batch)` or `FromOr(ctx, batch, fallback)`; neither performs
I/O, and reading a key that was not selected is an error. `Load` and `LoadGroup`
apply `MaxLoadBytes` to the combined JSON bytes of cached and newly loaded records.
The same limit applies when every selected record is cached, and exceeding it
fails with `fault.Conflict`. `Remove` returns
whether a row was deleted (with an error, true only when the error confirms the
commit) and is safe to repeat.
