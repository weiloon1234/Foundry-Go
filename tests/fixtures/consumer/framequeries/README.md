# framequeries

Numeric and temporal RANGE frames, named windows and correlated windows use `Samples`, `expr` and `rows`. `CompileRead` and `PreflightRead` retain the compiler boundary; `sql_parity_test.go` compares named frame SQL and bindings with a frozen observation. PostgreSQL assertions are in `named_postgres_test.go` and `ranges_postgres_test.go`.
