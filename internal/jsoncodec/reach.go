package jsoncodec

import (
	"reflect"
	"strings"
	"sync"

	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
)

// reach tells what native JSON can meet while it encodes or decodes a value of
// one type. It follows from the type alone.
type reach struct {
	// unknown reports something that only the value shows or that is unusual: an
	// interface, a streaming method of an application, an uncommon map key or tag.
	unknown bool
	// codecs reports a JSON or text method. Without one the hook has no work.
	codecs bool
	// calls is the number of calls of such methods that are not Own, up to many.
	calls int
	// omission reports an IsZero method that is not Own on a field with omitzero.
	// Native JSON calls it without the hook.
	omission bool
	// placed reports a method that only the pointer has. The hook must then know
	// where the value lives.
	placed bool
	// names reports map keys that are strings without a method. With a hook on
	// them, native JSON sorts those that are invalid UTF-8 differently.
	names bool
	// recursive reports a type that contains itself.
	recursive bool
}

// many stands for any larger number, such as one call for each element of a list.
const many = 100

// apart reports that the operation has a goroutine of its own, on which it then
// calls methods of an application directly. Such an operation has to grow the
// small stack of a new goroutine, so that a few methods are cheaper on a
// goroutine each. Only the hook can give them one.
func (r reach) apart() bool { return r.unknown || r.omission || r.calls > 4 }

func (r *reach) add(other reach) {
	r.unknown = r.unknown || other.unknown
	r.codecs = r.codecs || other.codecs
	r.calls = min(r.calls+other.calls, many)
	r.omission = r.omission || other.omission
	r.placed = r.placed || other.placed
	r.names = r.names || other.names
	r.recursive = r.recursive || other.recursive
}

// repeat adds what each of n elements meets.
func (r *reach) repeat(n int, element reach) {
	if n > 0 && element.calls > 0 {
		element.calls = min(element.calls*min(n, many), many)
	}
	r.add(element)
}

// Both hold reflect.Type -> reach and are bounded by the program's types.
var encodeReaches, decodeReaches sync.Map

func encodeReach(typ reflect.Type) reach { return cachedReach(&encodeReaches, typ, true) }
func decodeReach(typ reflect.Type) reach { return cachedReach(&decodeReaches, typ, false) }

func cachedReach(cache *sync.Map, typ reflect.Type, encode bool) reach {
	if typ == nil {
		return reach{unknown: true}
	}
	if cached, ok := cache.Load(typ); ok {
		return cached.(reach)
	}
	found := reachWalk{encode: encode, steps: make(map[reachStep]reach)}.inspect(typ)
	if found.recursive && found.calls > 0 {
		found.calls = many
	}
	cache.Store(typ, found)
	return found
}

type reachWalk struct {
	encode bool
	steps  map[reachStep]reach
}

// reachStep is one type that a walk inspects.
type reachStep struct {
	typ reflect.Type
	// embedded limits the step to the fields of an embedded struct.
	embedded bool
}

// once inspects each step once. Types that refer to each other, as those of a
// domain model do, have far too many paths between them to follow each.
func (w reachWalk) once(step reachStep, inspect func(reflect.Type) reach) reach {
	found, known := w.steps[step]
	if !known {
		w.steps[step] = reach{recursive: true} // The step that is under way adds the rest.
		found = inspect(step.typ)
		w.steps[step] = found
	}
	return found
}

func (w reachWalk) inspect(typ reflect.Type) reach {
	return w.once(reachStep{typ: typ}, w.value)
}

func (w reachWalk) value(typ reflect.Type) reach {
	switch {
	case typ.Kind() == reflect.Pointer:
		return w.inspect(typ.Elem())
	case typ.Kind() == reflect.Interface:
		return reach{unknown: true} // The value can have more methods than the interface.
	case !w.hasCodec(typ):
		return w.content(typ)
	}
	found := w.codec(typ)
	if w.encode && !found.unknown && jsonshape.Streams(typ) {
		// A List encodes its elements with the hook of this operation.
		found.repeat(many, w.inspect(typ.Elem()))
	}
	if found.placed {
		// Native JSON encodes the content of a value without an address.
		found.add(w.content(typ))
	}
	return found
}

func (w reachWalk) content(typ reflect.Type) reach {
	switch typ.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return reach{}
	case reflect.Slice, reflect.Map, reflect.Array:
		var found reach
		size := many
		if typ.Kind() == reflect.Array {
			size = typ.Len()
		}
		if typ.Kind() == reflect.Map {
			found.repeat(size, w.key(typ.Key()))
		}
		found.repeat(size, w.inspect(typ.Elem()))
		return found
	case reflect.Struct:
		return w.fields(typ)
	}
	return reach{unknown: true}
}

func (w reachWalk) hasCodec(typ reflect.Type) bool {
	if w.encode {
		return jsonshape.HasEncoder(typ, true)
	}
	return jsonshape.HasDecoder(typ, true)
}

func (w reachWalk) codec(typ reflect.Type) reach {
	found := reach{codecs: true, placed: w.encode && jsonshape.NeedsAddress(typ)}
	if !Own(typ) {
		found.calls = 1
		// Its body can encode or decode any other value with the hook.
		found.unknown = jsonshape.Streams(typ)
	}
	return found
}

func (w reachWalk) key(typ reflect.Type) reach {
	if typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Interface {
		return reach{unknown: true}
	}
	if w.hasCodec(typ) {
		return w.codec(typ)
	}
	switch typ.Kind() {
	case reflect.String:
		return reach{names: w.encode}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return reach{}
	}
	return reach{unknown: true}
}

func (w reachWalk) fields(typ reflect.Type) reach {
	var found reach
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" || !field.IsExported() && !field.Anonymous {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		for option := range strings.SplitSeq(options, ",") {
			switch option {
			case "", "omitempty", "string":
			case "omitzero":
				found.omission = found.omission || w.encode && foreignZero(field.Type)
			default:
				return reach{unknown: true}
			}
		}
		if base := pointee(field.Type); field.Anonymous && name == "" && base.Kind() == reflect.Struct {
			// Native JSON takes the fields of an embedded struct and never its methods.
			found.add(w.once(reachStep{base, true}, w.fields))
			continue
		}
		found.add(w.inspect(field.Type))
	}
	return found
}

func pointee(typ reflect.Type) reflect.Type {
	if typ.Kind() == reflect.Pointer {
		return typ.Elem()
	}
	return typ
}

// foreignZero reports that omitzero calls an IsZero method that is not Own.
func foreignZero(typ reflect.Type) bool {
	zeroer := reflect.TypeFor[interface{ IsZero() bool }]()
	if !typ.Implements(zeroer) && !reflect.PointerTo(typ).Implements(zeroer) {
		return false
	}
	return !Own(pointee(typ))
}
