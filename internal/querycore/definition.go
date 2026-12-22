package querycore

// Column describes one persisted column at the generated declaration boundary.
// DatabaseDefault permits omission of a non-nullable field on insert; the actual
// SQL default expression remains owned by the migration, never duplicated here.
// Encrypted marks a database/encrypted field, bound to the row's primary key.
type Column struct {
	// NonCollatable marks a column that takes no COLLATE: a non-text type, or a text type such as a native enum.
	// Projections of the column keep the mark.
	NonCollatable bool
	// Name is the unquoted SQL column name.
	Name string
	// Nullable permits SQL NULL, and so lets an insert omit the column.
	Nullable bool
	// DatabaseDefault lets an insert omit the column so the default declared by the migration applies.
	DatabaseDefault bool
	// Encrypted columns store ciphertext bound to the row's primary key. That key cannot be encrypted or a database
	// default; the framework generates an omitted model.ID key, and other keys are assigned by the application.
	Encrypted bool
}
