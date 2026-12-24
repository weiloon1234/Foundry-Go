// Package keyaddress owns bounded physical address encoding for feature adapters.
package keyaddress

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

type Address struct {
	Namespace keyspace.Namespace
	Name      string
	Hash      [sha256.Size]byte
	valid     bool
}

func New(namespace keyspace.Namespace, name, logical string) (Address, error) {
	if err := namespace.Validate(); err != nil {
		return Address{}, err
	}
	if !keyspace.ValidName(name) || len(logical) == 0 || len(logical) > keyspace.MaxKeyBytes || !utf8.ValidString(logical) {
		return Address{}, safeerror.NewFault(fault.Invalid, "invalid family or logical key")
	}
	for _, r := range logical {
		if unicode.IsControl(r) {
			return Address{}, safeerror.NewFault(fault.Invalid, "keys cannot contain control characters")
		}
	}
	return Address{Namespace: keyspace.Namespace{Application: strings.Clone(namespace.Application), Environment: strings.Clone(namespace.Environment)}, Name: strings.Clone(name), Hash: sha256.Sum256([]byte(logical)), valid: true}, nil
}

// FromHash restores an address from its validated parts and logical-key hash,
// for adapters that persist or transfer an address without its logical key.
func FromHash(namespace keyspace.Namespace, name string, hash [sha256.Size]byte) (Address, error) {
	if err := namespace.Validate(); err != nil {
		return Address{}, err
	}
	if !keyspace.ValidName(name) {
		return Address{}, safeerror.NewFault(fault.Invalid, "invalid family name")
	}
	return Address{Namespace: keyspace.Namespace{Application: strings.Clone(namespace.Application), Environment: strings.Clone(namespace.Environment)}, Name: strings.Clone(name), Hash: hash, valid: true}, nil
}
func (a Address) Validate() error {
	if !a.valid {
		return safeerror.NewFault(fault.Invalid, "key is not initialized")
	}
	return nil
}
func (a Address) String(feature keyspace.Feature) string {
	if !a.valid {
		return ""
	}
	var hash [2 * sha256.Size]byte
	hex.Encode(hash[:], a.Hash[:])
	return Prefix(feature, a.Namespace) + a.Name + ":" + string(hash[:])
}

// Version is the shared physical address format, independent of payload versions.
const Version = "v1"

// Prefix encodes validated feature and namespace components for runtime and inspection.
func Prefix(feature keyspace.Feature, namespace keyspace.Namespace) string {
	return "foundry:" + string(feature) + ":" + Version + ":" + namespace.Application + ":" + namespace.Environment + ":"
}
