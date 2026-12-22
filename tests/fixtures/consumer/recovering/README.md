# recovering consumer

`MemberRecords` declares the recovery table, password codec and typed email revision. `MemberIdentity` preserves its stored identity. Before-write hooks rotate the revision when a member is created or its email changes; otherwise `orm.WriteUnset` removes any submitted revision. A test installs an `UPDATE OF email_revision` trigger, which fails if an unchanged email still assigns the column.

Password reset, verification, login rehash and revision tests use these ORM declarations. The supplied transaction owns model-first locks, challenge consumption and stable credential revocations. The tests cover expired and reused links, redaction, and the committed outcome reported when an after-commit step fails. The model directive generates the table, and `hooks=memberHooks` names the handwritten hook factory. A handwritten `FoundryIdentity` delegates to `MemberIdentity` for the auth contracts.

PostgreSQL cases are opt-in (`make test-postgres`).
