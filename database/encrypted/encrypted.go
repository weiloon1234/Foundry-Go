// Package encrypted provides model field types that are stored as authenticated
// encryption envelopes, like Laravel's encrypted casts. Generated models encrypt
// assigned values with the database's key ring inside the write and decrypt them
// while hydrating, so application code reads and assigns plaintext. Each value is
// bound to its table, column and row primary key: a ciphertext copied to another
// row, column or table does not decrypt. Values never appear in formatting, JSON,
// logs or audit records, and encrypted columns cannot be compared or ordered in
// queries because every write uses a fresh random nonce.
package encrypted

import (
	"context"
	"crypto/subtle"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/redactedjson"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Purpose is the encryption purpose of every encrypted model field.
const Purpose encryption.Purpose = "foundry.model.field.v1"

// Value is implemented by encrypted field types. Seal encrypts an assigned
// plaintext for one record; Open decrypts a stored envelope for one record;
// Equal compares plaintexts for change detection. The ORM calls these;
// applications assign and read plaintext through each type's own methods.
type Value[V any] interface {
	// Seal encrypts assigned plaintext for the supplied record binding.
	Seal(context.Context, *encryption.Keyring, encryption.Context) (V, error)
	// Open decrypts a stored envelope for the supplied record binding.
	Open(context.Context, *encryption.Keyring, encryption.Context) (V, error)
	// Equal compares values for stored-change detection.
	Equal(V) bool
}

// Binding is the authenticated context of one stored value: its table, column
// and row primary key, never stored in the envelope. The key is the primary
// key's bound SQL value, so an application-assigned key is required.
func Binding(table, column string, key driver.Value) (encryption.Context, error) {
	text, err := keyText(key)
	if err != nil {
		return encryption.Context{}, err
	}
	if table == "" || column == "" {
		return encryption.Context{}, safeerror.NewFault(fault.Invalid, "encrypted field binding requires a table and column")
	}
	return encryption.NewContext(Purpose, secret.New(strconv.Quote(table)+":"+strconv.Quote(column)+":"+text))
}

func keyText(key driver.Value) (string, error) {
	switch v := key.(type) {
	case string:
		if v != "" {
			return "s" + strconv.Quote(v), nil
		}
	case int64:
		return "i" + strconv.FormatInt(v, 10), nil
	case []byte:
		if len(v) != 0 {
			return "b" + hex.EncodeToString(v), nil
		}
	}
	return "", safeerror.NewFault(fault.Invalid, "encrypted fields require an assigned primary key")
}

// state is shared by both field types: the stored envelope and, once
// assigned or opened, the plaintext. A hydrated value holds both.
type state struct {
	sealed encryption.Ciphertext
	plain  secret.String
	open   bool
}

func (s state) seal(ctx context.Context, keys *encryption.Keyring, binding encryption.Context) (state, error) {
	if keys == nil {
		return state{}, safeerror.NewFault(fault.Missing, "database has no encryption key ring for encrypted model fields")
	}
	if !s.open {
		return state{}, safeerror.NewFault(fault.Invalid, "encrypted field has no plaintext to store")
	}
	sealed, err := keys.Encrypt(ctx, binding, s.plain)
	if err != nil {
		return state{}, err
	}
	return state{sealed: sealed, plain: s.plain, open: true}, nil
}

func (s state) unseal(ctx context.Context, keys *encryption.Keyring, binding encryption.Context) (state, error) {
	if keys == nil {
		return state{}, safeerror.NewFault(fault.Missing, "database has no encryption key ring for encrypted model fields")
	}
	if s.sealed.IsZero() {
		return state{}, safeerror.NewFault(fault.Invalid, "encrypted field has no stored value")
	}
	plain, err := keys.Decrypt(ctx, binding, s.sealed)
	if err != nil {
		return state{}, err
	}
	return state{sealed: s.sealed, plain: plain, open: true}, nil
}

func (s state) equal(other state) bool {
	if s.open && other.open {
		return subtle.ConstantTimeCompare([]byte(s.plain.Reveal()), []byte(other.plain.Reveal())) == 1
	}
	return !s.sealed.IsZero() && s.sealed == other.sealed
}

func (s state) bind() (driver.Value, error) {
	if s.sealed.IsZero() {
		return nil, safeerror.NewFault(fault.Invalid, "encrypted field was not sealed before binding")
	}
	return s.sealed.Encoded(), nil
}

func decodeState(source any) (state, error) {
	text, err := codec.String[string]().Decode(source)
	if err != nil {
		return state{}, err
	}
	sealed, err := encryption.ParseCiphertext(text)
	if err != nil {
		return state{}, err
	}
	return state{sealed: sealed}, nil
}

// Text is an encrypted string field (Laravel's encrypted cast). Assign NewText
// and read Reveal. The zero value has no plaintext and cannot be stored.
type Text struct{ state state }

// NewText returns an assigned plaintext value, including for an empty string.
func NewText(plain string) Text {
	return Text{state{plain: secret.New(plain), open: true}}
}

// Reveal returns the plaintext of an assigned or hydrated value; a value that
// was never opened reveals nothing.
func (t Text) Reveal() string { return t.state.plain.Reveal() }

// IsZero reports a value with neither plaintext nor a stored envelope.
func (t Text) IsZero() bool { return !t.state.open && t.state.sealed.IsZero() }

// Seal returns a copy with a fresh encrypted envelope for binding.
// A nil key ring returns fault.Missing; absent plaintext returns fault.Invalid.
func (t Text) Seal(ctx context.Context, keys *encryption.Keyring, binding encryption.Context) (Text, error) {
	sealed, err := t.state.seal(ctx, keys, binding)
	return Text{sealed}, err
}

// Open returns a copy with plaintext decrypted from the stored envelope for binding.
// A nil key ring returns fault.Missing; a missing envelope returns fault.Invalid.
func (t Text) Open(ctx context.Context, keys *encryption.Keyring, binding encryption.Context) (Text, error) {
	opened, err := t.state.unseal(ctx, keys, binding)
	return Text{opened}, err
}

// Equal compares plaintexts when both values are open, otherwise matching nonzero envelopes.
func (t Text) Equal(other Text) bool { return t.state.equal(other.state) }

// Format writes the redaction marker without exposing plaintext or ciphertext.
func (Text) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(secret.Redacted)) }

