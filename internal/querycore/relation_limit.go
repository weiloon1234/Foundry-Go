package querycore

import (
	"database/sql/driver"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
	"slices"
	"strconv"
	"strings"
)

// relationKeySource retains a codec-bound batch and a zero-row type witness.
// The independent witness deliberately carries no application scopes.
type relationKeySource struct {
	empty SelectNode
	keys  Comparison
}

func (s *relationKeySource) validate() error {
	zero, limited := s.empty.Limit.Get()
	field, fieldOK := s.keys.Operand.(FieldRef)
	if !limited || zero != 0 || !fieldOK || len(s.empty.Joins) != 0 || len(s.empty.Predicates) != 0 || len(s.empty.Orders) != 0 || s.empty.Offset != 0 || len(s.empty.Selections) != 1 || s.empty.Source.Query != nil || s.empty.Source.relationKeys != nil || s.empty.Source.Set != nil || s.empty.Source.Cte != nil || s.empty.Source.Self != nil || s.keys.Operator != In || len(ComparisonValues(s.keys.Values)) > MaxMembershipValues {
		return safeerror.NewFault(fault.Invalid, "invalid relation key source")
	}
	selected, ok := s.empty.Selections[0].Expression.(FieldRef)
	if !ok || selected != field || field.Table != s.empty.Source.Name() {
		return safeerror.NewFault(fault.Invalid, "relation key witness does not match its column")
	}
	return nil
}

func (c *Compiler) relationKeysSQL(source TableSource) (string, error) {
	s := source.relationKeys
	if err := s.validate(); err != nil {
		return "", err
	}
	bound, err := s.keys.bindValues()
	if err != nil {
		return "", err
	}
	// The same choice as ordinary membership: one array literal, else one
	// parameter per key.
	literal, array := ArrayLiteral(s.keys.Kind, bound)
	var parameters []string
	if array {
		bound = []driver.Value{literal}
	}
	for _, key := range bound {
		parameter, err := c.Parameter(key)
		if err != nil {
			return "", err
		}
		parameters = append(parameters, parameter)
	}
	witness, err := c.SelectSQL(s.empty)
	if err != nil {
		return "", err
	}
	input := "ARRAY(" + witness + ")"
	if array {
		input = "COALESCE(" + parameters[0] + ", " + input + ")"
	} else if len(parameters) > 0 {
		parameters[0] = "COALESCE(" + parameters[0] + ", (" + witness + "))"
		input = "ARRAY[" + strings.Join(parameters, ", ") + "]"
	}
	// SQL equality may merge keys that the caller's Go representation keeps
	// distinct. Keep the earliest ordinal so no ordering capability is needed.
	return `(SELECT "u"."key", min("u"."n") AS "position", count(*) AS "members" FROM unnest(` + input + `) WITH ORDINALITY AS "u"("key", "n") GROUP BY "u"."key") AS ` + Quoted(source.Alias), nil
}

// LimitRelationSelect limits each distinct codec-bound key before the shared row budget.
// Example: node, err = LimitRelationSelect(node, keys, 50, 10001).
func LimitRelationSelect(node SelectNode, keys Comparison, limit, budget int) (SelectNode, error) {
	foreign, ok := keys.Operand.(FieldRef)
	if !ok || limit < 1 || budget < 1 {
		return SelectNode{}, safeerror.NewFault(fault.Invalid, "invalid relation limit")
	}
	witness := node.Source
	if witness.Name() != foreign.Table {
		witness = TableSource{}
		for _, join := range node.Joins {
			if join.Source.Name() == foreign.Table {
				witness = join.Source
				break
			}
		}
	}
	if witness.Table == "" {
		return SelectNode{}, safeerror.NewFault(fault.Invalid, "relation key requires a physical column")
	}
	names, err := NamesInSelects(node)
	if err != nil {
		return SelectNode{}, err
	}
	keyAlias, resultAlias := names.Allocate("foundry_keys"), names.Allocate("foundry_limited")
	empty := SelectNode{Source: witness, Selections: []SelectItem{{Expression: foreign}}, Limit: value.Set(0)}
	keyColumns := []Column{{Name: "key"}, {Name: "position"}, {Name: "members"}}
	source := TableSource{Alias: keyAlias, Columns: keyColumns, relationKeys: &relationKeySource{empty: empty, keys: keys}}
	node.Predicates = append(slices.Clone(node.Predicates), BinaryComparison{Left: foreign, Right: FieldRef{Table: keyAlias, Column: "key"}, Operator: Equal})
	node.Limit = value.Set(limit)
	node.Selections = slices.Clone(node.Selections)
	var columns []Column
	var selected []SelectItem
	for i := range node.Selections {
		alias := "foundry_value_" + strconv.Itoa(i)
		node.Selections[i].Alias = alias
		columns = append(columns, Column{Name: alias})
		selected = append(selected, SelectItem{Expression: FieldRef{Table: resultAlias, Column: alias}})
	}
	selected = append(selected,
		SelectItem{Expression: FieldRef{Table: keyAlias, Column: "position"}},
		SelectItem{Expression: FieldRef{Table: keyAlias, Column: "members"}})
	orders := []OrderNode{{Expression: FieldRef{Table: keyAlias, Column: "position"}}}
	for i, order := range node.Orders {
		alias := "foundry_order_" + strconv.Itoa(i)
		node.Selections = append(node.Selections, SelectItem{Expression: order.Expression, Alias: alias})
		columns = append(columns, Column{Name: alias})
		order.Expression = FieldRef{Table: resultAlias, Column: alias}
		orders = append(orders, order)
	}
	return SelectNode{Source: source, Selections: selected, Joins: []JoinNode{{Kind: CrossJoin, Source: TableSource{Query: &node, Alias: resultAlias, Columns: columns}, Lateral: &ScopeRequirement{Sources: map[string][]Column{keyAlias: keyColumns}}}}, Orders: orders, Limit: value.Set(budget)}, nil
}
