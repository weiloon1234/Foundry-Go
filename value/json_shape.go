package value

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"sync"

	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
)

type jsonContent interface{ jsonContentType() reflect.Type }
type jsonNullable interface{ jsonNullableType() reflect.Type }
type jsonOptional interface{ jsonOptionalType() reflect.Type }
type jsonList interface{ jsonListElement() reflect.Type }

func isJSONDocument(v any) bool { _, ok := v.(jsonContent); return ok }

// maxJSONWrappers bounds the pointers and wrappers around one JSON value. Only a
// type that names itself has more.
const maxJSONWrappers = 64

// unwrapJSONShape removes the pointers and value wrappers around typ. done reports
// a null that one of them accepts.
func unwrapJSONShape(node any, typ reflect.Type) (_ reflect.Type, done bool, _ error) {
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
				return nil, false, invalidJSON()
			}
		case jsonContent:
			typ = wrapper.jsonContentType()
		default:
			return typ, false, nil
		}
	}
	return nil, false, invalidJSON()
}

// validateJSONShape checks a parsed node against typ. depth counts JSON levels.
func validateJSONShape(node any, typ reflect.Type, depth int) error {
	if depth > JSONMaxDepth {
		return invalidJSON()
	}
	typ, done, err := unwrapJSONShape(node, typ)
	if done || err != nil {
		return err
	}
	// A List has its own decoder but the shape of a slice that is never null.
	// A struct that embeds one only promotes the marker.
	if list, ok := reflect.Zero(typ).Interface().(jsonList); ok && typ.Kind() == reflect.Slice {
		if node == nil {
			return invalidJSON()
		}
		return validateJSONShape(node, reflect.SliceOf(list.jsonListElement()), depth)
	}
	if node == nil {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
			return nil
		default:
			return invalidJSON()
		}
	}
	if typ.Implements(reflect.TypeFor[json.Unmarshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]()) || typ.Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]()) {
		return nil
	}
	if typ.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		if _, ok := node.(string); !ok {
			return invalidJSON()
		}
		return nil
	}
	if typ == reflect.TypeFor[json.Number]() {
		if _, ok := node.(json.Number); !ok {
			return invalidJSON()
		}
		return nil
	}
	switch typ.Kind() {
	case reflect.Interface:
		return nil // An explicit dynamic payload; Decode uses json.Number.
	case reflect.Bool:
		if _, ok := node.(bool); !ok {
			return invalidJSON()
		}
	case reflect.String:
		if _, ok := node.(string); !ok {
			return invalidJSON()
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		if _, ok := node.(json.Number); !ok {
			return invalidJSON()
		}
	case reflect.Map:
		object, ok := node.(map[string]any)
		if !ok {
			return invalidJSON()
		}
		for _, child := range object {
			if err := validateJSONShape(child, typ.Elem(), depth+1); err != nil {
				return err
			}
		}
		for key := range object {
			if err := validateJSONMapKey(key, typ.Key()); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		if typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Uint8 {
			if _, ok := node.(string); ok {
				return nil
			}
		}
		array, ok := node.([]any)
		if !ok || (typ.Kind() == reflect.Array && len(array) != typ.Len()) {
			return invalidJSON()
		}
		for _, child := range array {
			if err := validateJSONShape(child, typ.Elem(), depth+1); err != nil {
				return err
			}
		}
	case reflect.Struct:
		object, ok := node.(map[string]any)
		if !ok {
			return invalidJSON()
		}
		fields, err := jsonFields(typ)
		if err != nil {
			return err
		}
		for key, child := range object {
			field, exists := fields[key]
			if !exists {
				return invalidJSON()
			}
			if field.quoted {
				if child == nil && field.typ.Kind() == reflect.Pointer {
					continue
				}
				quoted, ok := child.(string)
				if !ok {
					return invalidJSON()
				}
				_, inner, err := jsonwire.Parse([]byte(quoted))
				if err != nil || inner == nil {
					return invalidJSON()
				}
				if err := validateJSONShape(inner, field.typ, depth+1); err != nil {
					return err
				}
				continue // encoding/json also validates the concrete numeric range.
			}
			if err := validateJSONShape(child, field.typ, depth+1); err != nil {
				return err
			}
		}
		for key, field := range fields {
			if _, exists := object[key]; !exists && !field.optional {
				return invalidJSON()
			}
		}
	default:
		return invalidJSON()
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
