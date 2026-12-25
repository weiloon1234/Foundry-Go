// Package redactedjson finds credentials that JSON stores only as the redaction
// marker, such as secret.String, so that decoding cannot give them back.
package redactedjson

import (
	"reflect"

	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Marker is the JSON text that such a type writes instead of its content.
const Marker = `"` + secret.Redacted + `"`

// InType reports whether JSON of the type can hold a type that writes only the
// marker. It follows the fields that JSON encodes. The content of an interface
// shows only in a value.
func InType(typ reflect.Type) bool {
	seen := make(map[reflect.Type]bool)
	var visit func(reflect.Type) bool
	visit = func(typ reflect.Type) bool {
		if seen[typ] {
			return false
		}
		seen[typ] = true
		if typ.Kind() == reflect.Pointer {
			return visit(typ.Elem())
		}
		if encodes(typ) {
			return onlyMarker(typ)
		}
		switch typ.Kind() {
		case reflect.Struct:
			for _, index := range written(typ) {
				if visit(typ.FieldByIndex(index).Type) {
					return true
				}
			}
		case reflect.Slice:
			return visit(typ.Elem())
		case reflect.Array:
			return typ.Len() > 0 && visit(typ.Elem())
		case reflect.Map:
			return visit(typ.Key()) || visit(typ.Elem())
		}
		return false
	}
	return visit(typ)
}

// InValue reports whether the value holds, also in an interface, a type that
// writes only the marker. The input must be finite, as one that JSON has encoded is.
func InValue(input reflect.Value) bool {
	for input.Kind() == reflect.Pointer || input.Kind() == reflect.Interface {
		input = input.Elem()
	}
	if !input.IsValid() {
		return false
	}
	typ := input.Type()
	if wraps(typ) && input.IsZero() {
		return false
	}
	if encodes(typ) {
		return onlyMarker(typ)
	}
	switch typ.Kind() {
	case reflect.Struct:
		for _, index := range written(typ) {
			// An error means a nil embedded pointer, whose fields JSON leaves out.
			if field, err := input.FieldByIndexErr(index); err == nil && InValue(field) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range input.Len() {
			if InValue(input.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		for entries := input.MapRange(); entries.Next(); {
			if InValue(entries.Key()) || InValue(entries.Value()) {
				return true
			}
		}
	}
	return false
}

// wraps reports a type of package value. It encodes what it holds, and a zero one
// holds nothing.
func wraps(typ reflect.Type) bool {
	return typ.PkgPath() == reflect.TypeFor[value.Optional[string]]().PkgPath()
}

// encodes reports a type whose own method decides its JSON.
func encodes(typ reflect.Type) bool { return !wraps(typ) && jsonshape.HasEncoder(typ, true) }

// onlyMarker calls the encoder of the type. The marker does not depend on the
// value, so the zero value shows it.
func onlyMarker(typ reflect.Type) bool {
	data, err := jsoncodec.Marshal(reflect.New(typ).Interface())
	return err == nil && string(data) == Marker
}

// written returns the index paths of the fields that JSON writes for a struct. A
// field that an outer one of the same name hides is not among them. A declaration
// that Collect refuses has none, because value.NewJSON refuses it as well.
func written(typ reflect.Type) [][]int {
	var paths [][]int
	if wraps(typ) {
		for i := range typ.NumField() {
			paths = append(paths, []int{i})
		}
		return paths
	}
	properties, _ := jsonshape.Collect(typ, jsonshape.ReflectAdapter(nil))
	for _, property := range properties {
		paths = append(paths, property.Index)
	}
	return paths
}
