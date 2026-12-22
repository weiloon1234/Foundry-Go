package challenge

import (
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Address is an infrastructure boundary. Models retain their concrete key type
// in public flows; only persistence serializes identity.
type Address struct {
	// Namespace is the Store's application and environment; it keeps their challenges apart in shared
	// storage.
	Namespace keyspace.Namespace
	// Provider names the auth provider that resolves the subject; a link issued through one provider cannot
	// be consumed through another.
	Provider auth.ProviderName
	// Model is the provider's model name; an identity of another model is refused.
	Model string
	// Purpose is ResetPassword or VerifyEmail; any other value is refused, and a link of one purpose cannot
	// be consumed as the other.
	Purpose Kind
}

// Validate checks the recovery purpose, namespace, provider and model.
func (a Address) Validate() error {
	if a.Purpose != ResetPassword && a.Purpose != VerifyEmail {
		return safeerror.NewFault(fault.Invalid, "invalid challenge purpose")
	}
	return credential.ValidateAddress(a.Namespace, string(a.Purpose), string(a.Provider), a.Model)
}

// Key validates the address and returns its opaque persistence scope.
func (a Address) Key() (string, error) {
	if err := a.Validate(); err != nil {
		return "", err
	}
	return credential.AddressKey(a.Namespace, string(a.Purpose), string(a.Provider), a.Model)
}

// SubjectKey returns the subject's opaque key within the validated challenge address.
func (a Address) SubjectKey(identity model.Identity) (string, error) {
	scope, err := a.Key()
	if err != nil {
		return "", err
	}
	return credential.SubjectKey(scope, a.Model, identity)
}
