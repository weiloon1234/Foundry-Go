package jsoncodec

import (
	"reflect"
	"strings"
	"sync"

	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
)

var plainTypes sync.Map // reflect.Type -> bool; bounded by the program's types

// plainType reports that no value reachable from typ can select a custom
// marshal method, so the per-value hook would decline every value. It answers
// false whenever unsure: interfaces, recursion, unusual map keys or tags.
func plainType(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	if cached, ok := plainTypes.Load(typ); ok {
		return cached.(bool)
	}
	plain := inspectPlain(typ, make(map[reflect.Type]bool))
	plainTypes.Store(typ, plain)
	return plain
}

func inspectPlain(typ reflect.Type, ancestors map[reflect.Type]bool) bool {
	if ancestors[typ] || jsonshape.HasEncoder(typ, true) {
		return false
	}
	ancestors[typ] = true
	defer delete(ancestors, typ)
	switch typ.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return inspectPlain(typ.Elem(), ancestors)
	case reflect.Map:
		switch typ.Key().Kind() {
		case reflect.String,
			reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return !jsonshape.HasEncoder(typ.Key(), true) && inspectPlain(typ.Elem(), ancestors)
		}
		return false
	case reflect.Struct:
		for i := range typ.NumField() {
			field := typ.Field(i)
			tag := field.Tag.Get("json")
			if tag == "-" || !field.IsExported() && !field.Anonymous {
				continue
			}
			_, options, _ := strings.Cut(tag, ",")
			for option := range strings.SplitSeq(options, ",") {
				switch option {
				case "", "omitempty", "omitzero", "string":
				default:
					return false
				}
			}
			if !inspectPlain(field.Type, ancestors) {
				return false
			}
		}
		return true
	}
	return false
}
