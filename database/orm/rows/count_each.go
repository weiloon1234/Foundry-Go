package rows

import (
	"context"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// Counter is one number of CountEach; CountWhere makes it.
// Example: []rows.Counter[Order]{rows.CountWhere(&board.Large, large)}.
type Counter[M any] struct {
	_    [0]*M
	core counterCore
}

type counterCore struct {
	into  *int64
	count ormcore.Expression
}

// CountWhere counts the rows of a CountEach query that match all predicates into the given
// number. Adapt a model condition with expr.ModelPredicate. Without a predicate it counts
// every row, and Go needs the model type: rows.CountWhere[Order](&board.All).
// Example: rows.CountWhere(&board.Large, expr.ModelPredicate(orm.Gt(Orders.TotalCents, 1000))).
func CountWhere[M any](into *int64, predicates ...expr.Predicate[M]) Counter[M] {
	count := expr.Filter(expr.Count[M](), predicates...)
	return Counter[M]{core: counterCore{into: into, count: expr.FoundrySelected(expr.AsSelected(count), sqlowner.Expressions())}}
}

// CountEach returns the number of rows of a query, as orm.Count does, and fills one more
// number for each CountWhere. It runs one statement: one round trip, and all numbers belong
// to the same moment. The filters, global scopes and soft-delete visibility of the query
// hold for every number, and its order has no effect. It does not save work in the database,
// which reads every row of the query, so put a condition that all numbers share into the
// query. A call without a counter and a query with Limit, Offset or With are refused before
// any SQL. After an error no number has changed.
// Example: total, err := rows.CountEach(ctx, db, Orders.Query(), rows.CountWhere(&large, over), rows.CountWhere(&paid, settled)).
func CountEach[M any](ctx context.Context, ex database.Executor, q orm.Query[M], counters ...Counter[M]) (int64, error) {
	if len(counters) == 0 {
		return 0, ormcore.Invalid("CountEach requires at least one CountWhere; use orm.Count for the number of all rows")
	}
	total := int64(0)
	cores := make([]counterCore, len(counters), len(counters)+1)
	for i, counter := range counters {
		cores[i] = counter.core
	}
	cores = append(cores, CountWhere[M](&total).core)
	err := countEach(ctx, ex, orm.FoundrySource(q, sqlowner.Metadata()), cores)
	return total, err
}

func countEach(ctx context.Context, ex database.Executor, source ormcore.Source, counters []counterCore) error {
	if source.Err != nil {
		return source.Err
	}
	node := source.Node
	if node.Limit.IsSet() || node.Offset != 0 {
		return ormcore.Invalid("CountEach counts every row of its query; remove Limit and Offset")
	}
	node.Orders = nil
	node.Selections = make([]querycore.SelectItem, len(counters))
	counts, destinations := make([]int64, len(counters)), make([]any, len(counters))
	var err error
	for i, counter := range counters {
		if counter.into == nil {
			return ormcore.Invalid("CountEach requires counters of CountWhere with a non-nil destination")
		}
		err = safeerror.Join("operation failed", err, counter.count.Err, ormcore.CheckReferenceSet(source, counter.count.Refs, counter.count.ReferenceFree))
		node.Selections[i] = querycore.SelectItem{Expression: counter.count.Node, Alias: "count_" + strconv.Itoa(i+1), Sensitive: counter.count.Sensitive}
		destinations[i] = &counts[i]
	}
	if err := ormcore.Read(ctx, ex, node, err, source.Checks, func(row database.Row) error { return row.Scan(destinations...) }); err != nil {
		return err
	}
	for i, counter := range counters {
		*counter.into = counts[i]
	}
	return nil
}
