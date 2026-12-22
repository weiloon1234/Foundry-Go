package querycore

import (
	"reflect"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// A canonical value uses the shared compiler with local parameter numbering.
// Bound values participate in identity; SQL text alone is insufficient.
type PlannedValue struct {
	// Sql is the value compiled by itself, with parameters numbered from $1.
	Sql string
	// Arguments are the values bound to those parameters, in order.
	Arguments []any
	// Shape is the statement-shape rendering of Sql; empty when the compiler tracks no shape.
	Shape string
}

func (c *Compiler) PlanValue(v ValueExpression) (PlannedValue, error) {
	probe := *c
	probe.Arguments = nil
	probe.Keys = nil
	text, err := probe.SelectedExpression(v, nil, false)
	c.SelectNodes, c.ExpressionNodes = probe.SelectNodes, probe.ExpressionNodes
	c.ScalarSQLBytes = probe.ScalarSQLBytes
	compiled := probe.Statement(text)
	return PlannedValue{Sql: compiled.SQLText, Arguments: probe.Arguments, Shape: compiled.Shape}, err
}

type ValueIndex struct {
	// Values are the added values; Add and Find report positions in it.
	Values []PlannedValue
	// Slots lists, for each SQL text, the positions in Values that have it.
	Slots map[string][]int
	// Comparisons counts the candidates Find has compared; above MaxExpressionNodes it fails.
	Comparisons int
	// Arguments counts the bound values Find has compared; above MaxParameters it fails.
	Arguments int
}

func (x *ValueIndex) Add(p PlannedValue) int {
	if x.Slots == nil {
		x.Slots = make(map[string][]int)
	}
	i := len(x.Values)
	x.Values = append(x.Values, p)
	x.Slots[p.Sql] = append(x.Slots[p.Sql], i)
	return i
}

func (x *ValueIndex) Find(p PlannedValue) (int, bool, error) {
	for _, i := range x.Slots[p.Sql] {
		x.Comparisons++
		x.Arguments += len(p.Arguments)
		if x.Comparisons > MaxExpressionNodes || x.Arguments > MaxParameters {
			return 0, false, safeerror.NewFault(fault.Invalid, "expression matching exceeds its resource bound")
		}
		if slices.EqualFunc(x.Values[i].Arguments, p.Arguments, reflect.DeepEqual) {
			return i, true, nil
		}
	}
	return 0, false, nil
}
