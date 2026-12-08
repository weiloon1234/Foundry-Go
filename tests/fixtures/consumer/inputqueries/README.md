# Distinct mutation-input fixture

`orm.Set(Members.Email, input)` accepts `EmailInput` and stores `StoredEmail`.
`orm.Set(Members.Note, input)` accepts `LabelInput` and stores `Nullable[StoredLabel]`. Comparisons use stored
values. `Member.AccessEmail` explicitly produces the unchanged `EmailLink` type.

Before hooks use `orm.WriteGet` and `orm.WriteNullableGet` with typed setter functions, so
omitted, NULL and present inputs retain their distinct types. The declaration's
local hooks capture persisted results in `State.ORMCaptured`. Assignment formatting
is redacted.

The mutation-input compiler cases exercise the typed ORM API. The model
directive generates the table and attaches its named hook factory.

Live before-write callbacks call `orm.WriteUnset` with a typed setter for
`Members.Note` to restore omission, independently of SQL NULL and an explicit zero input. The fixture
keeps typed getter and formatting assertions inside that callback lifetime. Ordinary
CRUD and conflicts now use ORM inputs; raw stored literals still cannot bypass a
Go mutator through a SQL conflict expression.
