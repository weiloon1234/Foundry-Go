# pagequeries consumer

Ordinary model pagination, eager lookahead and projected pages use ORM/rows declarations. Tests assert counts, lookahead hydration, eager-query accounting, cancellation and failure disposal.

Grouped results, CTE/set windows and nullable/window scalar pagination use
ORM/rows. `record_distinct_postgres_test.go` asserts joined complete-model
DISTINCT ON through `rows.DistinctOnRecord`, with input-scope ordering and the
complete model decoder.

PostgreSQL cases are opt-in (`make test-postgres`).
