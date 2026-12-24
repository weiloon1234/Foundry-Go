package jsoncodec

import (
	"reflect"
	"strings"
	"sync"

	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
)

// ownTypes are the value types, besides those with a scalar format, whose JSON,
// text and IsZero methods run code of the framework or of the standard library
// only. Such a method cannot end its goroutine (runtime.Goexit), so it needs none
// of its own. A wrapper passes the value that it holds to this package again,
// which contains that value's methods.
//
// A type belongs here after a review of its methods. One that is missing works
// as well: its methods run as those of an application do.
var ownTypes = map[ownName]bool{
	{"encoding/json/jsontext", "Value"}: true,

	{module + "auth/session", "ID"}:        true,
	{module + "auth/token", "ID"}:          true,
	{module + "decimal/money", "Currency"}: true,
	{module + "decimal/money", "Money"}:    true,
	{module + "email", "Address"}:          true,
	{module + "model", "ID"}:               true,
	{module + "model", "Identity"}:         true,
	{module + "storage", "ObjectKey"}:      true,
	{module + "value", "JSON"}:             true,
	{module + "value", "List"}:             true,
	{module + "value", "Nullable"}:         true,
	{module + "value", "Optional"}:         true,
}

// ownName is the package path and the name, without type arguments, of a type.
type ownName struct{ path, name string }

// module is the import path of the framework with a slash behind it.
var module = strings.TrimSuffix(reflect.TypeFor[ownName]().PkgPath(), "internal/jsoncodec")

var ownCache sync.Map // reflect.Type -> bool; bounded by the program's types

// Own reports that no JSON, text or IsZero method of typ can run code of an
// application. It compares the declaration, so a type of an application that
// embeds one of these types, and with it the methods, is not one of them.
func Own(typ reflect.Type) bool {
	if cached, ok := ownCache.Load(typ); ok {
		return cached.(bool)
	}
	name, _, _ := strings.Cut(typ.Name(), "[")
	own := ownTypes[ownName{typ.PkgPath(), name}] || jsonshape.ScalarFormat(typ.PkgPath(), name) != ""
	ownCache.Store(typ, own)
	return own
}
