package datatable

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// Check complete rows, then each one-row page against the same expected total.
func assertRequestFilterPages[S, R any](t *testing.T, fixture extensiontest.Fixture, spec Spec[S, R, reportActor], request Request, want []R) {
	t.Helper()
	spec.Exports = false
	table := Define(spec)
	config := DefaultConfig()
	config.Schema = fixture.Schema
	manager, err := New(Dependencies{Database: fixture.DB}, config, table.Registration())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	actor := reportActor{Tenant: 7, Allowed: true}
	page, err := table.Query(t.Context(), manager, actor, request)
	if err != nil || page.Total != int64(len(want)) || !reflect.DeepEqual(page.Items, want) {
		t.Fatalf("complete page: rows=%+v total=%d err=%v; want %+v", page.Items, page.Total, err, want)
	}
	for i := range want {
		request.Page, request.Size = i+1, 1
		page, err := table.Query(t.Context(), manager, actor, request)
		if err != nil || page.Total != int64(len(want)) || !reflect.DeepEqual(page.Items, want[i:i+1]) {
			t.Fatalf("page %d: rows=%+v total=%d err=%v; want %+v", i+1, page.Items, page.Total, err, want[i:i+1])
		}
	}
}

func requestIDRule() RequestFilterRegistration[reportRecord, reportActor] {
	return requestRule(func(_ context.Context, _ database.Executor, _ reportActor, values []int64) (expr.Predicate[reportRecord], error) {
		id, _, _, _ := reportFields()
		return expr.OrderFilter(id).In(values...), nil
	})
}

func TestPostgresRequestFilterGroupedAndDistinct(t *testing.T) {
	fixture := reportPostgres(t)
	_, name, _, _ := reportFields()
	count := expr.Count[reportRecord]()
	for _, tc := range []struct {
		name    string
		grouped bool
		request Request
		want    []NameTotalRow
	}{
		{
			name: "rows restricted before grouping", grouped: true,
			request: Request{Filters: []Filter{{Op: All, Children: []Filter{
				{Column: "rule", Op: In, Values: []string{"1", "6"}},
				{Column: "members", Op: Equal, Values: []string{"1"}},
			}}}},
			want: []NameTotalRow{{Name: "Alpha", Members: 1}, {Name: "beta", Members: 1}},
		},
		{
			name: "having removes a remaining group", grouped: true,
			request: Request{Filters: []Filter{{Op: All, Children: []Filter{
				{Column: "rule", Op: In, Values: []string{"1", "2", "6"}},
				{Column: "members", Op: Equal, Values: []string{"2"}},
			}}}},
			want: []NameTotalRow{{Name: "Alpha", Members: 2}},
		},
		{
			name:    "ordinary distinct collapses matching duplicates",
			request: ruleRequest(In, "1", "2", "6"),
			want:    []NameTotalRow{{Name: "Alpha", Members: 1}, {Name: "beta", Members: 1}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			members := expr.AsSelected(expr.Constant[reportRecord](codec.Signed[int64](), 1))
			if tc.grouped {
				members = expr.AsSelected(count)
			}
			spec := Spec[reportRecord, NameTotalRow, reportActor]{
				ID: "reports.request_groups", Row: nameTotalJSON(),
				Columns: []ColumnRegistration[reportRecord, NameTotalRow]{
					Column(validation.DefineBinding("name", func(r *NameTotalRow) *string { return &r.Name }), "reports.name", expr.AsSelected(name)),
					Column(validation.DefineBinding("members", func(r *NameTotalRow) *int64 { return &r.Members }), "reports.members", members),
				},
				RequestFilters: []RequestFilterRegistration[reportRecord, reportActor]{requestIDRule()},
				Stable:         []expr.ProjectionOrder[reportRecord]{expr.AscValue(expr.AsSelected(name))},
				Authorize:      reportSpec().Authorize,
				Source: func(_ context.Context, actor reportActor) (rows.SelectionSource[reportRecord], error) {
					if tc.grouped {
						return rows.GroupSource(reportBase(actor.Tenant), expr.Group(name)), nil
					}
					return rows.DistinctSource(reportBase(actor.Tenant)), nil
				},
			}
			if tc.grouped {
				spec.Columns[1] = Column(validation.DefineBinding("members", func(r *NameTotalRow) *int64 { return &r.Members }), "reports.members", members,
					FilterBy(Having(foundryhttp.IntegerQuery[int64](), expr.OrderValueFilter(count))))
			}
			assertRequestFilterPages(t, fixture, spec, tc.request, tc.want)
		})
	}
}

type requestLeftSide struct{}
type requestRightSide struct{}
type requestJoinScope = rows.Inner[rows.Alias[requestLeftSide, reportRecord], rows.Alias[requestRightSide, reportRecord]]

