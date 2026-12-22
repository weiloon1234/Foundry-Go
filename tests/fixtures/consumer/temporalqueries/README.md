# Temporal query acceptance

`Samples` declares temporal fields, with a numeric primary key role and nullable
temporal codecs. `CalendarSummaries` declares the report result. Tests use
explicit `expr.Value`/`expr.At` bindings for calendar operations, CTEs,
correlations and windows; PostgreSQL assertions cover time zones, DST,
precision, bounds, nullability and transaction-time semantics.

The model directive generates `Samples`. `CalendarSummaries` is handwritten.
