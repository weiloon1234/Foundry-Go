package record

import (
	"database/sql/driver"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// FoundryStoredField is the framework's deferred stored-change boundary.
// Bind runs only for selected, disclosed snapshots.
// Example: FoundryStoredField{Name: "name", Type: codec.TypeText, After: true, Changed: true, Bind: bindStored}.
type FoundryStoredField struct {
	// Name is the column name and must be a valid SQL identifier.
	Name string
	// Type is the codec's parameter type. Typed readers refuse a codec of another
	// type, and TypeJSON values have their sensitive keys masked.
	Type codec.ParameterType
	// Sensitive marks a codec whose values must not be stored: the snapshots are
	// redacted and Bind is not called.
	Sensitive bool
	// Before reports that a stored value exists before the write. Before or After
	// must be true.
	Before bool
	// After reports that a stored value exists after the write.
	After bool
	// Assigned reports that the write set the column explicitly; it requires After.
	Assigned bool
	// Changed reports that the write changed the stored value. It must be true when
	// only one of Before and After is true.
	Changed bool
	// Bind returns the driver value before (false) or after (true) the write. It runs
	// only for existing sides of a field that is stored unredacted, which requires it.
	Bind func(after bool) (driver.Value, error)
}

// FoundryCapture reuses capture policy with already computed lifecycle flags.
// A valid metadata capability is required before any callback.
// Example: FoundryCapture(builder, field, Automatic, sqlowner.Metadata()).
func FoundryCapture[M, K any](builder *Builder[M, K], field FoundryStoredField, disclosure Disclosure, seal sqlowner.MetadataSeal) error {
	if !seal.Valid() {
		return safeerror.NewFault(fault.Invalid, "invalid audit metadata capability")
	}
	if builder == nil || builder.seen == nil {
		return safeerror.NewFault(fault.Invalid, "audit builder is not initialized")
	}
	if err := disclosure.Validate(); err != nil {
		return builder.fail(err)
	}
	if builder.skips(field.Name, field.Assigned, field.Changed) {
		return builder.skip(field.Name)
	}
	captured, err := captureStoredField(field, disclosure)
	if err != nil {
		return builder.fail(err)
	}
	return builder.Add(Field[M]{field: captured, before: field.Before, after: field.After, excluded: disclosure.omits()})
}
