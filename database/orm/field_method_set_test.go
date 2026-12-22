package orm

import (
	"github.com/weiloon1234/Foundry-Go/value"
	"reflect"
	"testing"
)

func TestSharedFieldStorageHasNoCapabilityMethodSet(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[columnData[string]](), reflect.TypeFor[columnData[[]byte]](), reflect.TypeFor[columnData[value.Nullable[string]]]()} {
		if typ.NumMethod() != 0 || reflect.PointerTo(typ).NumMethod() != 0 {
			t.Fatalf("shared storage %v owns capability methods", typ)
		}
	}
}
