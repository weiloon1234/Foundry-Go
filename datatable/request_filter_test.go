package datatable

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/validation"
)

func requestRule(resolve func(context.Context, database.Executor, reportActor, []int64) (expr.Predicate[reportRecord], error)) RequestFilterRegistration[reportRecord, reportActor] {
	return DefineRequestFilter("rule", "reports.rule", foundryhttp.IntegerQuery[int64](), resolve)
}

func ruleRequest(op Operator, values ...string) Request {
	return Request{Filters: []Filter{{Column: "rule", Op: op, Values: values}}}
}

func TestRequestFilterValidationAndCompile(t *testing.T) {
	calls := 0
	spec := reportSpec()
	spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(context.Context, database.Executor, reportActor, []int64) (expr.Predicate[reportRecord], error) {
		calls++
		return expr.Predicate[reportRecord]{}, nil
	})}
	table := Define(spec)
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	info, err := table.Description()
	if err != nil {
		t.Fatal(err)
	}
	f := info.Filters[0]
	if f.Name != "rule" || f.Filter.Phase != WherePhase || f.Filter.Nullable || len(f.Filter.Operators) != 4 {
		t.Fatalf("description: %+v", f)
	}
	for _, request := range []Request{
		ruleRequest(Less, "1"), ruleRequest(Equal), ruleRequest(Equal, "1", "2"),
		ruleRequest(In), ruleRequest(Equal, "invalid"),
		{Filters: []Filter{{Op: Any, Children: []Filter{
			{Column: "rule", Op: Equal, Values: []string{"1"}},
			{Column: "rule", Op: Equal, Values: []string{"1"}},
			{Column: "rule", Op: Equal, Values: []string{"1"}},
			{Column: "rule", Op: Equal, Values: []string{"1"}},
			{Column: "rule", Op: Equal, Values: []string{"1"}},
		}}}},
	} {
		if _, err := table.definition.prepare(request, DefaultConfig()); err == nil {
			t.Fatalf("accepted %+v", request)
		}
	}
	if _, err := table.definition.prepare(ruleRequest(In, "1", "2"), DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	if _, err := Compile(t.Context(), table, DefaultConfig(), reportActor{Allowed: true}, ruleRequest(Equal, "1")); err == nil || !strings.Contains(err.Error(), "rule") {
		t.Fatalf("compile: %v", err)
	}
	if _, err := Compile(t.Context(), table, DefaultConfig(), reportActor{Allowed: true}, Request{}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("resolver called %d times", calls)
	}
}

func TestRequestFilterDeclarations(t *testing.T) {
	valid := requestRule(func(context.Context, database.Executor, reportActor, []int64) (expr.Predicate[reportRecord], error) {
		return expr.Predicate[reportRecord]{}, nil
	})
	for _, name := range []string{"zero", "nil resolver", "nil codec", "column", "ordinary", "duplicate", "limit", "label", "name"} {
		t.Run(name, func(t *testing.T) {
			spec := reportSpec()
			f := valid
			switch name {
			case "zero":
				f = RequestFilterRegistration[reportRecord, reportActor]{}
			case "nil resolver":
				f = requestRule(nil)
			case "nil codec":
				f = DefineRequestFilter("rule", "reports.rule", foundryhttp.QueryCodec[int64](nil), func(context.Context, database.Executor, reportActor, []int64) (expr.Predicate[reportRecord], error) {
					return expr.Predicate[reportRecord]{}, nil
				})
			case "column":
				f.metadata.name = "id"
			case "ordinary":
				id, _, _, _ := reportFields()
				spec.Filters = []FilterRegistration[reportRecord]{DefineFilter("rule", "reports.rule", Where(foundryhttp.IntegerQuery[int64](), expr.OrderFilter(id)))}
			case "duplicate":
				spec.RequestFilters = append(spec.RequestFilters, f)
			case "limit":
				spec.Filters = make([]FilterRegistration[reportRecord], MaxColumns)
			case "label":
				f.metadata.label = ""
			case "name":
				f.metadata.name = ""
			}
			spec.RequestFilters = append(spec.RequestFilters, f)
			if err := Define(spec).Validate(); err == nil {
				t.Fatal("accepted invalid declaration")
			}
		})
	}
}

