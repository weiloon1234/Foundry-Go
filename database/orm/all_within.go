package orm

import (
	"context"
	"math"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// ErrRowLimit means more rows matched an AllWithin query than its maximum.
// Example: errors.Is(err, orm.ErrRowLimit).
var ErrRowLimit = safeerror.New("query row limit exceeded")

// AllWithin is All for a result that must not exceed maxRows, which is at least
// one. It reads at most maxRows+1 rows and, when more match, returns ErrRowLimit
// and no models instead of truncating; eager relations are then not loaded. A
// smaller Limit already on the query is kept.
// Example: orm.AllWithin(ctx, db, Orders.Query(), 1000).
func AllWithin[M any](ctx context.Context, ex database.Executor, q Query[M], maxRows int) ([]M, error) {
	if maxRows < 1 {
		return nil, invalid("row limit must be at least one")
	}
	probe := maxRows
	if probe < math.MaxInt {
		probe++
	}
	state := q.state
	if limit, set := state.ast.Limit.Get(); !set || limit > probe {
		state.ast.Limit = value.Set(probe)
	}
	items, err := allRows[M](ctx, ex, state)
	if err != nil {
		return nil, err
	}
	if len(items) > maxRows {
		return nil, safeerror.WrapFailure(fault.Invalid, "query result exceeds its row limit", ErrRowLimit)
	}
	if err := loadPlans(ctx, ex, unsafe.Pointer(unsafe.SliceData(items)), len(items), state.relations); err != nil {
		return nil, err
	}
	return items, nil
}
