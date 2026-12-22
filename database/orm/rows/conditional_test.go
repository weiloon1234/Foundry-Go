package rows_test

import "github.com/weiloon1234/Foundry-Go/database/orm/rows"

import (
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestConditionalBindingsAndImmutableCase(t *testing.T) {
	o := declareOrders()
	a := rows.As[right](o.Query(), "o")
	id := expr.At(rows.Scope(a), o.MemberID)
	parameterSource := expr.OrderRow(id)
	parameter := func(v int64) expr.RowExpression[rows.Alias[right, order], int64] {
		return expr.ParamOf(parameterSource, v)
	}
	base := expr.When(expr.Eq(id, 1), parameter(10))
	first := base.Else(parameter(20))
	derived := base.When(expr.Eq(id, 2), parameter(30)).Else(parameter(40))
	q := rows.OrderBy(expressionQuery(a, expr.AsSelected(first), codec.Signed[int64]()).Where(expr.Eq(expr.Coalesce(expr.ParamOf(expr.NullableRow(id), value.Null[int64]()), id), 5)), expr.Asc(first))
	s := expressionSQL(t, q)
	if !strings.Contains(s.SQLText, `CASE WHEN ("o"."member_id" = $1) THEN CAST($2 AS bigint) ELSE CAST($3 AS bigint) END`) || !reflect.DeepEqual(s.Bindings, []any{int64(1), int64(10), int64(20), nil, int64(5), int64(1), int64(10), int64(20)}) {
		t.Fatal(s.SQLText, s.Bindings)
	}
	for name, choice := range map[string]expr.RowExpression[rows.Alias[right, order], int64]{"base": first, "derived": derived, "base_again": base.Else(parameter(50))} {
		core := expr.FoundrySelected(expr.AsSelected(choice), sqlowner.Expressions())
		branches := len(core.Node.(querycore.CaseNode).Branches)
		want := 1
		if name == "derived" {
			want = 2
		}
		if branches != want || len(core.Refs) != 2 {
			t.Fatal("CASE derivation changed", name, branches, core.Refs)
		}
	}
	state := &driverState{columns: []string{"value"}, rows: [][]driver.Value{{int64(10)}}}
	got, err := rows.Read(q).All(t.Context(), openTest(t, state))
	if err != nil || len(got) != 1 || got[0].Value != 10 {
		t.Fatal(got, err)
	}
}

func TestConditionalNullableResultsAndComposition(t *testing.T) {
	m := declareMembers()
	a := rows.As[left](m.Query(), "m")
	name := expr.At(rows.Scope(a), m.Name)
	nickname := expr.At(rows.Scope(a), m.Nickname)
	fallback := expr.ParamOf(expr.AsSelected(expr.Row(name)), "")
	required := expr.Coalesce(nickname, fallback)
	for _, selected := range []expr.Selected[rows.Alias[left, member], string]{expr.AsSelected(required), expr.CoalesceValue(expr.AsSelected(expr.Row(nickname)), expr.AsSelected(fallback))} {
		state := &driverState{columns: []string{"value"}, rows: [][]driver.Value{{""}, {"Ada"}}}
		got, err := rows.Read(expressionQuery(a, selected, codec.String[string]())).All(t.Context(), openTest(t, state))
		if err != nil || len(got) != 2 || got[0].Value != "" || got[1].Value != "Ada" {
			t.Fatal(got, err)
		}
	}
	for name, selected := range map[string]expr.Selected[rows.Alias[left, member], value.Nullable[string]]{
		"coalesce_row":             expr.AsSelected(expr.CoalesceNullable(nickname, expr.ParamOf(expr.NullableRow(name), value.Null[string]()))),
		"coalesce_selected":        expr.CoalesceNullableValue(expr.AsSelected(expr.Row(nickname)), expr.AsSelected(expr.ParamOf(expr.NullableRow(name), value.Null[string]()))),
		"nullif_row":               expr.AsSelected(expr.NullIf(required, fallback)),
		"nullif_selected":          expr.NullIfValue(expr.AsSelected(required), expr.AsSelected(fallback)),
		"nullif_nullable_row":      expr.AsSelected(expr.NullIfNullable(nickname, expr.ParamOf(expr.NullableRow(name), value.Null[string]()))),
		"nullif_nullable_selected": expr.NullIfNullableValue(expr.AsSelected(expr.Row(nickname)), expr.AsSelected(expr.ParamOf(expr.NullableRow(name), value.Null[string]()))),
		"case_null":                expr.AsSelected(expr.When(expr.IsNull(nickname), fallback).ElseNull()),
		"case_nullable":            expr.AsSelected(expr.When(expr.IsNull(nickname), expr.NullableRow(fallback)).Else(nickname)),
	} {
		t.Run(name, func(t *testing.T) {
			state := &driverState{columns: []string{"value"}, rows: [][]driver.Value{{nil}, {"Ada"}}}
			got, err := rows.Read(expressionQuery(a, selected, codec.Nullable(codec.String[string]()))).All(t.Context(), openTest(t, state))
			if err != nil || len(got) != 2 || !got[0].Value.IsNull() {
				t.Fatal(got, err)
			}
			if s, ok := got[1].Value.Get(); !ok || s != "Ada" {
				t.Fatal(got)
			}
		})
	}
}

func TestSelectedCaseAndGroupConditions(t *testing.T) {
	o := declareOrders()
	a := rows.As[right](o.Query(), "o")
	count := expr.Count[rows.Alias[right, order]]()
	selected := expr.WhenValue(expr.GtValue(count, 0), expr.AsSelected(count)).When(expr.GtValue(count, 10), expr.AsSelected(expr.ParamOf(count, 10))).Else(expr.AsSelected(expr.ParamOf(count, 0)))
	s := expressionSQL(t, expressionQuery(a, selected, codec.Signed[int64]()))
	if !strings.Contains(s.SQLText, "CASE WHEN (COUNT(*) > $1)") || !reflect.DeepEqual(s.Bindings, []any{int64(0), int64(10), int64(10), int64(0)}) {
		t.Fatal(s.SQLText, s.Bindings)
	}
	nullable := expr.WhenValue(expr.GtValue(count, 0), expr.AsSelected(count)).ElseNull()
	q := expressionQuery(a, expr.CoalesceValue(expr.NullIfValue(selected, expr.AsSelected(expr.ParamOf(count, 0))), expr.AsSelected(expr.ParamOf(count, 0))), codec.Signed[int64]())
	state := &driverState{columns: []string{"value"}, rows: [][]driver.Value{{int64(0)}}}
	got, err := rows.Read(q).All(t.Context(), openTest(t, state))
	if err != nil || len(got) != 1 || got[0].Value != 0 {
		t.Fatal(got, err)
	}
	expressionSQL(t, expressionQuery(a, nullable, codec.Nullable(codec.Signed[int64]())))
	// Explicitly lifting a row condition does not make its column grouped.
	invalid := expr.WhenValue(expr.Grouped(expr.Gt(expr.OrderRow(expr.At(rows.Scope(a), o.MemberID)), 0)), expr.AsSelected(count)).Else(expr.AsSelected(expr.ParamOf(count, 0)))
	state = &driverState{}
	result, err := rows.Read(expressionQuery(a, invalid, codec.Signed[int64]())).All(t.Context(), openTest(t, state))
	if !errors.Is(err, fault.Invalid) || result != nil || state.sql != "" {
		t.Fatal("ungrouped CASE accepted", result, err, state.sql)
	}
}

func TestConditionalsPreserveAllOwnersAndErrors(t *testing.T) {
	o, other := declareOrders(), declareOrders()
	a := rows.As[right](o.Query(), "o")
	own, foreign := expr.At(rows.Scope(a), o.MemberID), expr.At(rows.Scope(a), other.MemberID)
	p := expr.ParamOf(expr.OrderRow(own), 1)
	for name, selected := range map[string]expr.Selected[rows.Alias[right, order], int64]{
		"condition":          expr.AsSelected(expr.When(expr.Eq(foreign, 1), p).Else(p)),
		"result":             expr.AsSelected(expr.When(expr.Eq(own, 1), foreign).Else(p)),
		"fallback":           expr.AsSelected(expr.When(expr.Eq(own, 1), p).Else(foreign)),
		"coalesce_first":     expr.AsSelected(expr.Coalesce(expr.NullableRow(foreign), p)),
		"coalesce_fallback":  expr.AsSelected(expr.Coalesce(expr.ParamOf(expr.NullableRow(own), value.Null[int64]()), foreign)),
		"param":              expr.AsSelected(expr.ParamOf(expr.When(expr.Eq(own, 1), p).Else(foreign), 2)),
		"zero_case":          expr.AsSelected((expr.Case[rows.Alias[right, order], int64]{}).Else(p)),
		"zero_selected_case": (expr.ValueCase[rows.Alias[right, order], int64]{}).Else(expr.AsSelected(p)),
		"nil_coalesce":       expr.AsSelected(expr.Coalesce[rows.Alias[right, order], int64](nil, p)),
	} {
		t.Run(name, func(t *testing.T) {
			state := &driverState{}
			got, err := rows.Read(expressionQuery(a, selected, codec.Signed[int64]())).All(t.Context(), openTest(t, state))
			if !errors.Is(err, fault.Invalid) || got != nil || state.sql != "" {
				t.Fatal("conditional lost invalid operand", got, err, state.sql)
			}
		})
	}
	nested := expr.When(expr.Gt(expr.OrderRow(own), 0), expr.NullableRow(p)).ElseNull()
	state := &driverState{}
	got, err := rows.Read(expressionQuery(a, expr.AsSelected(nested), codec.Nullable(codec.Nullable(codec.Signed[int64]())))).All(t.Context(), openTest(t, state))
	if !errors.Is(err, fault.Invalid) || got != nil || state.sql != "" {
		t.Fatal("CASE nested NULL wrappers", got, err, state.sql)
	}
	invalidNullif := expr.NullIf(expr.NullableRow(p), expr.NullableRow(p))
	state = &driverState{}
	got, err = rows.Read(expressionQuery(a, expr.AsSelected(invalidNullif), codec.Nullable(codec.Nullable(codec.Signed[int64]())))).All(t.Context(), openTest(t, state))
	if !errors.Is(err, fault.Invalid) || got != nil || state.sql != "" {
		t.Fatal("NULLIF nested NULL wrappers", got, err, state.sql)
	}
}

func TestEmptyMembershipRejectsInvalidOperand(t *testing.T) {
	m := declareMembers()
	invalid := expr.Param(m.Name, "\x00")
	q := rows.WhereScalar(rows.SelectScalar(rows.From(m.Query()), expr.AsSelected(expr.Row(expr.Value(m.ID)))), expr.In(invalid))
	if _, err := rows.CompileRead(rows.ReadScalar(q)); !errors.Is(err, fault.Invalid) {
		t.Fatal("empty IN concealed invalid operand", err)
	}
	state := &driverState{}
	if got, err := rows.ReadScalar(q).All(t.Context(), openTest(t, state)); !errors.Is(err, fault.Invalid) || got != nil || state.sql != "" {
		t.Fatal("empty IN reached executor", got, err, state.sql)
	}
}

func TestParameterCaptureAndCodecTypes(t *testing.T) {
	encodings := 0
	c := codec.New(func(v *[2]byte) (driver.Value, error) { encodings++; return v[:], nil }, func(any) (*[2]byte, error) { return nil, nil }).WithParameterType(codec.TypeBytes)
	original := &[2]byte{1, 2}
	p := expr.Constant[member](c, original)
	original[0] = 9
	q := rows.SelectScalar(rows.From(declareMembers().Query()), expr.AsSelected(p))
	first, err := rows.CompileRead(rows.ReadScalar(q))
	if err != nil {
		t.Fatal(err)
	}
	first.Arguments()[0].([]byte)[0] = 8
	raw, err := querycore.CompileRead(rows.SourceOf(q).Node, t.Context(), false, rows.SourceOf(q).Err, true)
	if err != nil {
		t.Fatal(err)
	}
	raw.Bindings[0].([]byte)[0] = 7
	second, err := rows.CompileRead(rows.ReadScalar(q))
	if err != nil || encodings != 1 || !reflect.DeepEqual(second.Arguments(), []any{[]byte{1, 2}}) {
		t.Fatal("parameter capture ownership", second.Arguments(), encodings, err)
	}
	m := declareMembers()
	for _, c := range []codec.Codec[string]{codec.New(func(v string) (driver.Value, error) { return v, nil }, func(any) (string, error) { return "", nil }), codec.String[string]().WithParameterType(255), (codec.Codec[string]{}).WithParameterType(codec.TypeText)} {
		if _, err := rows.CompileRead(rows.ReadScalar(rows.SelectScalar(rows.From(m.Query()), expr.AsSelected(expr.Constant[member](c, "x"))))); !errors.Is(err, fault.Invalid) {
			t.Fatal("invalid parameter metadata", err)
		}
	}
	if _, err := rows.CompileRead(rows.ReadScalar(rows.SelectScalar(rows.From(m.Query()), expr.AsSelected(expr.Param(m.Name, "\x00"))))); !errors.Is(err, fault.Invalid) {
		t.Fatal("invalid parameter value", err)
	}
	if got := codec.Nullable(codec.Signed[int64]().Validated(func(int64) error { return nil })).ParameterType(); got != codec.TypeInteger {
		t.Fatal("adapter lost parameter type", got)
	}
	qbad := rows.WhereScalar(rows.SelectScalar(rows.From(m.Query()), expr.AsSelected(expr.Row(expr.Value(m.ID)))), expr.Eq(expr.ParamOf(expr.NullableRow(expr.Value(m.ID)), value.Null[int64]()), value.Null[int64]()))
	if _, err := rows.CompileRead(rows.ReadScalar(qbad)); !errors.Is(err, fault.Invalid) {
		t.Fatal("literal NULL equality accepted", err)
	}
}
func TestZeroCaseAndDistinctParameterIdentity(t *testing.T) {
	m := declareMembers()
	id := expr.Value(m.ID)
	q := rows.From(m.Query())
	if _, err := rows.CompileRead(rows.ReadScalar(rows.SelectScalar(q, expr.AsSelected((expr.Case[member, int64]{}).When(expr.Eq(id, 1), id).ElseNull())))); err != nil {
		t.Fatal("zero CASE failed to acquire branch", err)
	}
	first := expr.When(expr.Eq(id, 1), expr.Param(m.ID, int64(10))).Else(expr.Param(m.ID, int64(20)))
	s, err := rows.CompileRead(rows.ReadScalar(rows.OrderScalar(rows.DistinctScalar(rows.SelectScalar(q, expr.AsSelected(first))), expr.Asc(expr.OrderRow(first)))))
	if err != nil || !strings.Contains(s.SQL(), "ORDER BY 1 ASC") || len(s.Arguments()) != 3 {
		t.Fatal("DISTINCT CASE rebound parameters", s.SQL(), s.Arguments(), err)
	}
}
func TestConditionalValuePhaseAndBounds(t *testing.T) {
	d := declareMembers()
	source := rows.From(d.Query())
	id := expr.Value(d.ID)
	count := expr.Count[member]()
	grouped := expr.WhenValue(expr.Grouped(expr.Eq(id, 1)), expr.AsSelected(count)).Else(expr.AsSelected(expr.ParamOf(count, 0)))
	if _, err := rows.CompileRead(rows.ReadScalar(rows.GroupByScalar(rows.SelectScalar(source, grouped), expr.Group(id)))); err != nil {
		t.Fatal("grouped condition rejected", err)
	}
	window := expr.RowNumber(expr.WindowFor(rows.ModelScope(d.Query())).OrderBy(expr.Asc(id)))
	wrapped := expr.WhenValue(expr.Grouped(expr.Gt(expr.OrderRow(id), 0)), window).Else(expr.AsSelected(expr.ParamOf(window, 0)))
	if _, err := rows.CompileRead(rows.ReadScalar(rows.SelectScalar(source, wrapped))); err != nil {
		t.Fatal(err)
	}
	if _, err := rows.CompileRead(rows.ReadScalar(rows.SelectScalar(source, expr.Lag(wrapped, 1, expr.WindowFor(rows.ModelScope(d.Query())))))); !errors.Is(err, fault.Invalid) {
		t.Fatal("CASE concealed nested window", err)
	}
	wrappedNode := expr.FoundrySelected(wrapped, sqlowner.Expressions()).Node
	node := rows.SourceOf(source).Node
	node.Selections = []querycore.SelectItem{{Expression: querycore.AggregateNode{Kind: querycore.CountAll}}}
	comparison := func(v querycore.ValueExpression) querycore.Expression {
		return querycore.BinaryComparison{Left: v, Right: querycore.ParameterNode{Kind: codec.TypeInteger, Value: querycore.RetainLiteral(int64(1))}, Operator: querycore.Equal}
	}
	node.Having = []querycore.Expression{comparison(wrappedNode)}
	if _, err := querycore.CompileRead(node, t.Context(), false, nil, true); !errors.Is(err, fault.Invalid) {
		t.Fatal("CASE concealed window in HAVING", err)
	}
	cyclic := querycore.ConditionalNode{Kind: querycore.CoalesceValues, Arguments: make([]querycore.ValueExpression, 1)}
	cyclic.Arguments[0] = cyclic
	for name, v := range map[string]querycore.ValueExpression{
		"empty CASE": querycore.CaseNode{}, "empty coalesce": querycore.ConditionalNode{Kind: querycore.CoalesceValues}, "invalid NULLIF": querycore.ConditionalNode{Kind: querycore.NullIfValues, Arguments: []querycore.ValueExpression{querycore.FieldRef{Table: "members", Column: "id"}}},
		"nested aggregate": querycore.ConditionalNode{Kind: querycore.CoalesceValues, Arguments: []querycore.ValueExpression{querycore.AggregateNode{Kind: querycore.CountAll}}},
		"nested window":    querycore.ConditionalNode{Kind: querycore.CoalesceValues, Arguments: []querycore.ValueExpression{querycore.WindowNode{Kind: querycore.RowNumberWindow}}}, "cycle": cyclic,
		"bound": querycore.ConditionalNode{Kind: querycore.CoalesceValues, Arguments: make([]querycore.ValueExpression, querycore.MaxExpressionNodes+1)},
	} {
		t.Run(name, func(t *testing.T) {
			n := rows.SourceOf(source).Node
			n.Selections = []querycore.SelectItem{{Expression: querycore.FieldRef{Table: "members", Column: "id"}}}
			n.Predicates = []querycore.Expression{comparison(v)}
			if _, err := querycore.CompileRead(n, t.Context(), false, nil, true); !errors.Is(err, fault.Invalid) {
				t.Fatal("invalid row conditional", err)
			}
			if name == "cycle" || name == "bound" {
				n.Predicates = nil
				n.Selections = []querycore.SelectItem{{Expression: v}}
				if _, err := querycore.CompileRead(n, t.Context(), false, nil, true); !errors.Is(err, fault.Invalid) {
					t.Fatal("invalid selected conditional", err)
				}
			}
		})
	}
}

func TestConditionalRejectsNestedNullability(t *testing.T) {
	m := declareMembers()
	id := expr.Value(m.ID)
	for _, v := range []expr.Selected[member, value.Nullable[value.Nullable[int64]]]{expr.AsSelected(expr.When(expr.Eq(id, 1), expr.NullableRow(id)).ElseNull()), expr.AsSelected(expr.NullIf(expr.NullableRow(id), expr.NullableRow(id)))} {
		state := &driverState{}
		if _, err := rows.ReadScalar(rows.SelectScalar(rows.From(m.Query().Limit(0)), v)).All(t.Context(), openTest(t, state)); !errors.Is(err, fault.Invalid) || state.sql != "" {
			t.Fatal("nested NULL wrapper accepted", err, state.sql)
		}
	}
}

func TestConstantCaseAndScopedRowParameterParity(t *testing.T) {
	d := declareAggregateRecords()
	source := rows.As[left](d.Query(), "a")
	condition := expr.Eq(expr.At(rows.Scope(source), d.Exact), 1)
	scoped := expr.At(rows.Scope(source), d.Exact)
	before := expr.When(condition, expr.ParamOf(expr.AsSelected(expr.Row(scoped)), int64(2))).Else(expr.ParamOf(expr.AsSelected(expr.Row(scoped)), int64(0)))
	after := expr.When(condition, expr.Constant[rows.Alias[left, aggregateRecord]](codec.Signed[int64](), 2)).Else(expr.ParamOf(expr.Row(scoped), 0))
	a := expressionSQL(t, expressionQuery(source, expr.AsSelected(before), codec.Signed[int64]()))
	b := expressionSQL(t, expressionQuery(source, expr.AsSelected(after), codec.Signed[int64]()))
	if a.SQLText != b.SQLText || !reflect.DeepEqual(a.Bindings, b.Bindings) {
		t.Fatal("CASE SQL/bindings changed")
	}
	// Boolean constants need no unrelated Boolean column.
	flag := expr.When(condition, expr.Constant[rows.Alias[left, aggregateRecord]](codec.Bool[bool](), true)).Else(expr.Constant[rows.Alias[left, aggregateRecord]](codec.Bool[bool](), false))
	statement := expressionSQL(t, expressionQuery(source, expr.AsSelected(flag), codec.Bool[bool]()))
	if !reflect.DeepEqual(statement.Bindings, []any{int64(1), true, false}) {
		t.Fatalf("Boolean CASE bindings: %#v", statement.Bindings)
	}
}
