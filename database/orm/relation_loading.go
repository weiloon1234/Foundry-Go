package orm

import (
	"context"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlvalue"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Constructors compile the typed bridge once; importers carry thin plans. All
// target batches are collected before nested branches run over the whole set.
func relationLoader[M, N any, K comparable](local *columnData[K], foreign *columnData[K], assign func(*M, []N) error) func(context.Context, database.Executor, *relationPlan, unsafe.Pointer, int, *relationBudget, int, bool) error {
	return func(ctx context.Context, ex database.Executor, p *relationPlan, base unsafe.Pointer, count int, budget *relationBudget, depth int, missing bool) error {
		parents := unsafe.Slice((*M)(base), count)
		positions, unique, seen, err := querycore.RelationKeys(ctx, count, budget.limits.BatchSize, func(i int) (K, sqlvalue.Value, bool, error) {
			if missing && p.loaded(unsafe.Pointer(&parents[i])) {
				return *new(K), sqlvalue.Value{}, false, nil
			}
			if matches, err := p.morph.matches(unsafe.Pointer(&parents[i])); err != nil || !matches {
				return *new(K), sqlvalue.Value{}, false, err
			}
			return readRelationKey(local, unsafe.Pointer(&parents[i]))
		})
		if err != nil {
			return err
		}
		target, err := relationTargetState(p, ctx)
		if err != nil {
			return err
		}
		target.relations = nil
		var owners []sqlvalue.Value
		var rows []N
		var requested []sqlvalue.Value
		if p.perParentLimit != 0 {
			if requested, err = limitedRelationKeys(local, unique, seen); err != nil {
				return err
			}
		}
		err = querycore.FetchRelationBatches(len(unique), budget.limits.BatchSize, &budget.remaining, func(start, end, limit int) (int, error) {
			if p.join == nil && p.perParentLimit == 0 {
				q := where(target, []Predicate[N]{comparison[N](foreign, querycore.In, unique[start:end], false)})
				q.ast.Limit = value.Set(limit)
				batch, err := allRows[N](ctx, ex, q)
				if err != nil {
					return 0, err
				}
				rows = append(rows, batch...)
				return len(batch), nil
			}
			node, err := relationSelect(p, ctx)
			if err != nil {
				return 0, err
			}
			key := p.foreign
			membership := querycore.PredicateNode(comparison[N](foreign, querycore.In, unique[start:end], false).expression)
			if p.join != nil {
				key = querycore.FieldRef{Table: querycore.RelationHopAlias, Column: p.join.first.Column}
				membership = querycore.Requalify(membership, querycore.RelationHopAlias)
			}
			node.Selections = append(node.Selections, querycore.SelectItem{Expression: key, Alias: "foundry_parent_key"})
			if p.perParentLimit != 0 {
				node, err = querycore.LimitRelationSelect(node, membership.(querycore.Comparison), p.perParentLimit, limit)
				if err != nil {
					return 0, err
				}
			} else {
				node.Predicates = append(node.Predicates, membership)
				node.Limit = value.Set(limit)
			}
			n := len(p.target.columns)
			total := n + 1
			if p.perParentLimit != 0 {
				total += 2
			}
			fetched := 0
			batch := retrievalBatch{table: p.target, start: len(rows)}
			err = ormcore.ReadComplete(ctx, ex, node, nil, nil, func(row database.Row) error {
				var item N
				var key K
				if err := hydrate(p.target, ormcore.RelationRow{Row: row, Count: n, Total: total}, unsafe.Pointer(&item)); err != nil {
					return err
				}
				if err := (ormcore.RelationRow{Row: row, Start: n, Count: 1, Total: total}).Scan(foreign.scanValue(&key)); err != nil {
					return err
				}
				raw, err := foreign.bind(key)
				if err != nil {
					return err
				}
				identity, err := querycore.RecordEqualityKey(foreign.core.kind, raw)
				if err != nil {
					return err
				}
				if p.perParentLimit != 0 {
					var position, members int64
					if err := (ormcore.RelationRow{Row: row, Start: n + 1, Count: 2, Total: total}).Scan(&position, &members); err != nil {
						return err
					}
					if members != 1 || position < 1 || position > int64(end-start) || identity != requested[start+int(position)-1] {
						return invalid("related row key does not match requested keys; check key equality semantics")
					}
				}
				rows = append(rows, item)
				batch.capture(unsafe.Pointer(unsafe.SliceData(rows)), len(rows))
				owners = append(owners, identity)
				fetched++
				return nil
			}, readBatches(ex, &batch))
			return fetched, err
		})
		if err != nil {
			return err
		}
		if err := loadPlansAt(ctx, ex, unsafe.Pointer(unsafe.SliceData(rows)), len(rows), p.query.relations, budget, depth, false); err != nil {
			return err
		}
		var groups map[sqlvalue.Value][]N
		if p.join == nil {
			groups, err = querycore.GroupRelationRows(rows, seen, func(row N) (sqlvalue.Value, bool, error) {
				_, identity, present, err := readRelationKey(foreign, unsafe.Pointer(&row))
				return identity, present, err
			})
		} else {
			groups = make(map[sqlvalue.Value][]N, len(unique))
			for i, key := range owners {
				if !seen[key] {
					return invalid("related row key does not match requested keys; check key equality semantics")
				}
				groups[key] = append(groups[key], rows[i])
			}
		}
		if err != nil {
			return err
		}
		for i, position := range positions {
			if missing && p.loaded(unsafe.Pointer(&parents[i])) {
				continue
			}
			key, _ := position.Get()
			group := groups[key]
			if p.singular && len(group) > 1 {
				return querycore.DatabaseFailure("singular relation cardinality", database.TooManyRows)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := querycore.ConsumeRelationBudget(&budget.attachments, len(group), true); err != nil {
				return err
			}
			if err := assign(&parents[i], group); err != nil {
				return err
			}
		}
		return nil
	}
}

// limitedRelationKeys returns each requested key's identity. A codec that rewrites
// a key while decoding would make two parents ask for the same rows, so every
// identity must be one a parent holds and appear once.
func limitedRelationKeys[K any](local *columnData[K], unique []K, seen map[sqlvalue.Value]bool) ([]sqlvalue.Value, error) {
	requested := make([]sqlvalue.Value, len(unique))
	used := make(map[sqlvalue.Value]bool, len(unique))
	for i, key := range unique {
		raw, err := local.bind(key)
		if err != nil {
			return nil, err
		}
		identity, err := querycore.RecordEqualityKey(local.core.kind, raw)
		if err != nil {
			return nil, err
		}
		if !seen[identity] || used[identity] {
			return nil, invalid("related row key does not match requested keys; check key equality semantics")
		}
		requested[i], used[identity] = identity, true
	}
	return requested, nil
}
func readRelationKey[V any](column *columnData[V], base unsafe.Pointer) (V, sqlvalue.Value, bool, error) {
	raw, err := column.core.get(base)
	if err != nil || raw == nil {
		return *new(V), sqlvalue.Value{}, false, err
	}
	v, err := column.decode(raw)
	if err != nil {
		return v, sqlvalue.Value{}, false, err
	}
	identity, err := querycore.RecordEqualityKey(column.core.kind, raw)
	return v, identity, true, err
}
