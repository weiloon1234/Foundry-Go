package mfa

import (
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Address is the persistence boundary. A model/provider shares one TOTP factor
// across its guards; guard names do not create independent factor enrollments.
type Address struct {
	// Namespace is the Store's application and environment; it keeps their factors apart in shared storage.
	Namespace keyspace.Namespace
	// Provider names the auth provider of the enrolled model.
	Provider auth.ProviderName
	// Model is the provider's model name; an identity of another model is refused.
	Model string
}

// Validate checks the namespace, provider and model address components.
func (a Address) Validate() error {
	return credential.ValidateAddress(a.Namespace, "mfa.totp", string(a.Provider), a.Model)
}

// Key validates the address and returns its opaque TOTP persistence scope.
func (a Address) Key() (string, error) {
	return credential.AddressKey(a.Namespace, "mfa.totp", string(a.Provider), a.Model)
}

// SubjectKey returns the subject's opaque key within the validated MFA address.
func (a Address) SubjectKey(identity model.Identity) (string, error) {
	scope, err := a.Key()
	if err != nil {
		return "", err
	}
	return credential.SubjectKey(scope, a.Model, identity)
}
