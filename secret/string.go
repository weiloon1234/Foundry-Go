// Package secret makes accidental formatting/serialization of credentials safe.
// It does not promise memory erasure or protect values explicitly revealed by
// application code for use with an external client.
package secret

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"unique"
)

// Redacted is the text that formatting, logging and JSON or text encoding of a String write instead of its
// value, so encoding a String and decoding the result does not give the secret back.
const Redacted = "[REDACTED]"

// String holds a sensitive string. Only Reveal returns the original value.
type String struct{ value unique.Handle[secretText] }

// Keep the bytes behind a comparable handle so fmt's reflection fallback
// cannot walk into them when it bypasses Format, such as on an invalid %p.
type secretText string

// New wraps a string as a secret.
func New(value string) String {
	if value == "" {
		return String{}
	}
	return String{value: unique.Make(secretText(value))}
}

// Reveal returns the underlying unredacted string.
func (s String) Reveal() string {
	if s.IsZero() {
		return ""
	}
	return string(s.value.Value())
}

// IsZero reports whether the underlying secret is empty.
func (s String) IsZero() bool { return s == (String{}) }

// String returns the redaction marker.
func (s String) String() string { return Redacted }

// GoString returns the redaction marker.
func (s String) GoString() string { return Redacted }

// Format writes the redaction marker without applying the verb or flags.
func (String) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(Redacted)) }

// LogValue returns the redaction marker for logging.
func (s String) LogValue() slog.Value { return slog.StringValue(Redacted) }

// MarshalText encodes the redaction marker as text.
func (s String) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// MarshalJSON encodes the redaction marker as JSON.
func (s String) MarshalJSON() ([]byte, error) { return json.Marshal(Redacted) }

// UnmarshalText replaces the secret with the supplied text.
func (s *String) UnmarshalText(data []byte) error { *s = New(string(data)); return nil }