func TestUnusedRequestFilterKeepsStatements(t *testing.T) {
	spec := reportSpec()
	base := Define(spec)
	spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(context.Context, database.Executor, reportActor, []int64) (expr.Predicate[reportRecord], error) {
		t.Error("unused resolver ran")
		return expr.Predicate[reportRecord]{}, nil
	})}
	extended := Define(spec)
	request := Request{Search: "Alpha", Filters: []Filter{{Column: "id", Op: Greater, Values: []string{"1"}}}}
	actor := reportActor{Tenant: 7, Allowed: true}
	before, err := Compile(t.Context(), base, DefaultConfig(), actor, request)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Compile(t.Context(), extended, DefaultConfig(), actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if before.Rows.SQL() != after.Rows.SQL() || before.Count.SQL() != after.Count.SQL() ||
		!reflect.DeepEqual(before.Rows.Arguments(), after.Rows.Arguments()) ||
		!reflect.DeepEqual(before.Count.Arguments(), after.Count.Arguments()) {
		t.Fatal("unused request filter changed SQL")
	}
}

func TestRequestFilterOccurrenceBoundaryAndPhaseValidation(t *testing.T) {
	calls := 0
	spec := reportSpec()
	spec.RequestFilters = []RequestFilterRegistration[reportRecord, reportActor]{requestRule(func(context.Context, database.Executor, reportActor, []int64) (expr.Predicate[reportRecord], error) {
		calls++
		return expr.Predicate[reportRecord]{}, nil
	})}
	spec.Filters = []FilterRegistration[reportRecord]{DefineFilter("total", "reports.total", Having(foundryhttp.IntegerQuery[int64](), expr.OrderValueFilter(expr.Count[reportRecord]())))}
	table := Define(spec)
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	var children []Filter
	for range maxRequestFilters {
		children = append(children, ruleRequest(Equal, "1").Filters[0])
	}
	if _, err := table.definition.prepare(Request{Filters: []Filter{{Op: All, Children: children}}}, DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	mixed := Request{Filters: []Filter{{Op: Any, Children: []Filter{children[0], {Column: "total", Op: Equal, Values: []string{"1"}}}}}}
	if _, err := table.definition.prepare(mixed, DefaultConfig()); err == nil {
		t.Fatal("accepted mixed-phase OR")
	}
	if calls != 0 {
		t.Fatal("validation resolved a rule")
	}
}

func TestRequestFilterMatchKeepsPredicateUsableByIndexes(t *testing.T) {
	table := Define(reportSpec())
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	id, _, _, _ := reportFields()
	match := requestMatch(expr.OrderFilter(id).In(1, 2))
	for _, test := range []struct {
		name      string
		condition condition[reportRecord]
		wrapped   bool
	}{
		{"match", match, false},
		{"negation", match.complement(), true},
		{"double negation", match.complement().complement(), false},
	} {
		prepared, err := table.definition.prepare(Request{}, DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		prepared.condition = test.condition
		source, err := table.definition.scoped(t.Context(), reportActor{Allowed: true}, QueryAction, prepared)
		if err != nil {
			t.Fatal(err)
		}
		statement, err := rows.FoundryCompileCount(t.Context(), source.count, sqlowner.Queries())
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(statement.SQL(), "CASE"); got != test.wrapped {
			t.Fatalf("%s: CASE=%t in %s", test.name, got, statement.SQL())
		}
	}
}

func TestRefusedFilterYieldsToCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	if err := refusedAt(ctx, &FilterRefusal{}, nil); !errors.Is(err, fault.Invalid) {
		t.Fatal("an empty refusal lifted the filter", err)
	}
	refusal := &FilterRefusal{rejection: validation.Reject("Narrow the list.")}
	var issues *validation.Errors
	if err := refusedAt(ctx, refusal, []string{"body", "filters", "0"}); !errors.As(err, &issues) {
		t.Fatal(err)
	}
	other := errors.New("database failed")
	if err := refusedAt(ctx, other, nil); err != other {
		t.Fatal(err)
	}
	cancel()
	if err := refusedAt(ctx, refusal, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation was reported as a refusal", err)
	}
	if err := refusedAt(ctx, other, nil); err != other {
		t.Fatal(err)
	}
}
