package auth

import (
	"context"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/authscope"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Assurance is set by a trusted strategy after credential verification.
// PendingMFA can never enter an ordinary authenticated handler or policy.
type Assurance uint8

const (
	// PendingMFA marks a credential that still owes its second factor, such as the result of a password
	// login by an MFA-enrolled subject. A guard answers it with MFARequired.
	PendingMFA Assurance = iota + 1
	// Authenticated is the assurance of a fully verified credential, the only one an ordinary authenticated handler or policy accepts; a password login yields it unless MFA is still required.
	Authenticated
)

func (a Assurance) valid() bool { return a == PendingMFA || a == Authenticated }

// Validate checks a restored credential's assurance before it can be used.
func (a Assurance) Validate() error {
	if !a.valid() {
		return safeerror.NewFault(fault.Invalid, "invalid authentication assurance")
	}
	return nil
}

// Proof is a verified strategy result retaining model/key ownership. It freezes
// stored identity metadata and contains no credential or authoritative roles.
// Only trusted credential adapters should create proofs; construction itself
// does not verify a password, signature, expiry, revocation or database record.
type Proof[M, K any] struct {
	_          [0]*M
	_          [0]*K
	identity   model.Identity
	assurance  Assurance
	grants     *accessGrant
	issuance   *issuanceCheck
	credential *attachedCredential
}

// Format writes a proof label without exposing identity or credential data.
func (Proof[M, K]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("authentication proof")) }

// NewProof validates the reference and assurance and constructs a trusted adapter
// result. Construction does not verify submitted credentials.
func NewProof[M, K any](reference model.Reference[M, K], assurance Assurance) (Proof[M, K], error) {
	if !assurance.valid() {
		return Proof[M, K]{}, safeerror.NewFault(fault.Invalid, "invalid authentication assurance")
	}
	identity, err := reference.Identity()
	if err != nil {
		return Proof[M, K]{}, err
	}
	return Proof[M, K]{identity: identity, assurance: assurance}, nil
}

// Identity returns the proof's stored model identity.
func (p Proof[M, K]) Identity() model.Identity { return p.identity }

// Assurance returns the proof's authentication assurance.
func (p Proof[M, K]) Assurance() Assurance { return p.assurance }

type strategyScope = authscope.Strategy

// Strategy verifies one explicitly selected credential source. Each guard owns
// its strategy invocation; no implicit fallback from an invalid credential to
// another strategy occurs. Missing inputs do not call Verify. Omitted results
// for present inputs mean invalid credentials, not anonymous authentication.
type Strategy[M, K any] struct {
	source CredentialName
	verify func(context.Context, secret.String) (value.Optional[Proof[M, K]], error)
	// bound verifies credentials from the Binder of BindStrategy; bindable
	// records that call so a missing verifier fails validation.
	bound    func(context.Context, BoundCredential) (value.Optional[Proof[M, K]], error)
	bindable bool
	// strategyScope carries whether proofs can hold access-scope grants. Its
	// zero value counts as scope-carrying; only framework session strategies
	// mark it unscoped.
	strategyScope
}

// DefineStrategy declares a verifier for one credential source; missing inputs do not
// invoke it.
func DefineStrategy[M, K any](source CredentialName, verify func(context.Context, secret.String) (value.Optional[Proof[M, K]], error)) Strategy[M, K] {
	return Strategy[M, K]{source: source, verify: verify}
}

// Validate checks the source and verifier, including a bound verifier when binding is
// enabled.
func (s Strategy[M, K]) Validate() error {
	if !identifier.Semantic(string(s.source)) || s.verify == nil || s.bindable && s.bound == nil {
		return safeerror.NewFault(fault.Invalid, "authentication strategy requires a source and verifier")
	}
	return nil
}

// Source returns the selected credential source.
func (s Strategy[M, K]) Source() CredentialName { return s.source }