func TestPostgresRequestFilterJoinedScope(t *testing.T) {
	fixture := reportPostgres(t)
	left := rows.As[requestLeftSide](reportModels.Query(), "left_report")
	right := rows.As[requestRightSide](reportModels.Query(), "right_report")
	l, r := rows.Scope(left), rows.Scope(right)
	joined := rows.InnerJoin(left, right, rows.On(expr.At(l, reportModels.Name), expr.At(r, reportModels.Name)))
	ls, rs := rows.LeftScope(joined, l), rows.RightScope(joined, r)
	w := reportBindings()
	spec := Spec[requestJoinScope, ReportRow, reportActor]{
		ID: "reports.request_join", Row: reportJSON(),
		Columns: []ColumnRegistration[requestJoinScope, ReportRow]{
			Column(w.ID, "reports.id", expr.AsSelected(expr.Row(expr.At(ls, reportModels.ID)))),
			Column(w.Name, "reports.name", expr.AsSelected(expr.Row(expr.At(rs, reportModels.Name)))),
			Column(w.Note, "reports.note", expr.AsSelected(expr.Row(expr.At(ls, reportModels.Note)))),
			Column(w.Amount, "reports.amount", expr.AsSelected(expr.Row(expr.At(ls, reportModels.Amount)))),
		},
		RequestFilters: []RequestFilterRegistration[requestJoinScope, reportActor]{
			DefineRequestFilter("rule", "reports.rule", foundryhttp.IntegerQuery[int64](),
				func(_ context.Context, _ database.Executor, _ reportActor, values []int64) (expr.Predicate[requestJoinScope], error) {
					return expr.OrderFilter(expr.OrderRow(expr.At(rs, reportModels.ID))).In(values...), nil
				}),
		},
		Stable:    []expr.ProjectionOrder[requestJoinScope]{expr.Asc(expr.At(ls, reportModels.ID)), expr.Asc(expr.At(rs, reportModels.ID))},
		Authorize: reportSpec().Authorize,
		Source: func(_ context.Context, actor reportActor) (rows.SelectionSource[requestJoinScope], error) {
			return rows.WhereSource(joined, expr.Eq(expr.At(ls, reportModels.TenantID), actor.Tenant), expr.Eq(expr.At(rs, reportModels.TenantID), actor.Tenant)), nil
		},
	}
	candidates := requestCompositionRows(t, fixture)
	var want []ReportRow
	// Right ID 2 joins both Alpha rows; right ID 6 joins beta.
	for _, row := range candidates {
		if row.ID == 1 || row.ID == 2 || row.ID == 6 {
			want = append(want, row)
		}
	}
	assertRequestFilterPages(t, fixture, spec, ruleRequest(In, "2", "6"), want)
}

// Read the fixture independently of datatable filtering for Go-side expectations.
func requestCompositionRows(t *testing.T, fixture extensiontest.Fixture) []ReportRow {
	t.Helper()
	var result []ReportRow
	err := fixture.Store.Read(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		var err error
		result, err = rows.Read(rows.ReorderUnwindowed(reportSource(7), expr.Asc(expr.Value(reportModels.ID)))).All(ctx, tx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPostgresRequestFilterDynamicSearchAndNestedGroups(t *testing.T) {
	fixture := reportPostgres(t)
	candidates := requestCompositionRows(t, fixture)
	for _, mode := range []string{"dynamic column", "global search", "nested nullable group"} {
		t.Run(mode, func(t *testing.T) {
			spec := reportSpec()
			spec.DefaultSort = []Sort{{Column: "id", Direction: Ascending}}
			spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestIDRule()}
			request := ruleRequest(In, "1", "2", "6")
			var want []ReportRow
			switch mode {
			case "dynamic column":
				slot := NewDynamicSlot[reportRecord, string]()
				spec.Columns[1] = DynamicColumn(reportBindings().Name, "reports.name", slot)
				spec.Dynamic = []DynamicBinding[reportRecord, reportActor]{BindDynamic(slot,
					func(_ context.Context, actor reportActor) expr.Selected[reportRecord, string] {
						if actor.Tenant != 7 {
							t.Error("dynamic column lost authority")
						}
						return expr.AsSelected(expr.Upper(expr.TextRow(reportModels.Name)))
					})}
				for _, row := range candidates {
					if slices.Contains([]int64{1, 2, 6}, row.ID) {
						row.Name = strings.ToUpper(row.Name)
						want = append(want, row)
					}
				}
			case "global search":
				request = ruleRequest(In, "2", "3", "6")
				request.Search = "aLPHa"
				for _, row := range candidates {
					if slices.Contains([]int64{2, 3, 6}, row.ID) && strings.Contains(strings.ToLower(row.Name), strings.ToLower(request.Search)) {
						want = append(want, row)
					}
				}
			case "nested nullable group":
				// Both leaves beneath NOT can evaluate to NULL. Row 1 must
				// survive; row 3 is rejected by the outer ordinary comparison.
				_, _, note, _ := reportFields()
				spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{
					DefineRequestFilter("rule", "reports.rule", foundryhttp.StringQuery[string](),
						func(_ context.Context, _ database.Executor, _ reportActor, values []string) (expr.Predicate[reportRecord], error) {
							return expr.NullableTextFilter(note).In(values...), nil
						}),
				}
				request = Request{Filters: []Filter{{Op: All, Children: []Filter{
					{Column: "name", Op: Equal, Values: []string{"Alpha"}},
					{Op: Not, Children: []Filter{{Op: Any, Children: []Filter{
						{Column: "rule", Op: Equal, Values: []string{"memo"}},
						{Column: "note", Op: Equal, Values: []string{"Alpha"}},
					}}}},
				}}}}
				for _, row := range candidates {
					note, present := row.Note.Get()
					if row.Name == "Alpha" && !((present && note == "memo") || (present && note == "Alpha")) {
						want = append(want, row)
					}
				}
			}
			if len(want) == 0 {
				t.Fatal("fixture does not exercise a matching row")
			}
			assertRequestFilterPages(t, fixture, spec, request, want)
		})
	}
}
