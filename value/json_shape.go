package value

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"strconv"
	"sync"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type jsonContent interface{ jsonContentType() reflect.Type }
type jsonNullable interface{ jsonNullableType() reflect.Type }
type jsonOptional interface{ jsonOptionalType() reflect.Type }
type jsonList interface{ jsonListElement() reflect.Type }

func isJSONDocument(v any) bool { _, ok := v.(jsonContent); return ok }

// maxJSONWrappers bounds the pointers and wrappers around one JSON value. Only a
// type that names itself has more.
const maxJSONWrappers = 64

// jsonMismatch tells where a document differs from its Go type. It holds only names that
// the Go type declares, never a key or a value of the document: [] stands for any array
// element and {} for any map value.
type jsonMismatch struct {
	path, reason string
	// cause is the failure of an application's own map key codec.
	cause error
}

func mismatch(reason string) *jsonMismatch { return &jsonMismatch{reason: reason} }

// in adds the step that leads to the value with the mismatch.
func (m *jsonMismatch) in(step string) *jsonMismatch {
	if m != nil {
		m.path = step + m.path
	}
	return m
}

// first keeps one of two mismatches of a document independently of the map order.
func (m *jsonMismatch) first(other *jsonMismatch) *jsonMismatch {
	if m == nil || other != nil && (other.path < m.path || other.path == m.path && other.reason < m.reason) {
		return other
	}
	return m
}

func (m *jsonMismatch) failure() error {
	return safeerror.WrapFault(fault.Invalid, invalidJSONText+": $"+m.path+": "+m.reason, m.cause)
}

// unwrapJSONShape removes the pointers and value wrappers around typ. done reports
// a null that one of them accepts.
func unwrapJSONShape(node any, typ reflect.Type) (_ reflect.Type, done bool, _ *jsonMismatch) {
	// One more step than wrappers looks at the type inside the last one.
	for range maxJSONWrappers + 1 {
		// Unwrap pointers before inspecting value-receiver markers: their promoted
		// methods cannot be called on reflect.Zero's nil pointer.
		if typ.Kind() == reflect.Pointer {
			if node == nil {
				return nil, true, nil
			}
			typ = typ.Elem()
			continue
		}
		switch wrapper := reflect.Zero(typ).Interface().(type) {
		case jsonNullable:
			if node == nil {
				return nil, true, nil
			}
			typ = wrapper.jsonNullableType()
		case jsonOptional:
			typ = wrapper.jsonOptionalType()
			if inner := reflect.Zero(typ).Interface(); node == nil && !isNullable(inner) && !isJSONDocument(inner) {
				return nil, false, mismatch(unexpectedNull)
			}
		case jsonContent:
			typ = wrapper.jsonContentType()
		default:
			return typ, false, nil
		}
	}
	return nil, false, mismatch(unsupportedType)
}

const (
	unexpectedNull  = "null is not allowed"
	unsupportedType = "the Go type cannot hold typed JSON"
)

