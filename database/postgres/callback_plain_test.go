package postgres

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// callable returns the path of the first field through which a value of this type
// can call code that pgx does not own, or an empty string.
func callable(t reflect.Type, path string, seen map[reflect.Type]bool) string {
	switch t.Kind() {
	case reflect.Func, reflect.Interface, reflect.Chan, reflect.UnsafePointer:
		return path + " " + t.String()
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return callable(t.Elem(), path, seen)
	case reflect.Map:
		if found := callable(t.Key(), path, seen); found != "" {
			return found
		}
		return callable(t.Elem(), path, seen)
	case reflect.Struct:
		if t == reflect.TypeFor[pgtype.Type]() || t == reflect.TypeFor[pgtype.Map]() {
			return path + " " + t.String()
		}
		if seen[t] {
			return ""
		}
		seen[t] = true
		for i := range t.NumField() {
			if found := callable(t.Field(i).Type, path+"."+t.Field(i).Name, seen); found != "" {
				return found
			}
		}
	}
	return ""
}

// A plain conversion runs on the caller's goroutine, so that a codec which gains a
// function or another codec in a new version of pgx must lose that place.
func TestPlainCodecsCanCallNothingElse(t *testing.T) {
	types, plain, others := pgtype.NewMap(), 0, 0
	for oid := uint32(1); oid < 10_000; oid++ {
		typ, ok := types.TypeForOID(oid)
		if !ok {
			continue
		}
		codec := typ.Codec
		if text, ok := codec.(*pgtype.TextFormatOnlyCodec); ok {
			codec = text.Codec
		}
		found := callable(reflect.TypeOf(codec), reflect.TypeOf(codec).String(), map[reflect.Type]bool{})
		switch {
		case !scalarCodec(typ.Codec):
			others++
		case found != "":
			t.Errorf("%s converts on the caller's goroutine, but its codec holds %s", typ.Name, found)
		default:
			plain++
		}
	}
	// The counts show that the map was read and that both kinds exist.
	if plain < 30 || others < 30 {
		t.Fatalf("%d plain and %d other types", plain, others)
	}
	if found := callable(reflect.TypeFor[pgtype.JSONCodec](), "json", map[reflect.Type]bool{}); found == "" {
		t.Fatal("the functions of a document codec were not found")
	}
	if !scalarCodec(&pgtype.TextFormatOnlyCodec{Codec: pgtype.NumericCodec{}}) || scalarCodec(&pgtype.TextFormatOnlyCodec{Codec: &pgtype.JSONCodec{}}) {
		t.Fatal("a text-only codec has the kind of the codec that it wraps")
	}
}
