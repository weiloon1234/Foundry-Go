// Package nilvalue tests whether a dependency is missing.
package nilvalue

import "reflect"

// Is reports a nil interface and an interface that holds a nil channel,
// function, map, pointer or slice.
func Is(v any) bool {
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return false
}
