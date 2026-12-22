# Countries

`countries.Country` is a directive-declared ORM model with the typed
natural primary key `countries.Code`. Reference data is installed only through an
explicit seeder invocation.

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `countries`, `database`, `extensions`, `database/seed`.

Inputs: `ctx context.Context`, `store *extensions.Store`, `database *database.DB`.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_countries.go#countries-1 -->
```go
// Register countries.Migrations() in the ordinary migration registry first.
seeders, err := seed.New(countries.Seeder(store))
if err != nil {
	return err
}
result, err := seeders.Run(ctx, database, countries.SeederID)
if err != nil {
	return err
}

code, err := countries.ParseCode("my")
if err != nil {
	return err
}
malaysia, err := countries.Find(ctx, store, code)
if err != nil {
	return err
}
```

The seeder uses the [extension store](model-extensions.md#shared-owners)'s schema
and the existing database seeder transaction. `countries.Seed` opens its own
transaction; `SeedIn` joins a business transaction through a savepoint and returns
a provisional result until the caller commits. Each invocation applies one
bounded atomic upsert batch. No table reset, boot hook or network download occurs.

The bundled version is `foundry-countries-v1`, with 250 entries and the pinned
IANA tzdb 2026a country/zone mapping. See the [data provenance](../../countries/data/README.md)
for input hashes and reference details. This is a versioned snapshot, not a live
geographic or currency feed. Named zones resolve through Go's configured timezone
database; unavailable zone names fail seeding before writes.

New countries start disabled, with no conversion rate and `IsDefault=false`.
Repeated seeding refreshes reference fields and the reference version, while
preserving existing `Status`, `ConversionRate`, `IsDefault` and creation time.
Conversion rates use the framework's exact decimal type. A failed upsert leaves
no partial batch; failed parent transactions roll back the seeder as well.

At most one country can be the default: the `000002_single_default_country`
migration adds a partial unique index on `is_default`. It refuses to run when
existing data already marks several defaults, rather than choosing one; clear the
extra `is_default` flags and run the migration again. `countries.Default` returns
the default, if any, and `countries.SetDefault(ctx, store, code)` moves the flag
in one transaction, clearing the previous default first. Concurrent calls run one
after another. A missing code returns `database.NotFound` and leaves the current
default unchanged.

`Find`, `Exists`, `All` and `Enabled` borrow the store. `All` and `Enabled` sort by
name and code and fail with `fault.Conflict` above `MaxCountries` (1000) rows. The generated `countries.Countries`
table provides typed queries and administrative updates, for example
`orm.Update(ctx, tx, countries.Countries.Query(), countries.Countries.Key(), code, orm.Set(countries.Countries.Status, countries.EnabledStatus))`.
The table name carries no schema: take `tx` from `store.Write`, which selects the
store's schema. Currency and timezone collections use typed immutable JSON snapshots;
decode them explicitly to obtain fresh slices. Activation status is a generated
enum, and optional fields retain the distinction between null and zero.
