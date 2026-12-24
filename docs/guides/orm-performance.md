# ORM performance

The independent consumer's `BenchmarkORMCompile` measures typed query creation,
validation and SQL compilation without database I/O. `BenchmarkORMPostgresReads`
compares direct `database/sql`, Foundry SQL execution and typed ORM model
queries at 1, 100 and 1000 rows. Every variant uses identical compiled SQL, the
same pgx connector configuration and equivalent concrete codecs. The agreement
test compares complete decoded models, including NULLs, enums, UUIDs and dates.

These are warm, sequential reads over an indexed 1000-row table in a unique
isolated schema with [passing-test cleanup](contributing.md#postgresql-acceptance).
Both pools have one connection; driver statement caches and
PostgreSQL buffers are warmed before timing. The typed variant constructs and
compiles its query on each read; SQL variants reuse the compiled statement.
The model has eight persisted columns and many unloaded relation slots, so
its collection allocation includes those slots. The measurements do not compare
other ORM libraries, concurrent saturation or transaction/hook write workloads.

Run from the repository root with an explicitly configured private
`FOUNDRY_TEST_POSTGRES_URL` and `FOUNDRY_TEST_POSTGRES_REQUIRED=1`:

```sh
make benchmark-orm
```

Keep credentials out of command text and reports. The existing private test
configuration and [PostgreSQL helpers](../../testkit/postgres/postgres.go) own
connection and non-destructive namespace setup. Read latency depends on database
placement, host load, cache warmth and the selected fields; a local ratio cannot
predict a remote application's latency.

For current queries, use the [model query guide](model-queries.md). The
[retired-names ledger](../../internal/retirement/denied.json) gives the replacement
for documented retired names.

## Recorded measurement, 2026-12-24

Produced with `make benchmark-orm` (see above) on Go 1.27.5, an Apple M4 Max with
64 GiB RAM and local PostgreSQL 18.6. Runtime GC and CPU settings were Go's
defaults (16 logical CPUs). Compilation finished before timing; both paths include
the same adapter's schema checkout checks. Each entry is the median of five
one-second samples.

| Rows per read | Direct SQL | Typed ORM | Difference |
| --- | ---: | ---: | ---: |
| 1 | 67.4 µs | 87.8 µs | +20.4 µs |
| 100 | 405 µs | 225 µs | -181 µs |
| 1000 | 2.62 ms | 1.22 ms | -1.40 ms |

The typed ORM is faster from a hundred rows on. Direct SQL here scans every column
through the `sql.Scanner` of its codec, and the connector contains each step alone.
The ORM scans built-in types into plain Go values and contains the iteration of a
collection once.

| Build, validate and compile | Time | Allocated bytes | Allocations |
| --- | ---: | ---: | ---: |
| List query | 3.14 µs | 4175 | 75 |
| Filter-heavy query | 4.49 µs | 6100 | 113 |

For large reads, result-slice growth and complete model storage dominate
allocations. The result-equivalence test also verifies one application SELECT
for every tested list size; driver schema checks are separate and shared by both
paths.

These are runtime ORM measurements; they do not measure Go build time or other ORM libraries.
