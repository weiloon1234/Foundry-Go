package orm

import (
	"context"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlvalue"
)

// FindMany selects the models whose primary keys are in keys and returns them by
// requested key, with the same visibility as Find: global scopes and soft
// deletion apply, so a missing or hidden key is simply absent from the map.
// Repeated keys are read once. Give each key in the form the database returns it: a
// key it only treats as equal, such as another letter case, is refused, or left out
// of the map when the returned form was requested too. Keys are read in batches of
// DefaultRelationLimits().BatchSize, one statement each, and an empty slice runs
// none; use a transaction when the batches must see one snapshot. A failure
// returns no map. FindManyFrom takes a query, for example to include deleted models.
// Example: orm.FindMany(ctx, db, Orders.Table, ids).
func FindMany[M any, K comparable](ctx context.Context, ex database.Executor, t Table[M, K], keys []K) (map[K]M, error) {
	return FindManyFrom(ctx, ex, t.Query(), t.Key(), keys)
}

// FindManyFrom is FindMany within the query's visibility, filters and eager loading: a
// key whose row the query does not select is absent from the map. A map has no order, and
// a limit would make an existing key look absent, so OrderBy, Limit and Offset are refused.
// Example: orm.FindManyFrom(ctx, db, Orders.Query().WithTrashed(), Orders.Key(), ids).
func FindManyFrom[M any, K comparable](ctx context.Context, ex database.Executor, q Query[M], key Key[M, K], keys []K) (map[K]M, error) {
	if err := executionContext(ctx, ex); err != nil {
		return nil, err
	}
	if err := validateQuery(q.state); err != nil {
		return nil, err
	}
	if columnCoreOf(key.stored) == nil || columnCoreOf(key.stored) != q.state.table.primary {
		return nil, invalid("batch lookup requires this table's primary key")
	}
	if len(q.state.ast.Orders) != 0 || q.state.ast.Limit.IsSet() || q.state.ast.Offset != 0 {
		return nil, invalid("batch lookup returns a map of all rows found; remove OrderBy, Limit and Offset")
	}
	found := make(map[K]M, len(keys))
	if len(keys) == 0 {
		return found, nil
	}
	batch := DefaultRelationLimits().BatchSize
	// Rows are matched to requested keys by database equality, because a key
	// codec may decode a stored value into a different Go value than the request.
	requested := make(map[sqlvalue.Value][]K, len(keys))
	seen := make(map[K]bool, len(keys))
	unique := make([]K, 0, len(keys))
	for i, k := range keys {
		if i%batch == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		raw, err := key.stored.bind(k)
		if err != nil {
			return nil, err
		}
		identity, err := querycore.RecordEqualityKey(key.stored.core.kind, raw)
		if err != nil {
			return nil, err
		}
		if len(requested[identity]) == 0 {
			unique = append(unique, k)
		}
		requested[identity] = append(requested[identity], k)
	}
	for start := 0; start < len(unique); start += batch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		items, err := all[M](ctx, ex, q.Where(In(key, unique[start:min(start+batch, len(unique))]...)).state)
		if err != nil {
			return nil, err
		}
		for i := range items {
			_, identity, present, err := readRelationKey(key.stored, unsafe.Pointer(&items[i]))
			if err != nil {
				return nil, err
			}
			wanted := requested[identity]
			if !present || len(wanted) == 0 {
				return nil, invalid("found row key does not match requested keys; check key equality semantics")
			}
			for _, k := range wanted {
				found[k] = items[i]
			}
		}
	}
	return found, nil
}
