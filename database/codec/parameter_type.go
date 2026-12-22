package codec

import "database/sql/driver"

// ParameterType identifies the SQL representation of a standalone bound value.
// It does not declare a column schema. The zero value is unspecified; custom
// codecs must opt in before they can create typed SQL parameter expressions.
type ParameterType uint8

const (
	// TypeBoolean casts a bound parameter to PostgreSQL boolean; Bool reports it.
	TypeBoolean ParameterType = iota + 1
	// TypeInteger casts a bound parameter to bigint; Signed and Unsigned report it.
	TypeInteger
	// TypeFloat casts a bound parameter to double precision; Float reports it.
	TypeFloat
	// TypeText casts a bound parameter to text; String reports it. Only codecs of this kind can be collatable.
	TypeText
	// TypeUUID casts a bound parameter to uuid; ID reports it.
	TypeUUID
	// TypeDecimal casts a bound parameter to numeric; Decimal reports it.
	TypeDecimal
	// TypeDate casts a bound parameter to date; Date reports it.
	TypeDate
	// TypeTime casts a bound parameter to time without time zone; WallTime reports it.
	TypeTime
	// TypeLocalDateTime casts a bound parameter to timestamp without time zone; LocalDateTime reports it.
	TypeLocalDateTime
	// TypeDateTime casts a bound parameter to timestamp with time zone; Time and DateTime report it.
	TypeDateTime
	// TypeBytes casts a bound parameter to bytea; Bytes reports it.
	TypeBytes
	// TypeInterval casts a bound parameter to interval; Interval reports it.
	TypeInterval
	// TypeJSON casts a bound parameter to jsonb; JSON reports it.
	TypeJSON
)

// ParameterType reports the codec's standalone SQL representation. Nullable and
// validated adapters preserve it; binding and decoding retain their own checks.
func (c Codec[T]) ParameterType() ParameterType { return c.parameterType }

// WithParameterType declares the SQL representation used by a custom codec.
// The caller owns compatibility between this representation and both callbacks.
// Invalid/unspecified kinds are rejected when compiling parameter expressions.
func (c Codec[T]) WithParameterType(kind ParameterType) Codec[T] {
	c.parameterType = kind
	return c
}

func typed[T any](kind ParameterType, encode func(T) (driver.Value, error), decode func(any) (T, error)) Codec[T] {
	return Codec[T]{encode: encode, decode: decode, parameterType: kind, trusted: true}
}
