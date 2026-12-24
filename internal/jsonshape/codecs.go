package jsonshape

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
)

var encoders = [...]reflect.Type{
	reflect.TypeFor[json.Marshaler](), reflect.TypeFor[jsonv2.MarshalerTo](),
	reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextAppender](),
}
var decoders = [...]reflect.Type{
	reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[jsonv2.UnmarshalerFrom](),
	reflect.TypeFor[encoding.TextUnmarshaler](),
}

// HasEncoder detects supported JSON/text encoders without invoking them.
func HasEncoder(typ reflect.Type, addressable bool) bool {
	return hasCodec(typ, addressable, encoders[:])
}

// HasDecoder detects supported JSON/text decoders without invoking them.
func HasDecoder(typ reflect.Type, addressable bool) bool {
	return hasCodec(typ, addressable, decoders[:])
}

func hasCodec(typ reflect.Type, addressable bool, codecs []reflect.Type) bool {
	if typ == nil {
		return false
	}
	for _, codec := range codecs {
		if typ.Implements(codec) || (addressable && reflect.PointerTo(typ).Implements(codec)) {
			return true
		}
	}
	return false
}

// NeedsAddress reports an encoder that only the pointer to typ has. Whether
// encoding/json calls such a method depends on where the value lives.
func NeedsAddress(typ reflect.Type) bool {
	for _, codec := range encoders {
		if !typ.Implements(codec) && reflect.PointerTo(typ).Implements(codec) {
			return true
		}
	}
	return false
}

// Streams reports a method that reads or writes with the coder of its caller.
func Streams(typ reflect.Type) bool {
	pointer := reflect.PointerTo(typ)
	return pointer.Implements(reflect.TypeFor[jsonv2.MarshalerTo]()) || pointer.Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]())
}
