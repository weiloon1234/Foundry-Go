package orm

import (
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"strings"
	"testing"
)

func TestRelationLimitDeclarations(t *testing.T) {
	p := people()
	base := HasManyOf(p.Reports, p.ID, p.ManagerID)
	for _, n := range []int{-1, 0, 10001} {
		if err := Check(p, base.Limit(n)); err == nil {
			t.Fatalf("accepted %d", n)
		}
	}
	if err := Check(p, base.Limit(2)); err != nil {
		t.Fatal(err)
	}
	if base.plan.perParentLimit != 0 {
		t.Fatal("mutated original")
	}
	if err := RelatedUnique(base.Limit(2), p.ID).Validate(); err == nil {
		t.Fatal("limited lookup accepted")
	}
	plain, err := Compile(p.Query().Where(Has(base)))
	if err != nil {
		t.Fatal(err)
	}
	limited, err := Compile(p.Query().Where(Has(base.Limit(2))))
	if err != nil {
		t.Fatal(err)
	}
	if plain.SQL() != limited.SQL() {
		t.Fatal("limit changed existence SQL")
	}
	node, err := relationSelect(base.plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := new(querycore.Compiler).CompileSelect(node)
	if err != nil || strings.Contains(sql, "LATERAL") {
		t.Fatal(sql, err)
	}
}

func TestLimitedAggregateRefused(t *testing.T) {
	a := aggregateModels()
	source := HasManyOf(a.Children, a.Key(), a.ParentID).Limit(2)
	if err := Check(a, a.Count.Using(aggregateCount(source, sqlowner.Expressions()))); err == nil {
		t.Fatal("limited aggregate accepted")
	}
}
