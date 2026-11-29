package reporting

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/datatable"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/value"
)

// doc-example:begin register-tables
func New(dependencies datatable.Dependencies, config datatable.Config) (*datatable.Manager, error) {
	return datatable.New(dependencies, config, Members.Registration(), NumericLevels.Registration(), Orders.Registration(), Totals.Registration())
}

// doc-example:end register-tables

func ListMembers(ctx context.Context, manager *datatable.Manager, guard auth.Guard[Operator], request datatable.Request) (orm.PageResult[MemberRow], error) {
	return Members.Query(ctx, manager, FromGuard(guard), request)
}

// DownloadRoute composes the existing authenticated endpoint and seekable file
// response. The framework owns response ranges and artifact cleanup. The route
// declares the manager's download deadline, which covers generation and transfer.
func DownloadRoute(manager *datatable.Manager, binding foundryhttp.GuardBinding[Operator], presentation datatable.Presentation) foundryhttp.RouteRegistration {
	reportsMembersCsvRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.members.csv", Method: foundryhttp.GET, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/reports/members.csv"))
	endpoint := datatable.DownloadEndpoint(Members,
		reportsMembersCsvRoute,
		foundryhttp.EmptyQuery(), foundryhttp.DownloadResponse("text/csv; charset=utf-8"),
	)
	endpoint = foundryhttp.ConfigureEndpoint(endpoint, foundryhttp.Timeout(manager.DownloadTimeout()))

	return foundryhttp.Authenticated(endpoint, binding, binding.AnyActor()).Handle(func(ctx context.Context, _ Operator, _ foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.Download, error) {
		return Members.Download(ctx, manager, FromGuard(binding.Guard()), datatable.Request{}, datatable.ExportOptions{Format: datatable.CSV, Presentation: presentation})
	})
}

// ReportsRead is the scope a credential carries to query the members report.
var ReportsRead = auth.DefineAccessScope[Operator]("reports.read")

// QueryRoute returns table errors unchanged; the framework owns client rejection
// classification and current guard/policy checks.
func QueryRoute(manager *datatable.Manager, binding foundryhttp.GuardBinding[Operator]) foundryhttp.RouteRegistration {
	scopes, err := auth.NewAccessScopes(ReportsRead)
	if err != nil {
		return foundryhttp.InvalidRouteRegistration(err)
	}
	reportsMembersQueryRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.members.query", Method: foundryhttp.POST, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/reports/members/query"))
	endpoint := datatable.QueryEndpoint(Members,
		reportsMembersQueryRoute,
		foundryhttp.EmptyQuery(),
	)

	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Scopes(scopes))).Handle(func(ctx context.Context, _ Operator, in foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, datatable.Request]) (pagination.NumberedResponse[MemberRow], error) {
		page, err := ListMembers(ctx, manager, binding.Guard(), in.Body)
		if err != nil {
			return pagination.NumberedResponse[MemberRow]{}, err
		}
		rows := page.Items
		if rows == nil {
			rows = []MemberRow{}
		}
		return pagination.NumberedResponse[MemberRow]{
			Data:  rows,
			Meta:  pagination.NumberedMeta{Number: page.Number, Size: page.Size, Total: page.Total, Pages: page.Pages},
			Links: pagination.Links{Next: value.Null[string](), Previous: value.Null[string]()},
		}, nil
	})
}
