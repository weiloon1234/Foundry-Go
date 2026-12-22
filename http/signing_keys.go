package http

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// SigningKeyID is the public rotation identifier, not secret key material.
type SigningKeyID string

// SigningKey pairs a public identifier with explicitly protected key material.
// Use cryptographically random material. Length validation cannot prove entropy.
type SigningKey struct {
	// ID is written into each signature to select the verifying key: 1 to 64 ASCII letters, digits,
	// "_" or "-", distinct within a key set.
	ID SigningKeyID
	// Secret is the HMAC key: 32 to 1024 bytes of random material.
	Secret secret.String
}

// String returns the redaction marker without exposing the key.
func (k SigningKey) String() string { return secret.Redacted }

// GoString returns the redaction marker without exposing the key.
func (k SigningKey) GoString() string { return secret.Redacted }

// Format writes the redaction marker without exposing the key.
func (SigningKey) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(secret.Redacted)) }

// SigningKeys is an immutable rotation set. Active signs new values; previous
// keys only verify. Removing a key invalidates signatures created with that key.
type SigningKeys struct {
	active SigningKeyID
	keys   map[SigningKeyID]secret.String
}

// String returns the redaction marker without exposing keys.
func (k SigningKeys) String() string { return secret.Redacted }

// GoString returns the redaction marker without exposing keys.
func (k SigningKeys) GoString() string { return secret.Redacted }

// Format writes the redaction marker without exposing keys.
func (SigningKeys) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(secret.Redacted)) }

// NewSigningKeys copies at most sixteen distinct keys. IDs are bounded ASCII
// letters, digits, underscores or hyphens. Material is 32–1024 bytes. Neither keys
// nor their signatures are inferred from an application name or environment.
func NewSigningKeys(active SigningKey, previous ...SigningKey) (SigningKeys, error) {
	if len(previous) > 15 {
		return SigningKeys{}, safeerror.NewFault(fault.Invalid, "too many signing keys")
	}
	result := SigningKeys{active: active.ID, keys: make(map[SigningKeyID]secret.String, len(previous)+1)}
	add := func(k SigningKey) error {
		if !validSigningKeyID(k.ID) || len(k.Secret.Reveal()) < 32 || len(k.Secret.Reveal()) > 1024 {
			return safeerror.NewFault(fault.Invalid, "invalid signing key identifier or material length")
		}
		if _, ok := result.keys[k.ID]; ok {
			return safeerror.NewFault(fault.Duplicate, "signing key identifier is repeated")
		}
		result.keys[k.ID] = k.Secret
		return nil
	}
	if err := add(active); err != nil {
		return SigningKeys{}, err
	}
	for _, key := range previous {
		if err := add(key); err != nil {
			return SigningKeys{}, err
		}
	}
	return result, nil
}

// ActiveID returns the identifier used for new signatures.
func (k SigningKeys) ActiveID() SigningKeyID { return k.active }

// Validate requires the selected active key to exist in the key set.
func (k SigningKeys) Validate() error {
	if _, ok := k.keys[k.active]; !ok {
		return safeerror.NewFault(fault.Invalid, "signing keys have no active key")
	}
	return nil
}
func validSigningKeyID(id SigningKeyID) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		b := id[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-') {
			return false
		}
	}
	return true
}

func signingMAC(key secret.String, purpose, content string) []byte {
	mac := hmac.New(sha256.New, []byte(key.Reveal()))
	fmt.Fprintf(mac, "%d:", len(purpose))
	mac.Write([]byte(purpose))
	mac.Write([]byte(content))
	return mac.Sum(nil)
}
func (k SigningKeys) sign(purpose, content string) string {
	return base64.RawURLEncoding.EncodeToString(signingMAC(k.keys[k.active], purpose, content))
}
func (k SigningKeys) verify(id SigningKeyID, purpose, content, tag string) bool {
	key, ok := k.keys[id]
	if !ok {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(tag)
	if err != nil || len(decoded) != sha256.Size || base64.RawURLEncoding.EncodeToString(decoded) != tag {
		return false
	}
	return hmac.Equal(decoded, signingMAC(key, purpose, content))
}
