package datatable

import (
	"context"
	"errors"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
)

func TestPostgresRequestFilterOperators(t *testing.T) {
	fixture := reportPostgres(t)
	calls := 0
	spec := reportSpec()
	spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(ctx context.Context, db database.Executor, actor reportActor, values []int64) (expr.Predicate[reportRecord], error) {
		calls++
		if _, ok := db.(*database.Tx); !ok {
			t.Error("resolver executor is not a transaction")
		}
		if actor.Tenant != 7 {
			t.Error("lost authority")
		}
		id, _, _, _ := reportFields()
		return expr.OrderFilter(id).In(values...), nil
	})}
	manager, table := reportManager(t, fixture, spec, nil)
	actor := reportActor{Tenant: 7, Allowed: true}
	for _, tc := range []struct {
		request Request
		ids     []int64
	}{
		{ruleRequest(Equal, "1"), []int64{1}},
		{ruleRequest(In, "1", "2"), []int64{1, 2}},
		{ruleRequest(NotEqual, "1"), []int64{2, 3, 6}},
		{ruleRequest(NotIn, "1", "2"), []int64{3, 6}},
		{Request{Filters: []Filter{{Op: Not, Children: ruleRequest(Equal, "1").Filters}}}, []int64{2, 3, 6}},
		{Request{Filters: []Filter{{Op: Any, Children: append(ruleRequest(Equal, "1").Filters, Filter{Column: "id", Op: Equal, Values: []string{"6"}})}}}, []int64{1, 6}},
	} {
		tc.request.Sort = []Sort{{Column: "id", Direction: Ascending}}
		before := calls
		page, err := table.Query(t.Context(), manager, actor, tc.request)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, row := range page.Items {
			ids = append(ids, row.ID)
		}
		if !reflect.DeepEqual(ids, tc.ids) || page.Total != int64(len(tc.ids)) || calls != before+1 {
			t.Fatalf("ids=%v total=%d calls=%d", ids, page.Total, calls-before)
		}
		tc.request.Size = 1
		page, err = table.Query(t.Context(), manager, actor, tc.request)
		if err != nil || len(page.Items) != 1 || page.Total != int64(len(tc.ids)) {
			t.Fatalf("paging: %+v %v", page, err)
		}
		simple, err := table.SimpleQuery(t.Context(), manager, actor, tc.request)
		if err != nil || len(simple.Items) != 1 {
			t.Fatalf("simple: %+v %v", simple, err)
		}
	}

	beforeOccurrences := calls
	multiple := Request{Filters: []Filter{{Op: Any, Children: append(ruleRequest(Equal, "1").Filters, ruleRequest(Equal, "2").Filters...)}}}
	if n, err := table.Count(t.Context(), manager, actor, multiple); err != nil || n != 2 || calls != beforeOccurrences+2 {
		t.Fatalf("occurrences: count=%d calls=%d err=%v", n, calls-beforeOccurrences, err)
	}
	artifact, err := table.Export(t.Context(), manager, actor, ruleRequest(In, "1", "2"), ExportOptions{Format: CSV})
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Rows() != 2 {
		t.Fatal("export scope")
	}
	if err := artifact.Close(); err != nil {
		t.Fatal(err)
	}
	before := calls
	if _, err := table.Query(t.Context(), manager, reportActor{}, ruleRequest(Equal, "1")); err == nil || calls != before {
		t.Fatal("unauthorized resolution")
	}
	if _, err := table.Download(t.Context(), manager, actor, ruleRequest(Equal, "1"), ExportOptions{Format: CSV}); err != nil || calls != before {
		t.Fatal("download resolved early", err)
	}
}

func TestPostgresRequestFilterFailuresAndNull(t *testing.T) {
	fixture := reportPostgres(t)
	sentinel := errors.New("resolver failed")
	for _, mode := range []string{"null", "error", "panic", "zero", "write", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			spec := reportSpec()
			spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(ctx context.Context, db database.Executor, _ reportActor, _ []int64) (expr.Predicate[reportRecord], error) {
				switch mode {
				case "error":
					return expr.Predicate[reportRecord]{}, sentinel
				case "panic":
					panic("resolver")
				case "zero":
					return expr.Predicate[reportRecord]{}, nil
				case "write":
					_, err := db.Exec(ctx, "UPDATE report_rows SET name = name WHERE false")
					id, _, _, _ := reportFields()
					return expr.OrderFilter(id).Eq(1), err
				case "foreign":
					foreign := orm.Define("foreign_rows", func(b orm.Builder[reportRecord], row *reportRecord) orm.Table[reportRecord, int64] {
						return orm.TableOf(b, &row.ID)
					})
					return expr.Eq(expr.Value(foreign.Key()), int64(1)), nil
				}
				_, _, note, _ := reportFields()
				return expr.NullableTextFilter(note).Eq("memo"), nil
			})}
			manager, table := reportManager(t, fixture, spec, nil)
			n, err := table.Count(t.Context(), manager, reportActor{Tenant: 7, Allowed: true}, ruleRequest(NotEqual, "1"))
			if mode == "null" {
				if err != nil || n != 3 {
					t.Fatalf("null complement: %d %v", n, err)
				}
			} else if err == nil {
				t.Fatal("accepted resolver failure")
			}
			if mode == "error" && !errors.Is(err, sentinel) {
				t.Fatalf("lost cause: %v", err)
			}
		})
	}
}

func TestPostgresRequestFilterSnapshot(t *testing.T) {
	fixture := reportPostgres(t)
	spec := reportSpec()
	spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(ctx context.Context, db database.Executor, actor reportActor, _ []int64) (expr.Predicate[reportRecord], error) {
		n, err := rows.Read(reportSource(actor.Tenant)).Count(ctx, db)
		if err != nil {
			return expr.Predicate[reportRecord]{}, err
		}
		if n != 4 {
			t.Errorf("resolver count=%d", n)
		}
		err = fixture.Store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO report_rows VALUES (99,7,'Later',NULL,1,NULL)")
			return err
		})
		id, _, _, _ := reportFields()
		return expr.OrderFilter(id).Gt(0), err
	})}
	manager, table := reportManager(t, fixture, spec, nil)
	page, err := table.Query(t.Context(), manager, reportActor{Tenant: 7, Allowed: true}, ruleRequest(Equal, "1"))
	if err != nil || page.Total != 4 || len(page.Items) != 4 {
		t.Fatalf("snapshot: %+v %v", page, err)
	}
}

func TestPostgresRequestFilterDownloadResolvesEachOpen(t *testing.T) {
	fixture := reportPostgres(t)
	calls := 0
	spec := reportSpec()
	spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(ctx context.Context, db database.Executor, actor reportActor, values []int64) (expr.Predicate[reportRecord], error) {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("resolver has no operation deadline")
		}
		id, _, _, _ := reportFields()
		return expr.OrderFilter(id).In(values...), nil
	})}
	manager, table := reportManager(t, fixture, spec, nil)
	download, err := table.Download(t.Context(), manager, reportActor{Tenant: 7, Allowed: true}, ruleRequest(Equal, "1"), ExportOptions{Format: CSV})
	if err != nil || calls != 0 {
		t.Fatal("download resolved early", err)
	}
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.rule_download", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/report.csv"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.DownloadResponse("text/csv; charset=utf-8"))
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.Download, error) {
		return download, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/report.csv", nil))
		if response.Code != 200 || calls != i {
			t.Fatalf("open %d: status=%d calls=%d", i, response.Code, calls)
		}
	}
	noReportFiles(t, manager)
}
