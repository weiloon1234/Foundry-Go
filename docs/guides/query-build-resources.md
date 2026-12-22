# Query build resources

Use `database/orm` declarations, `orm/expr` computations and `orm/rows` result builders.
The typed facades validate model, field, key, result and nullability ownership before
lowering through private shared `internal/ormcore` and `internal/querycore` owners.
Models carry domain values; table handles carry declaration metadata. Keep engine
state out of model method signatures and stored fields.

`TestFootprintBudgets` in
[footprint_test.go](../../tests/fixtures/goway/footprint_test.go) counts compiled
function symbols before linker elimination for each probe package and fails when a
probe exceeds its recorded count plus 15%, or when adding a model grows the count
beyond its budget. The design rules (R1–R9) are in the
[compile-footprint rules](../../database/orm/README.md#compile-footprint-rules).
Measure the affected consumer archive with the same toolchain and build settings;
a smaller linked binary alone does not prove a smaller generic compile footprint.

## Model and endpoint edges

`TestFootprintBudgets` in
[footprint_test.go](../../tests/fixtures/consumer/footprint_test.go) (the
independent consumer, skipped under the race detector) is the second enforced
budget. For each probe package under `tests/fixtures/consumer/testdata/footprint`
it compiles the package and counts defined functions, total defined symbols and
export-archive bytes. Each of the three has its own ceiling, the recorded
measurement times 1.15 rounded up, except that several ceilings of the
datatable, job and channel probes are higher. The probes are `model_type`,
`model_isolated`,
`model_assignments`, `endpoint_plain`, `endpoint_ordinary`,
`endpoint_authenticated`, `dto_validated`, `error_details`, `datatable_one`,
`datatable_many`, `job_one` and `websocket_one`. A failure on a model or endpoint
probe means a method or field on such a type probably reaches a framework generic
(query engine, signed/idempotent endpoint) again.

See [typed field computations](typed-field-computations.md) and the [model projection guide](model-projections.md).
