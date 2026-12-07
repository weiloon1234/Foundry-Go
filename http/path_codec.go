package http

import (
	"reflect"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// PathCodec converts one decoded URL parameter to and from a concrete value.
// Implementations must be safe for concurrent use. Parse and Format must agree;
// neither receives escaped URL text. Path applies escaping exactly once.
type PathCodec[V any] interface {
	// Parse converts decoded path text to a typed value or returns a validation error.
	Parse(string) (V, error)
	// Format converts a typed path value to its textual representation before URL
	// escaping.
	Format(V) (string, error)
}

// StringPath preserves ordinary and named string types. A single parameter
// rejects an empty value, control characters, invalid UTF-8, and values equal to
// ".", "..", or "/". A value containing slashes such as "../../etc/passwd" can
// occupy one segment. Validate the value before using it as a file name.
// A final catch-all can contain multiple segments and can be empty.
func StringPath[V ~string]() PathCodec[V] {
	return nativeURLCodec[V](stringPathCodec[V]{}, contract.Type{Kind: contract.StringKind}, TextURLSyntax)
}

type stringPathCodec[V ~string] struct{}

// Parse converts text to the declared string type.
func (stringPathCodec[V]) Parse(text string) (V, error) { return V(text), nil }

// Format returns the typed string as text.
func (stringPathCodec[V]) Format(value V) (string, error) { return string(value), nil }

// PathInteger is the set of integer types supported by IntegerPath. Named
// integer types retain their identity through parsing, fields and URL generation.
type PathInteger interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// IntegerPath accepts decimal integers without plus signs, whitespace or leading
// zeroes. It checks the destination width before conversion, including named types.
func IntegerPath[V PathInteger]() PathCodec[V] {
	var zero V
	return nativeURLCodec[V](integerPathCodec[V]{}, contract.Type{Kind: contract.IntegerKind, Bits: uint8(reflect.TypeFor[V]().Bits()), Signed: !(^zero > zero)}, IntegerURLSyntax)
}

type integerPathCodec[V PathInteger] struct{}

// Parse requires canonical base-ten text within the target integer type's range.
func (integerPathCodec[V]) Parse(text string) (V, error) {
	var zero V
	// Conversion back to text detects overflow for narrower integer types. Using
	// the complemented zero distinguishes unsigned types without reflection.
	if ^zero > zero {
		parsed, err := strconv.ParseUint(text, 10, 64)
		value := V(parsed)
		if err != nil || strconv.FormatUint(uint64(value), 10) != text {
			return zero, safeerror.NewFault(fault.Invalid, "invalid integer path parameter")
		}
		return value, nil
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	value := V(parsed)
	if err != nil || strconv.FormatInt(int64(value), 10) != text {
		return zero, safeerror.NewFault(fault.Invalid, "invalid integer path parameter")
	}
	return value, nil
}

// Format returns the integer's base-ten representation.
func (integerPathCodec[V]) Format(value V) (string, error) {
	var zero V
	if ^zero > zero {
		return strconv.FormatUint(uint64(value), 10), nil
	}
	return strconv.FormatInt(int64(value), 10), nil
}

// ModelIDPath preserves model ownership when decoding and generating URLs. It
// rejects the nil UUID. Parsing is not a database lookup or authorization check.
func ModelIDPath[M any]() PathCodec[model.ID[M]] {
	return nativeURLCodec[model.ID[M]](modelIDPathCodec[M]{}, contract.Type{Kind: contract.StringKind, Format: contract.UUIDFormat, NonEmpty: true}, ModelIDURLSyntax)
}

type modelIDPathCodec[M any] struct{}

// Parse parses a model-owned identifier and rejects a zero identifier.
func (modelIDPathCodec[M]) Parse(text string) (model.ID[M], error) {
	id, err := model.ParseID[M](text)
	if err != nil {
		return model.ID[M]{}, err
	}
	if id.IsZero() {
		return id, safeerror.NewFault(fault.Invalid, "model path identity is empty")
	}
	return id, nil
}

// Format returns the model identifier's text, rejecting a zero identifier.
func (modelIDPathCodec[M]) Format(id model.ID[M]) (string, error) {
	if id.IsZero() {
		return "", safeerror.NewFault(fault.Invalid, "model path identity is empty")
	}
	return id.String(), nil
}
