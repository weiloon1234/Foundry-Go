package encryption

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// MaxBindingBytes is the longest record binding NewContext accepts; a longer one fails with fault.Invalid.
const MaxBindingBytes = 8192

// Purpose separates uses of encryption, for example auth.mfa.totp.v1.
type Purpose string

// Context authenticates a purpose and exact owning-record binding alongside an
// envelope. It is not stored in the envelope and must be reconstructed from
// trusted record identity at decryption. Include tenant and record generation
// when relevant. Empty bindings are rejected.
type Context struct {
	purpose Purpose
	binding secret.String
}

// NewContext constructs a context from a semantic purpose and a nonempty, bounded binding.
func NewContext(purpose Purpose, binding secret.String) (Context, error) {
	if !identifier.Semantic(string(purpose)) || binding.IsZero() || len(binding.Reveal()) > MaxBindingBytes {
		return Context{}, safeerror.NewFault(fault.Invalid, "invalid encryption context")
	}
	return Context{purpose: purpose, binding: binding}, nil
}

// Validate validates the purpose and binding using NewContext.
func (c Context) Validate() error { _, err := NewContext(c.purpose, c.binding); return err }

// Format writes a fixed label without exposing the binding.
func (Context) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("encryption context")) }

// LogValue returns a fixed log label without exposing the binding.
func (Context) LogValue() slog.Value { return slog.StringValue("encryption context") }

// MarshalJSON encodes the redaction marker instead of context data.
func (Context) MarshalJSON() ([]byte, error) { return json.Marshal(secret.Redacted) }
func (c Context) aad(id KeyID) []byte {
	// Length prefixes preserve exact boundaries, including arbitrary binary
	// bindings that must not undergo UTF-8 replacement or normalization.
	return appendContext(nil, version, string(id), string(c.purpose), c.binding.Reveal())
}
func appendContext(out []byte, parts ...string) []byte {
	for _, part := range parts {
		size := uint32(len(part))
		out = binary.BigEndian.AppendUint32(out, size)
		out = append(out, part...)
	}
	return out
}
