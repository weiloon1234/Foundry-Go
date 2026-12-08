# Temporal query acceptance

`Samples` declares the existing temporal fields, including the numeric primary
role and nullable temporal codecs. `CalendarSummaries` declares the unchanged
report result. Tests use explicit `expr.Value`/`expr.At` bindings for calendar
operations, CTEs, correlations and windows; PostgreSQL assertions preserve time
zones, DST, precision, bounds, nullability and transaction-time semantics.

The model directive generates `Samples`. `CalendarSummaries` is handwritten.
