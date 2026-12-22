package querycore

import "testing"

func TestEffectivePredicatesNeverShareSpareCapacity(t *testing.T) {
	first, second := FieldRef{Table: "records", Column: "first"}, FieldRef{Table: "records", Column: "second"}
	shared := make([]Expression, 1, 4)
	shared[0] = Comparison{Operand: FieldRef{Table: "records", Column: "id"}, Operator: IsNotNull}
	q := QueryCore{Table: "records", Predicates: shared}
	one := append(q.EffectivePredicates(), Comparison{Operand: first, Operator: IsNull})
	two := append(q.EffectivePredicates(), Comparison{Operand: second, Operator: IsNull})
	if one[1].(Comparison).Operand != first || two[1].(Comparison).Operand != second {
		t.Fatal("two compilations of one query wrote into the same predicate slot")
	}
}