// validateJSONShape checks a parsed node against typ. depth counts JSON levels.
func validateJSONShape(node any, typ reflect.Type, depth int) *jsonMismatch {
	if depth > JSONMaxDepth {
		return mismatch("nested too deeply")
	}
	typ, done, failure := unwrapJSONShape(node, typ)
	if done || failure != nil {
		return failure
	}
	// A List has its own decoder but the shape of a slice that is never null.
	// A struct that embeds one only promotes the marker.
	if list, ok := reflect.Zero(typ).Interface().(jsonList); ok && typ.Kind() == reflect.Slice {
		if node == nil {
			return mismatch(unexpectedNull)
		}
		return validateJSONShape(node, reflect.SliceOf(list.jsonListElement()), depth)
	}
	if node == nil {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
			return nil
		default:
			return mismatch(unexpectedNull)
		}
	}
	if typ.Implements(reflect.TypeFor[json.Unmarshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]()) || typ.Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]()) {
		return nil
	}
	if typ.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return expectJSON[string](node, "a string")
	}
	if typ == reflect.TypeFor[json.Number]() {
		return expectJSON[json.Number](node, "a number")
	}
	switch typ.Kind() {
	case reflect.Interface:
		return nil // An explicit dynamic payload; Decode uses json.Number.
	case reflect.Bool:
		return expectJSON[bool](node, "true or false")
	case reflect.String:
		return expectJSON[string](node, "a string")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return expectJSON[json.Number](node, "a number")
	case reflect.Map:
		object, ok := node.(map[string]any)
		if !ok {
			return mismatch("expected an object")
		}
		var failure *jsonMismatch
		for _, child := range object {
			failure = failure.first(validateJSONShape(child, typ.Elem(), depth+1).in("{}"))
		}
		if failure != nil {
			return failure
		}
		for key := range object {
			if err := validateJSONMapKey(key, typ.Key()); err != nil {
				return &jsonMismatch{reason: "a key does not fit the map key type", cause: err}
			}
		}
	case reflect.Slice, reflect.Array:
		if typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Uint8 {
			if _, ok := node.(string); ok {
				return nil
			}
		}
		array, ok := node.([]any)
		if !ok {
			return mismatch("expected an array")
		}
		if typ.Kind() == reflect.Array && len(array) != typ.Len() {
			return mismatch("expected an array of " + strconv.Itoa(typ.Len()) + " elements")
		}
		for _, child := range array {
			if failure := validateJSONShape(child, typ.Elem(), depth+1); failure != nil {
				return failure.in("[]")
			}
		}
	case reflect.Struct:
		object, ok := node.(map[string]any)
		if !ok {
			return mismatch("expected an object")
		}
		fields, err := jsonFields(typ)
		if err != nil {
			return mismatch(unsupportedType)
		}
		var failure *jsonMismatch
		for key, child := range object {
			field, exists := fields[key]
			if !exists {
				return mismatch("the object has a member that the Go type does not declare")
			}
			if field.quoted {
				if child == nil && field.typ.Kind() == reflect.Pointer {
					continue
				}
				if quoted, ok := child.(string); !ok {
					child = nil
				} else if _, child, err = jsonwire.Parse([]byte(quoted)); err != nil {
					child = nil
				}
				if child == nil {
					failure = failure.first(mismatch("expected a value inside a string").in("." + key))
					continue
				}
				// encoding/json also validates the concrete numeric range.
			}
			failure = failure.first(validateJSONShape(child, field.typ, depth+1).in("." + key))
		}
		for key, field := range fields {
			if _, exists := object[key]; !exists && !field.optional {
				failure = failure.first(mismatch("the required member is missing").in("." + key))
			}
		}
		return failure
	default:
		return mismatch(unsupportedType)
	}
	return nil
}

func expectJSON[T any](node any, expected string) *jsonMismatch {
	if _, ok := node.(T); !ok {
		return mismatch("expected " + expected)
	}
	return nil
}

type jsonField struct {
	typ              reflect.Type
	optional, quoted bool
	index            []int
	// omit is the declaring field's parsed omission options, for encoding inspection.
	omit []jsonOmission
}
type jsonFieldResult struct {
	fields map[string]jsonField
	err    error
}

var jsonFieldCache sync.Map // reflect.Type -> immutable jsonFieldResult

func jsonFields(typ reflect.Type) (map[string]jsonField, error) {
	if cached, ok := jsonFieldCache.Load(typ); ok {
		result := cached.(jsonFieldResult)
		return result.fields, result.err
	}
	fields, err := collectJSONFields(typ)
	result, _ := jsonFieldCache.LoadOrStore(typ, jsonFieldResult{fields, err})
	cached := result.(jsonFieldResult)
	return cached.fields, cached.err
}

// Runtime and source generation use one field/tag promotion algorithm.
func collectJSONFields(typ reflect.Type) (map[string]jsonField, error) {
	properties, err := jsonshape.Collect(typ, jsonshape.ReflectAdapter(func(t reflect.Type) bool { _, ok := reflect.Zero(t).Interface().(jsonOptional); return ok }))
	if err != nil {
		return nil, invalidJSON()
	}
	fields := make(map[string]jsonField, len(properties))
	for _, p := range properties {
		fields[p.Name] = jsonField{typ: p.Type, optional: p.Optional, quoted: p.Quoted, index: p.Index, omit: jsonOmissions(typ.FieldByIndex(p.Index).Tag.Get("json"))}
	}
	return fields, nil
}
