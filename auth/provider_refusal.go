package auth

import (
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/model"
)

// FoundryRefusedProvider is the framework adapters' bridge for a provider that
// cannot be built: Validate, and so every registration, reports message naming
// the provider. Applications use DefineProvider.
func FoundryRefusedProvider[M model.Identifiable, K any](name ProviderName, message string, seal sqlowner.MetadataSeal) Provider[M, K] {
	if !seal.Valid() {
		return Provider[M, K]{}
	}
	return Provider[M, K]{definition: &providerDefinition[M, K]{id: &declarationID{}, name: name, refusal: safeerror.NewFault(fault.Invalid, fmt.Sprintf("authentication provider %q: %s", string(name), message))}}
}

// FoundryRefusedPasswordModel is the framework adapters' bridge for a password
// model that cannot be built: Validate, and so NewPasswordLogin, reports reason
// even after the application replaces callbacks.
func FoundryRefusedPasswordModel[M model.Identifiable, I any](reason error, seal sqlowner.MetadataSeal) PasswordModel[M, I] {
	if !seal.Valid() {
		return PasswordModel[M, I]{}
	}
	return PasswordModel[M, I]{refusal: reason}
}
