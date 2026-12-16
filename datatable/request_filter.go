package datatable

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// RequestFilterRegistration retains a named filter resolved in the operation's
// read-only snapshot after authorization and source construction.
//
// Example: datatable.DefineRequestFilter("state", label, codec, resolve)
type RequestFilterRegistration[S, A any] struct {
	metadata filterMetadataDeclaration
	prepare  func(Operator, []string) (requestCondition[S, A], error)
}

type requestCondition[S, A any] func(context.Context, database.Executor, A) (condition[S], error)

// DefineRequestFilter declares a rule that matches any supplied value. The
// resolver receives trusted authority and the operation's transaction; it must
// bound its reads and return a valid predicate in the table's scope.
// Negated operators include rows where the returned predicate is NULL.
//
// Example: datatable.DefineRequestFilter("state", label, codec, resolve)
func DefineRequestFilter[S, A, V any](name string, label i18n.MessageKey, codec foundryhttp.QueryCodec[V], resolve func(context.Context, database.Executor, A, []V) (expr.Predicate[S], error)) RequestFilterRegistration[S, A] {
	f := RequestFilterRegistration[S, A]{metadata: filterMetadataDeclaration{name: name, label: label}}
	scalar, err := foundryhttp.DescribePathCodec(codec)
	if err != nil || resolve == nil {
		f.metadata.err = invalid("request filter requires a described scalar codec and resolver")
		return f
	}
	operators := []Operator{Equal, In, NotEqual, NotIn}
	slices.Sort(operators)
	f.metadata.info = FilterInfo{Phase: WherePhase, Scalar: scalar, Operators: operators}
	f.metadata.hasBuilder = true
	f.prepare = func(op Operator, raw []string) (requestCondition[S, A], error) {
		if !slices.Contains(operators, op) {
			return nil, requestInvalid("filter operator is not declared")
		}
		if err := filterArity(op, len(raw)); err != nil {
			return nil, err
		}
		values := make([]V, len(raw))
		for i, text := range raw {
			value, err := codec.Parse(text)
			if err != nil {
				return nil, requestInvalid("filter scalar is invalid")
			}
			values[i] = value
		}
		return func(ctx context.Context, db database.Executor, authority A) (condition[S], error) {
			if err := ctx.Err(); err != nil {
				return condition[S]{}, err
			}
			p, err := resolve(ctx, db, authority, values)
			if err != nil {
				return condition[S]{}, err
			}
			core := expr.FoundryPredicate(p, sqlowner.Expressions())
			if core.Err != nil {
				return condition[S]{}, core.Err
			}
			if core.Node == nil {
				return condition[S]{}, invalid("request filter returned an undefined predicate")
			}
			c := requestMatch(p)
			if op == NotEqual || op == NotIn {
				c = c.complement()
			}
			return c, ctx.Err()
		}, nil
	}
	return f
}

// requestMatch keeps the resolver's predicate bare, so indexes stay usable, and
// normalizes UNKNOWN only in its negation.
func requestMatch[S any](p expr.Predicate[S]) condition[S] {
	c := rowCondition(p)
	c.complement = func() condition[S] {
		negated := rowCondition(requestTruth(p)).sqlNot()
		negated.complement = func() condition[S] { return requestMatch(p) }
		return negated
	}
	return c
}

// CASE normalizes UNKNOWN to false while preserving predicate provenance.
func requestTruth[S any](p expr.Predicate[S]) expr.Predicate[S] {
	boolean := func(v bool) ormcore.Expression {
		return ormcore.Expression{Node: querycore.ParameterNode{Kind: codec.TypeBoolean, Value: querycore.RetainLiteral(v)}, ReferenceFree: true}
	}
	yes, no := boolean(true), boolean(false)
	value := (ormcore.CaseBuilder{}).Append(expr.FoundryPredicate(p, sqlowner.Expressions()), yes).Finish(no)
	return expr.FoundryPredicateValue[S](ormcore.CompareExpressions(value, yes, querycore.Equal), sqlowner.Expressions())
}

func (d *tableDefinition[S, R, A]) prepareRequestCondition(filter Filter) (requestCondition[S, A], error) {
	if len(filter.Children) == 0 {
		if f, ok := d.requestFilters[filter.Column]; ok {
			return f.prepare(filter.Op, filter.Values)
		}
		c, err := d.buildFilter(filter)
		return func(context.Context, database.Executor, A) (condition[S], error) { return c, nil }, err
	}
	children := make([]requestCondition[S, A], len(filter.Children))
	for i, child := range filter.Children {
		var err error
		children[i], err = d.prepareRequestCondition(child)
		if err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, db database.Executor, authority A) (condition[S], error) {
		resolved := make([]condition[S], len(children))
		for i, child := range children {
			var err error
			resolved[i], err = child(ctx, db, authority)
			if err != nil {
				return condition[S]{}, err
			}
		}
		return combineConditions(filter.Op, resolved)
	}, nil
}
