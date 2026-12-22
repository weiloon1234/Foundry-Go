package datatable

import (
	"context"
	"slices"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// RequestFilterRegistration retains a named filter resolved in the operation's
// read-only snapshot after authorization and source construction.
//
// Example: datatable.DefineRequestFilter("state", label, codec, resolve)
type RequestFilterRegistration[S, A any] struct {
	metadata filterMetadataDeclaration
	prepare  func(Operator, []string) (func(context.Context, database.Executor, A) (condition[S], error), error)
}

// requestCondition resolves one client filter. The path locates that filter's
// request in the HTTP input.
type requestCondition[S, A any] func(context.Context, database.Executor, A, []string) (condition[S], error)

// FilterRefusal is the error FilterRefused returns. The table replaces it with
// validation errors that name the refused filter.
//
// Example: var refusal *datatable.FilterRefusal; errors.As(err, &refusal)
type FilterRefusal struct{ rejection validation.Rejection }

// Error returns a fixed message; the typed one renders in the request locale.
func (*FilterRefusal) Error() string { return "datatable filter was refused" }

// Is reports whether the target is fault.Invalid.
func (*FilterRefusal) Is(target error) bool { return target == fault.Invalid }

// FilterRefused tells the client that a request filter cannot be applied, such as
// one that would judge too many rows. Return it from a DefineRequestFilter
// resolver: over HTTP it is a 422 validation response whose issue has the code
// FilterRefusedRule, the translated message, and that filter's path:
// /body/filters/0 for a query, and /query/request/filters/0 for an export, whose
// download carries the request in its query. Other resolver errors pass through
// unchanged and keep their own HTTP classification.
//
// Example: return expr.Predicate[Order]{}, datatable.FilterRefused(TooManyOrdersMessage(), TooManyOrders{Limit: 1000})
func FilterRefused[A any](translated message.Message[A], args A) error {
	refusal := &FilterRefusal{rejection: validation.RejectWith(translated, args)}
	return safeerror.Owned(refusal.Error(), refusal)
}

// FilterRefusedRule is the issue code of a FilterRefused answer.
const FilterRefusedRule validation.RuleID = "datatable.filter_refused"

// The HTTP inputs that carry a table request: the body of a query route, and the
// request parameter of an export's download.
var (
	queryRequestPath  = []string{"body"}
	exportRequestPath = []string{"query", "request"}
)

// refusedAt converts a refusal into validation errors at path. Other errors pass
// through unchanged, and cancellation takes precedence over a refusal.
func refusedAt(ctx context.Context, err error, path []string) error {
	refusal, found, _ := errorgraph.As[*FilterRefusal](err)
	if !found {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	spec := validation.Spec{ID: FilterRefusedRule, Message: "This filter cannot be applied."}
	issues := validation.Check(validation.Hook(spec, func(_ context.Context, _ struct{}, report *validation.Report) error {
		report.AddRejection(refusal.rejection, path...)
		return nil
	}), ctx, struct{}{}, validation.DefaultLimits())
	if issues == nil {
		// A refusal FilterRefused did not make carries no rejection. It still fails.
		return err
	}
	return issues
}

// DefineRequestFilter declares a rule that matches any supplied value. The
// resolver receives trusted authority and the operation's transaction; it must
// bound its reads and return a valid predicate in the table's scope, or
// FilterRefused when the client must narrow the request. database.ClockOf gives
// it the application clock.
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
	f.prepare = func(op Operator, raw []string) (func(context.Context, database.Executor, A) (condition[S], error), error) {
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

func (d *tableDefinition[S, R, A]) prepareRequestCondition(filter Filter, path []string) (requestCondition[S, A], error) {
	if len(filter.Children) == 0 {
		if f, ok := d.requestFilters[filter.Column]; ok {
			resolve, err := f.prepare(filter.Op, filter.Values)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, db database.Executor, authority A, request []string) (condition[S], error) {
				c, err := resolve(ctx, db, authority)
				if err != nil {
					return condition[S]{}, refusedAt(ctx, err, slices.Concat(request, path))
				}
				return c, nil
			}, nil
		}
		c, err := d.buildFilter(filter)
		return func(context.Context, database.Executor, A, []string) (condition[S], error) { return c, nil }, err
	}
	children := make([]requestCondition[S, A], len(filter.Children))
	for i, child := range filter.Children {
		var err error
		children[i], err = d.prepareRequestCondition(child, append(slices.Clip(path), "children", strconv.Itoa(i)))
		if err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, db database.Executor, authority A, request []string) (condition[S], error) {
		resolved := make([]condition[S], len(children))
		for i, child := range children {
			var err error
			resolved[i], err = child(ctx, db, authority, request)
			if err != nil {
				return condition[S]{}, err
			}
		}
		return combineConditions(filter.Op, resolved)
	}, nil
}
