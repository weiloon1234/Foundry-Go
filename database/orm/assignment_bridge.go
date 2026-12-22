package orm

import (
	"slices"

	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// FoundryOverrideAssignments returns a copy of base with each override in place
// of the assignment of the same column, appending the others. Column identity
// and values stay inside this package.
// Example: FoundryOverrideAssignments(draft, overrides, sqlowner.Metadata()).
func FoundryOverrideAssignments[M any](base, overrides []Assignment[M], seal sqlowner.MetadataSeal) []Assignment[M] {
	result := slices.Clone(base)
	if !seal.Valid() {
		return append(result, Assignment[M]{err: invalid("invalid SQL owner capability")})
	}
	// Each base assignment is replaced at most once, so two overrides of one
	// column are still refused as a repeated assignment by the write.
	replaced := make([]bool, len(base))
	for _, override := range overrides {
		column, position := override.column(), -1
		for i := range base {
			if column != "" && !replaced[i] && base[i].owner == override.owner && base[i].column() == column {
				position = i
				break
			}
		}
		if position < 0 {
			result = append(result, override)
			continue
		}
		replaced[position] = true
		result[position] = override
	}
	return result
}

// column is empty for an assignment that carries only its construction failure.
func (a Assignment[M]) column() string {
	if a.adjust != nil {
		return a.adjust.Field.Column
	}
	return a.core.Field.Column
}
