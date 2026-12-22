# DISTINCT consumer acceptance

ORM scalar GROUP BY/HAVING/DISTINCT/DISTINCT ON and complete record/set DISTINCT
retain typed values, nullable results, enum codecs and CTE membership. The runtime
tests cover count/first/exists bounds, unselected DISTINCT ON keys, ordering
precedence, cancellation and rejection before I/O. Frozen comparisons cover SQL, parameter bindings and nested SELECT boundaries.

Complete-record DISTINCT streaming uses `rows.EachRead`, and a test checks the
streamed rows. PostgreSQL cases are opt-in; local tests check SQL and invalid inputs.
