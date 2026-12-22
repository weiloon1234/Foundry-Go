package orm

import (
	"reflect"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// FoundryStoredReader is the framework adapters' bridge that reads a required
// column's stored field from a model of table, without getters or I/O. It refuses
// a column of another declaration.
func FoundryStoredReader[M any, K comparable, V, I, P any, Kind RequiredColumnKind, R ColumnRole](table Table[M, K], column ColumnHandle[M, V, I, P, Kind, R], seal sqlowner.MetadataSeal) (func(M) V, error) {
	if !seal.Valid() {
		return nil, invalid("invalid SQL owner capability")
	}
	if err := tableError(table.core); err != nil {
		return nil, err
	}
	core := columnCoreOf(column.stored)
	if core == nil || core.owner != table.core || core.metadata.Nullable || core.stored != reflect.TypeFor[V]() {
		return nil, invalid("stored field reads require a required column of this table")
	}
	offset := core.offset
	return func(model M) V { return *(*V)(unsafe.Add(unsafe.Pointer(&model), offset)) }, nil
}
