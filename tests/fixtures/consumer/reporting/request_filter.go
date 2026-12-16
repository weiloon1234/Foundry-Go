package reporting

import (
	"context"
	"errors"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/datatable"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
)

// doc-example:begin request-filter
// rule is the application's Go decision over one stored member.
func membersByRule(rule func(Member) bool) datatable.Table[Member, MemberRow, Authority] {
	spec := memberSpec()
	spec.RequestFilters = []datatable.RequestFilterRegistration[Member, Authority]{
		datatable.DefineRequestFilter("matchesRule", StateLabel, foundryhttp.BoolQuery[bool](),
			func(ctx context.Context, db database.Executor, authority Authority, wanted []bool) (expr.Predicate[Member], error) {
				actor, err := authority.subject(ctx)
				if err != nil {
					return expr.Predicate[Member]{}, err
				}
				const maxCandidates = 1000
				candidates, err := orm.All(ctx, db, MemberModels.Query().
					Where(orm.Eq(MemberModels.TenantID, actor.TenantID)).Limit(maxCandidates+1))
				if err != nil {
					return expr.Predicate[Member]{}, err
				}
				if len(candidates) > maxCandidates {
					return expr.Predicate[Member]{}, errors.New("rule candidate limit exceeded")
				}
				var ids []model.ID[Member]
				for _, member := range candidates {
					if err := ctx.Err(); err != nil {
						return expr.Predicate[Member]{}, err
					}
					if slices.Contains(wanted, rule(member)) {
						ids = append(ids, member.ID)
					}
				}
				return expr.CompareFilter(expr.Value(MemberModels.ID)).In(ids...), nil
			}),
	}
	return datatable.Define(spec)
}

// doc-example:end request-filter
