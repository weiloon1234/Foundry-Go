# nestedbindings consumer

`TeamRecords`, `ProjectRecords` and `TaskRecords` preserve stored keys, soft-delete visibility and relation slots. `TeamLinks` and `ProjectLinks` scope children through their parent. Alternate slug bindings use stored text columns, `modelbinding.ByColumn` and `ThroughSelectedRelation`.

Tests cover query counts, ambiguous-key failures, parent scoping, retrieval vetoes, eager loads and request/resource authorization checks. Model directives generate the tables; the relation declarations and the retrieval factory are handwritten. Team's handwritten `FoundryIdentity` supplies the authenticated binding identity.

PostgreSQL cases are opt-in (`make test-postgres`).