// LogValue returns the redaction marker.
func (Text) LogValue() slog.Value { return slog.StringValue(secret.Redacted) }

// MarshalJSON encodes the redaction marker as a JSON string.
func (Text) MarshalJSON() ([]byte, error) { return []byte(strconv.Quote(secret.Redacted)), nil }

// MarshalText returns the redaction marker.
func (Text) MarshalText() ([]byte, error) { return []byte(secret.Redacted), nil }

// GoString returns the redaction marker.
func (t Text) GoString() string { return secret.Redacted }

// TextCodec stores the envelope as text. Binding requires a sealed value:
// assigned plaintext is refused until the write path (or Seal) encrypts it.
// Decoding yields a sealed value that the ORM opens during hydration. Values are
// sensitive and compare by plaintext.
func TextCodec() codec.Codec[Text] {
	return codec.New(func(t Text) (driver.Value, error) { return t.state.bind() }, func(source any) (Text, error) {
		decoded, err := decodeState(source)
		return Text{decoded}, err
	}).WithParameterType(codec.TypeText).WithSensitiveValues().WithEquality(Text.Equal)
}

// JSON is an encrypted typed JSON field (Laravel's encrypted:array and
// encrypted:json casts). The plaintext is the canonical JSON of T.
type JSON[T any] struct {
	state state
}

// NewJSON snapshots input through value.NewJSON before it is stored. Declare its
// fields with plain types: the whole value is encrypted and redacted. A field whose
// JSON is only the redaction marker, such as secret.String, would lose its content
// and returns fault.Invalid.
func NewJSON[T any](input T) (JSON[T], error) {
	snapshot, err := value.NewJSON(input)
	if err != nil {
		return JSON[T]{}, err
	}
	text, err := snapshot.Text()
	if err != nil {
		return JSON[T]{}, err
	}
	if strings.Contains(text, redactedjson.Marker) && redactedjson.InValue(reflect.ValueOf(input)) {
		return JSON[T]{}, safeerror.NewFault(fault.Invalid, "encrypted JSON holds a value that encodes only as "+secret.Redacted+", such as secret.String; use a string field, because the whole value is encrypted")
	}
	return JSON[T]{state{plain: secret.New(text), open: true}}, nil
}

// Decode returns a fresh T from the plaintext JSON with value.ParseJSON's
// strict shape checks.
func (j JSON[T]) Decode() (T, error) {
	if !j.state.open {
		return *new(T), safeerror.NewFault(fault.Invalid, "encrypted JSON field was not opened")
	}
	snapshot, err := value.ParseJSON[T](j.state.plain.Reveal())
	if err != nil {
		return *new(T), err
	}
	return snapshot.Decode()
}

// IsZero reports a value with neither plaintext nor a stored envelope.
func (j JSON[T]) IsZero() bool { return !j.state.open && j.state.sealed.IsZero() }

// Seal returns a copy with a fresh encrypted envelope for binding.
// A nil key ring returns fault.Missing; absent plaintext returns fault.Invalid.
func (j JSON[T]) Seal(ctx context.Context, keys *encryption.Keyring, binding encryption.Context) (JSON[T], error) {
	sealed, err := j.state.seal(ctx, keys, binding)
	return JSON[T]{sealed}, err
}

// Open decrypts the stored envelope for binding and checks that the plaintext fits T.
// It returns a zero value on failure.
func (j JSON[T]) Open(ctx context.Context, keys *encryption.Keyring, binding encryption.Context) (JSON[T], error) {
	opened, err := j.state.unseal(ctx, keys, binding)
	if err == nil {
		// Reject stored plaintext that no longer fits T before publishing it.
		if _, err = value.ParseJSON[T](opened.plain.Reveal()); err != nil {
			return JSON[T]{}, err
		}
	}
	return JSON[T]{opened}, err
}

// Equal compares plaintexts when both values are open, otherwise matching nonzero envelopes.
func (j JSON[T]) Equal(other JSON[T]) bool { return j.state.equal(other.state) }

// Format writes the redaction marker without exposing plaintext or ciphertext.
func (JSON[T]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(secret.Redacted)) }

// LogValue returns the redaction marker.
func (JSON[T]) LogValue() slog.Value { return slog.StringValue(secret.Redacted) }

// MarshalJSON encodes the redaction marker as a JSON string.
func (JSON[T]) MarshalJSON() ([]byte, error) { return []byte(strconv.Quote(secret.Redacted)), nil }

// MarshalText returns the redaction marker.
func (JSON[T]) MarshalText() ([]byte, error) { return []byte(secret.Redacted), nil }

// GoString returns the redaction marker.
func (j JSON[T]) GoString() string { return secret.Redacted }

// JSONCodec stores the envelope of a typed JSON plaintext as text.
func JSONCodec[T any]() codec.Codec[JSON[T]] {
	return codec.New(func(j JSON[T]) (driver.Value, error) { return j.state.bind() }, func(source any) (JSON[T], error) {
		decoded, err := decodeState(source)
		return JSON[T]{decoded}, err
	}).WithParameterType(codec.TypeText).WithSensitiveValues().WithEquality(JSON[T].Equal)
}
