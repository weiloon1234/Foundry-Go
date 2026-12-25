// Package value distinguishes absent fields, explicit nulls, and present values.
// Optional[Nullable[T]] represents all three states without losing T's type.
package value

import (
	"bytes"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Optional represents an omitted field or a present T, including T's zero value.
// Its zero value is omitted. Use json:",omitzero" on enclosing DTO fields; an
// omitted Optional cannot serialize as a standalone JSON value.
type Optional[T any] struct {
	value T
	set   bool
}

// Set returns a present Optional containing the supplied value, including its zero value.
func Set[T any](value T) Optional[T] { return Optional[T]{value: value, set: true} }

// IsSet reports whether the optional value is present.
func (v Optional[T]) IsSet() bool { return v.set }

// IsZero reports whether the optional value is omitted.
func (v Optional[T]) IsZero() bool { return !v.set }

// Get returns the stored value and whether it is present.
func (v Optional[T]) Get() (T, bool) { return v.value, v.set }

// MarshalJSON encodes a present value; an omitted value returns a missing fault and requires
// omitzero at its containing field. A present value that encodes as null, such as a nil slice,
// map or pointer, is rejected unless T is a Nullable or a JSON document.
func (v Optional[T]) MarshalJSON() ([]byte, error) {
	if !v.set {
		return nil, safeerror.NewFault(fault.Missing, "omitted field has no JSON value; use omitzero")
	}
	return marshalPresent(v.value)
}

// UnmarshalJSON decodes a present value, rejecting null unless T is a Nullable or a JSON
// document. The receiver changes only on success.
func (v *Optional[T]) UnmarshalJSON(data []byte) error {
	var decoded T
	if isNull(data) && !isNullable(decoded) && !isJSONDocument(decoded) {
		return safeerror.NewFault(fault.Invalid, "non-nullable field cannot decode null")
	}
	if err := unmarshalPresent(data, &decoded); err != nil {
		return err
	}
	*v = Set(decoded)
	return nil
}

// Nullable represents database/transport null or a present T. It does not
// represent omission. The zero value is null; Of includes T's zero value.
type Nullable[T any] struct {
	value T
	valid bool
}

// Of returns a non-null Nullable containing the supplied value, including its zero value.
func Of[T any](value T) Nullable[T] { return Nullable[T]{value: value, valid: true} }

// Null returns a null Nullable value.
func Null[T any]() Nullable[T] { return Nullable[T]{} }

// IsNull reports whether the value is null.
func (v Nullable[T]) IsNull() bool { return !v.valid }

// Get returns the stored value and whether it is non-null.
func (v Nullable[T]) Get() (T, bool) { return v.value, v.valid }
func (v Nullable[T]) nullableValue() {}

// ToNullable returns the value of v, or null when v is omitted. The result no longer
// tells an omitted field from a null one, so do not use it for a partial update, whose
// input is Optional[Nullable[T]].
// Example: orm.SetNullable(Users.Nickname, value.ToNullable(nickname)).
func ToNullable[T any](v Optional[T]) Nullable[T] { return Nullable[T]{value: v.value, valid: v.set} }

// ToOptional returns the value of v, or an omitted Optional when v is null.
// Example: UserResource{Nickname: value.ToOptional(user.Nickname)}.
func ToOptional[T any](v Nullable[T]) Optional[T] { return Optional[T]{value: v.value, set: v.valid} }

// MarshalJSON encodes null or the present value as JSON. A present value that itself encodes
// as null, such as a nil slice, map or pointer passed to Of, is rejected unless T is a Nullable
// or a JSON document.
func (v Nullable[T]) MarshalJSON() ([]byte, error) {
	if !v.valid {
		return []byte("null"), nil
	}
	return marshalPresent(v.value)
}

// UnmarshalJSON decodes null or a present JSON value, replacing the receiver only on success.
func (v *Nullable[T]) UnmarshalJSON(data []byte) error {
	if isNull(data) {
		*v = Null[T]()
		return nil
	}
	var decoded T
	if err := unmarshalPresent(data, &decoded); err != nil {
		return err
	}
	*v = Of(decoded)
	return nil
}

func isNull(data []byte) bool { return bytes.Equal(bytes.TrimSpace(data), []byte("null")) }
func isNullable(v any) bool   { _, ok := v.(interface{ nullableValue() }); return ok }

// IsNullableType reports whether T carries Foundry's nullable-value contract.
// It inspects type capability without invoking methods or reading a value.
func IsNullableType[T any]() bool { return isNullable(*new(T)) }

// IsOptionalType reports whether T carries Foundry's optional-value contract.
// It checks type capability without invoking methods or reading a value.
func IsOptionalType[T any]() bool {
	_, ok := any(*new(T)).(jsonOptional)
	return ok
}

func marshalPresent(v any) ([]byte, error) {
	data, err := jsoncodec.Marshal(v)
	if err != nil {
		return nil, jsoncodec.MethodError(err)
	}
	if isNull(data) && !isNullable(v) && !isJSONDocument(v) {
		return nil, safeerror.NewFault(fault.Invalid, "present value encoded null; use Nullable explicitly")
	}
	return data, nil
}

// Use the same exact-number representation as typed snapshots and transport
// descriptors, including when wrappers nest and the outer decoder's options
// cannot pass through a custom UnmarshalJSON method.
func unmarshalPresent(data []byte, target any) error {
	return jsoncodec.MethodError(jsoncodec.UnmarshalExact(data, target))
}
