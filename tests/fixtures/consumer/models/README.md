# Shared model declarations

`Users`, `Orders`, `Countries`, `Locations`, `Measurements`, `LedgerEntries`,
`Groups`, `Memberships`, `Friendships` and `WriteRecords` declare the shared
models. Their keys have the primary role for insert-select mappings. Column
aliases and database defaults come from the model tags.

Use `UserLinks`, `OrderLinks`, `CountryLinks`, `LocationLinks`, `GroupLinks` and
`MembershipLinks` for relations, and `UserValues` for aggregate slots. No model
has a custom mutator, managed timestamp or soft-delete role.

Model directives generate these typed tables.

`user.CurrentEmailAssignment()` returns `orm.Assignment[User]` for the current
email, preserving an explicit empty string. For a product's creator key,
`product.CreatorAssignment()` returns an assignment for `models.User`.
The root tests consume the actual helper results through the ORM write pipeline
and check supplied values and presence.
