package contract

import "github.com/weiloon1234/Foundry-Go/enum"

// EnumJSONKey reuses the same enum cases as value contracts. A string enum's
// object name is the case's exact value (not its case name); an integer enum's
// is the value in canonical decimal. A custom enum text representation needs its
// own DefineJSONKey declaration.
func EnumJSONKey[K enum.Scalar](descriptor enum.Descriptor[K]) JSONKey[K] {
	id := TypeID(descriptor.PackagePath() + "." + descriptor.Name())
	return defineJSONKey(DefineScalar[K](EnumType(id, descriptor)), EnumJSONKeySyntax, false)
}
