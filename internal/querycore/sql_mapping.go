package querycore

import "github.com/weiloon1234/Foundry-Go/internal/safeerror"

import "github.com/weiloon1234/Foundry-Go/fault"

// ValidateSQLMapping owns the declaration rules for destination columns that a
// source write fills from SQL.
func ValidateSQLMapping(model *ModelDefinition, column string, mutated bool) error {
	if mutated {
		return safeerror.NewFault(fault.Invalid, "SQL mapping cannot bypass a Go field mutator; supply a literal draft input")
	}
	if model.Timestamps != nil && column == model.Timestamps.Updated {
		return safeerror.NewFault(fault.Invalid, "SQL mapping cannot replace a managed update timestamp")
	}
	for _, c := range model.Columns {
		if c.Name == column && c.Encrypted {
			return safeerror.NewFault(fault.Invalid, "SQL mapping cannot copy an encrypted envelope")
		}
	}
	return nil
}
