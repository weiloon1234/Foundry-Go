# Audit query fixture

`Accounts` and `Labels` declare ORM models. `AccountIdentity` and `LabelIdentity`
retain their stored key codecs. `ORMDomain()` registers instance-owned ORM audit
observers with `AccountPolicy` and `LabelPolicy`.

Tests cover stored mutation output, automatic credential and JSON redaction,
excluded notes, exact decimals, natural-key identity, omitted untouched fields,
history readers, soft delete/restore, and rollback together with the model.
`ORMEmailAfter` reads the stored email after a change through an audit capture.
Presentation methods remain opt-in. Set-based writes acknowledge skipped model
hooks; `orm.UpdateEach` retains per-model auditing. Model directives generate the
typed tables; the audit policies and key identities are handwritten.
