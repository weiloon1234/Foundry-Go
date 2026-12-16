package orm

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/fault"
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

// These texts follow main at 62001eee49dced20da8d492a2e332763b16c6529:
// relation_loading.go, relation_join_plan.go, query_core.go, soft_delete_scope.go
// and relation_join.go, inspected with git show main:<path>.
func TestUnlimitedRelationBatchSQLFromMain(t *testing.T) {
	p := people()
	for _, tc := range []struct {
		name string
		rel  HasMany[relationPerson, relationPerson]
		want string
	}{
		{"direct", HasManyOf(p.Reports, p.ID, p.ManagerID), `SELECT "people"."id", "people"."manager_id", "people"."name", "people"."deleted_at" FROM "people" WHERE ("people"."manager_id" = ANY($1)) AND ("people"."deleted_at" IS NULL) ORDER BY "people"."id" ASC LIMIT $2`},
		{"through", HasManyThroughOf(p.Reports, JoinKeys(p.ID, p.ManagerID), JoinKeys(p.ID, p.ManagerID)), `SELECT "people"."id", "people"."manager_id", "people"."name", "people"."deleted_at", "foundry_through"."manager_id" AS "foundry_parent_key" FROM "people" INNER JOIN "people" AS "foundry_through" ON ("people"."manager_id" = "foundry_through"."id") WHERE ("people"."deleted_at" IS NULL) AND ("foundry_through"."deleted_at" IS NULL) AND ("foundry_through"."manager_id" = ANY($1)) ORDER BY "people"."id" ASC LIMIT $2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var statements []string
			db := testDB(t, testConnector{statements: &statements, columns: personColumns})
			_, err := LoadFrom(t.Context(), db, p.Query().With(tc.rel), []relationPerson{{ID: 1}, {ID: 2}})
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 1 || statements[0] != tc.want {
				t.Fatalf("unlimited batch SQL changed: %v", statements)
			}
		})
	}
}

func TestLimitedRelationRowIdentity(t *testing.T) {
	p := people()
	for _, through := range []bool{false, true} {
		rel := HasManyOf(p.Reports, p.ID, p.ManagerID)
		if through {
			rel = HasManyThroughOf(p.Reports, JoinKeys(p.ID, p.ManagerID), JoinKeys(p.ID, p.ManagerID))
		}
		for _, tc := range []struct {
			name                   string
			key, position, members int64
			valid                  bool
		}{
			{"valid", 2, 2, 1, true}, {"collapsed", 1, 1, 2, false}, {"mismatch", 2, 1, 1, false}, {"zero_position", 1, 0, 1, false}, {"outside_batch", 1, 3, 1, false}, {"zero_members", 1, 1, 0, false},
		} {
			t.Run(fmt.Sprintf("through_%v/%s", through, tc.name), func(t *testing.T) {
				columns := append(append([]string{}, personColumns...), "parent_key", "position", "members")
				db := testDB(t, testConnector{columns: columns, values: [][]driver.Value{{int64(3), tc.key, "child", nil, tc.key, tc.position, tc.members}}})
				parents := []relationPerson{{ID: 1}, {ID: 2}}
				got, err := LoadFrom(t.Context(), db, p.Query().With(rel.Limit(1)), parents)
				if tc.valid {
					if err != nil || len(got) != 2 {
						t.Fatal(err)
					}
					children, loaded := got[1].Reports.Get()
					if !loaded || len(children) != 1 || children[0].ID != 3 {
						t.Fatal("valid metadata not attached")
					}
				} else if !errors.Is(err, fault.Invalid) || got != nil || !strings.Contains(err.Error(), "related row key does not match requested keys; check key equality semantics") {
					t.Fatal("invalid metadata accepted", err)
				}
				for _, parent := range parents {
					if parent.Reports.IsLoaded() {
						t.Fatal("caller mutated")
					}
				}
			})
		}
	}
}
