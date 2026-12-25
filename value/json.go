package value

import (
	jsonv2 "encoding/json/v2"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/decimal"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	// JSONMaxBytes is the size limit, 1 MiB, of a typed JSON document, both as input text and as canonical text.
	// A larger document fails with fault.Invalid.
	JSONMaxBytes = jsonwire.MaxBytes
	// JSONMaxDepth is the deepest level a value in a typed JSON document may sit, with the root at level 0.
	// Pointers and wrappers such as Nullable add no level. It is the largest JSONEncodingLimits.Depth too.
	JSONMaxDepth = jsonwire.MaxDepth
	// JSONMaxNodes is the most values and object names, counted together, in a typed JSON document. NewJSON also
	// limits its walk of the Go input to four times as many steps. Pointers, interface values and wrappers such
	// as Nullable take steps but add no node, so it can refuse input whose JSON text ParseJSON accepts.
	JSONMaxNodes = jsonwire.MaxNodes
	// JSONMaxNumberDigits is the most digits one number in a typed JSON document may take when written without an
	// exponent. An exponent above this figure, or below its negative, is refused too.
	JSONMaxNumberDigits = decimal.MaxDigits
)

// JSON stores an immutable, typed JSON snapshot. Decode returns fresh values,
// including fresh maps/slices. Canonical equality matches JSONB value equality;
// object key order and numeric spelling are not retained. The zero value is
// invalid, not JSON null or SQL NULL. Use JSON[Nullable[T]] for JSON null and
// Nullable[JSON[T]] for a nullable SQL column.
type JSON[T any] jsonwire.Snapshot[T]

// NewJSON snapshots a concrete Go value through its JSON representation.
// Custom JSON/text methods own their validation and must be deterministic and
// safe for concurrent use, preserve inputs and return owned decoded values.
// Construction retains only canonical text, never the input's maps or slices.
func NewJSON[T any](input T) (JSON[T], error) {
	budget := jsonInputBudget{}
	if err := budget.check(reflect.ValueOf(input), 0); err != nil {
		return JSON[T]{}, err
	}
	data, err := jsoncodec.Marshal(input)
	if err != nil {
		return JSON[T]{}, invalidJSONCause(err)
	}
	return ParseJSON[T](string(data))
}

// ParseJSON validates JSON syntax, resource bounds and its concrete Go shape.
// Unknown/duplicate keys, missing required struct fields, invalid Unicode, the
// character U+0000 and nulls in non-nullable fields fail. Optional, omitempty and
// omitzero fields may be absent. Custom unmarshalers own the schema inside their
// representation. The error of a document whose shape does not fit T names the declared
// member, such as $.settings.theme. It names no member when a Go type itself refuses its
// value: a number that the type cannot hold, or a value that its own decoder does not
// accept. It never contains a key or a value of the document.
func ParseJSON[T any](text string) (JSON[T], error) {
	if len(text) == 0 || len(text) > JSONMaxBytes {
		return JSON[T]{}, invalidJSON()
	}
	snapshot, err := jsonwire.ParseSnapshot[T]([]byte(text), func(canonical string, node any) error {
		if mismatch := validateJSONShape(node, reflect.TypeFor[T](), 0); mismatch != nil {
			return mismatch.failure()
		}
		_, err := decodeJSON[T](canonical)
		return err
	})
	return JSON[T](snapshot), err
}

const invalidJSONText = "invalid typed JSON value or schema"

func invalidJSONCause(err error) error {
	return safeerror.WrapFault(fault.Invalid, invalidJSONText, safeerror.Diagnostic("JSON codec failed", err))
}

func invalidJSON() error {
	return safeerror.NewFault(fault.Invalid, invalidJSONText)
}

// IsZero reports whether the JSON document is uninitialized.
func (v JSON[T]) IsZero() bool { return jsonwire.Snapshot[T](v).Text() == "" }

// IsJSONNull reports whether the stored JSON text is the null literal.
func (v JSON[T]) IsJSONNull() bool { return jsonwire.Snapshot[T](v).Text() == "null" }

// Text returns canonical JSON for an explicit transport/codec boundary.
func (v JSON[T]) Text() (string, error) {
	text := jsonwire.Snapshot[T](v).Text()
	if text == "" {
		return "", invalidJSON()
	}
	return text, nil
}

// Decode creates an independent T. Dynamic interface values use json.Number.
func (v JSON[T]) Decode() (T, error) {
	text, err := v.Text()
	if err != nil {
		return *new(T), err
	}
	return decodeJSON[T](text)
}
func decodeJSON[T any](text string) (T, error) {
	var result T
	if err := jsoncodec.UnmarshalExact([]byte(text), &result, jsonv2.RejectUnknownMembers(true)); err != nil {
		return *new(T), invalidJSONCause(err)
	}
	return result, nil
}

// MarshalJSON returns the stored JSON text as bytes, propagating Text errors.
func (v JSON[T]) MarshalJSON() ([]byte, error) {
	text, err := v.Text()
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

// UnmarshalJSON parses a bounded JSON document, replacing the receiver only on success.
func (v *JSON[T]) UnmarshalJSON(data []byte) error {
	if v == nil || len(data) == 0 || len(data) > JSONMaxBytes {
		return invalidJSON()
	}
	decoded, err := ParseJSON[T](string(data))
	if err != nil {
		return jsoncodec.MethodError(err)
	}
	*v = decoded
	return nil
}

func (JSON[T]) jsonContentType() reflect.Type      { return reflect.TypeFor[T]() }
func (Nullable[T]) jsonNullableType() reflect.Type { return reflect.TypeFor[T]() }
func (Optional[T]) jsonOptionalType() reflect.Type { return reflect.TypeFor[T]() }

func (v Nullable[T]) jsonInput() reflect.Value {
	if v.IsNull() {
		return reflect.Value{}
	}
	return reflect.ValueOf(v.value)
}
func (v Optional[T]) jsonInput() reflect.Value {
	if !v.IsSet() {
		return reflect.Value{}
	}
	return reflect.ValueOf(v.value)
}
