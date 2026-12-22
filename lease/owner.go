package lease

import (
	"crypto/rand"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/safeformat"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// OwnerBytes is the exact length in bytes of an owner token; ParseOwner refuses any other length.
const OwnerBytes = 32

// Owner is an opaque, random adapter token. Guards have no accessor for it; a
// guard's Proof returns it to adapters.
type Owner struct{ value secret.String }

// NewOwner creates an owner token using cryptographic randomness.
func NewOwner() (Owner, error) {
	var raw [OwnerBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Owner{}, safeerror.WrapFailure(fault.Internal, "lease entropy failed", err)
	}
	return ParseOwner(raw[:])
}

// ParseOwner copies and validates an owner token of exactly OwnerBytes bytes.
func ParseOwner(data []byte) (Owner, error) {
	if len(data) != OwnerBytes {
		return Owner{}, safeerror.NewFault(fault.Invalid, "invalid lease owner size")
	}
	var owner Owner
	if [OwnerBytes]byte(data) != ([OwnerBytes]byte{}) {
		owner.value = secret.New(string(data))
	}
	return owner, owner.Validate()
}

// Validate rejects the all-zero owner token with fault.Invalid.
func (o Owner) Validate() error {
	if o.value.IsZero() {
		return safeerror.NewFault(fault.Invalid, "lease owner is not initialized")
	}
	return nil
}

// Bytes returns an owned copy of the secret owner token.
func (o Owner) Bytes() []byte {
	if o.value.IsZero() {
		return make([]byte, OwnerBytes)
	}
	return []byte(o.value.Reveal())
}

// String returns a redacted description of the owner.
func (o Owner) String() string { return "[lease owner]" }

// GoString returns a redacted description of the owner.
func (o Owner) GoString() string { return o.String() }

// Format writes the owner label without exposing the token.
func (o Owner) Format(s fmt.State, verb rune) { safeformat.Label(s, verb, o.String()) }
