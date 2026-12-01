# ORM performance

The independent consumer's `BenchmarkORMCompile` measures typed query creation,
validation and SQL compilation without database I/O. `BenchmarkORMPostgresReads`
compares direct `database/sql`, Foundry SQL execution and handwritten ORM model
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

## Recorded measurement, 2026-10-11

Produced with `make benchmark-orm` (see above) on Go 1.27.1, an Apple M4 Max with
64 GiB RAM and local PostgreSQL 18.6. Runtime GC and CPU settings were Go's
defaults (16 logical CPUs). Compilation finished before timing; both paths include
the same adapter's schema checkout checks. Each entry is the median of five
one-second samples.

| Rows per read | Direct SQL | Typed ORM | Added ORM cost |
| --- | ---: | ---: | ---: |
| 1 | 62.4 µs | 67.4 µs | 5.0 µs / 8.1% |
| 100 | 197.1 µs | 204.8 µs | 7.7 µs / 3.9% |
| 1000 | 1.190 ms | 1.170 ms | Within sample variation |

The 1000-row ORM and direct-SQL ranges overlap; their median difference is not
evidence that the ORM is faster.

| Build, validate and compile | Time | Allocated bytes | Allocations |
| --- | ---: | ---: | ---: |
| List query | 3.01 µs | 4125 | 72 |
| Filter-heavy query | 4.26 µs | 6057 | 106 |

For large reads, result-slice growth and complete model storage dominate
allocations. The result-equivalence test also verifies one application SELECT
for every tested list size; driver schema checks are separate and shared by both
paths.

These are runtime ORM measurements; they do not measure Go build time or other ORM libraries.
