package ormcore

import (
	"reflect"

	"github.com/weiloon1234/Foundry-Go/internal/querycore"
)

// ModelMapping retains both declaration ownership and the exact stored value type.
type ModelMapping struct {
	// Destination is the reference of the destination column; its Owner must be the written table.
	Destination Reference
	// Field is the destination column, which must be declared by the written table.
	Field querycore.FieldRef
	// Stored is the Go type of the mapped value; it must equal the type of the destination field.
	Stored reflect.Type
	// Value is the source row expression; it may read only the declarations of the write's source.
	Value Expression
	// NullableKey marks a match key that can be NULL, as from an outer join; NULL matches no row. Such a
	// mapping is refused as an assignment.
	NullableKey bool
	// Err is the deferred declaration error of the destination column.
	Err error
}
