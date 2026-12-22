# cursorqueries consumer

Projection, completed-record composition and recursive result cursors use ORM/rows declarations. Tests assert query identity, one-statement page reads, cancellation, codec failures, NULL endpoints, bounds and disposal of partial pages.

Grouped results, DTO DISTINCT ON, CTE/set windows and nullable/window scalar
pagination use ORM/rows. `record_distinct_postgres_test.go` asserts joined
complete-model DISTINCT ON through `rows.DistinctOnRecord`, with input-scope
ordering and the complete model decoder.

PostgreSQL cases are opt-in (`make test-postgres`).
