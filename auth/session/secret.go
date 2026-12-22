package session

import (
	"fmt"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// SecretBytes is the number of random bytes in every session secret.
const SecretBytes = credential.SecretBytes

// EncodedSecretBytes is the length of a session secret as unpadded base64url text; HashSecret refuses any other length.
const EncodedSecretBytes = credential.EncodedSecretBytes

// Digest is a SHA-256 credential hash at the explicit adapter boundary.
// It cannot be submitted in place of the raw session secret.
type Digest struct{ hash credential.Digest }

// Format writes the label "session digest" without exposing the value.
func (Digest) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("session digest")) }

// Hex returns the digest's hexadecimal persistence representation.
func (d Digest) Hex() string { return d.hash.Hex() }

// IsZero reports whether the digest is uninitialized.
func (d Digest) IsZero() bool { return d.hash.IsZero() }

// Equal compares session digests.
func (d Digest) Equal(other Digest) bool { return d.hash.Equal(other.hash) }

// ParseDigest restores a session digest from its hexadecimal representation.
func ParseDigest(text string) (Digest, error) {
	hash, err := credential.ParseDigest(text)
	return Digest{hash: hash}, err
}

// HashSecret accepts only a canonical 256-bit random session-secret encoding.
// Malformed inputs fail before any persistence operation.
func HashSecret(value secret.String) (Digest, error) {
	hash, err := credential.Hash(value)
	if err != nil {
		return Digest{}, auth.Unauthenticated.WithCause(nil)
	}
	return Digest{hash: hash}, nil
}
func newSecret() (secret.String, Digest, error) {
	value, hash, err := credential.New()
	return value, Digest{hash: hash}, err
}
