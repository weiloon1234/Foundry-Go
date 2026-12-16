package querycore

import (
	"database/sql/driver"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"reflect"
	"strings"
	"testing"
)

func limitedTestNode(t *testing.T, through bool) SelectNode {
	t.Helper()
	columns := []Column{{Name: "id"}, {Name: "fk"}}
	node := SelectNode{Source: TableSource{Table: "targets", Columns: columns}, Selections: ColumnSelections("targets", columns), Orders: []OrderNode{{Expression: FieldRef{"targets", "id"}, Descending: true}}}
	key := FieldRef{"targets", "fk"}
	if through {
		node = RelationHopJoin(node, "targets", key, TableSource{Table: "hops", Columns: columns}, nil, FieldRef{"hops", "id"})
		key = FieldRef{RelationHopAlias, "fk"}
	}
	result, err := LimitRelationSelect(node, Comparison{Operand: key, Operator: In, Kind: codec.TypeInteger, Values: RetainComparisonValues([]any{int64(1), int64(2)}), Bind: func(v any) (driver.Value, error) { return v, nil }}, 2, 101)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLimitedRelationSQL(t *testing.T) {
	for _, through := range []bool{false, true} {
		node := limitedTestNode(t, through)
		c := Compiler{}
		sql, err := c.CompileSelect(node)
		if err != nil {
			t.Fatal(err)
		}
		witness := `SELECT "targets"."fk" FROM "targets" LIMIT $2`
		if through {
			witness = `SELECT "foundry_through"."fk" FROM "hops" AS "foundry_through" LIMIT $2`
		}
		for _, part := range []string{`unnest(COALESCE($1, ARRAY(` + witness + `)))`, `CROSS JOIN LATERAL`, `ORDER BY "targets"."id" DESC LIMIT $3`, `ORDER BY "foundry_keys"."position" ASC, "foundry_limited"."foundry_order_0" DESC LIMIT $4`} {
			if !strings.Contains(sql, part) {
				t.Fatalf("missing %s in %s", part, sql)
			}
		}
		if !reflect.DeepEqual(c.Arguments, []any{"{1,2}", int64(0), int64(2), int64(101)}) {
			t.Fatalf("bindings: %#v", c.Arguments)
		}
	}
}

func TestRelationKeySourceTraversalAndValidation(t *testing.T) {
	node := limitedTestNode(t, false)
	var tables []string
	walk := SelectWalk{Source: func(s TableSource, _ int) {
		if s.Table != "" {
			tables = append(tables, s.Table)
		}
	}}
	walk.SelectNode(node, 0)
	if walk.Err != nil || len(tables) != 2 {
		t.Fatalf("witness missing from traversal: %v %v", tables, walk.Err)
	}
	if _, err := ValidateLockSources(node, []string{node.Source.Name()}, true, 0); err == nil {
		t.Fatal("key list accepted a row lock")
	}
	keyOnly := node
	keyOnly.Selections = []SelectItem{{Expression: FieldRef{Table: node.Source.Name(), Column: "key"}}}
	sensitivity, err := SelectSensitivity(keyOnly)
	if err != nil || len(sensitivity) != 1 || !sensitivity[0] {
		t.Fatal("key sensitivity lost", sensitivity, err)
	}
	broken := node
	broken.Source.Table = "unexpected"
	if _, err := new(Compiler).CompileSelect(broken); err == nil {
		t.Fatal("mixed source accepted")
	}
	// The witness is an independent physical source, unaffected by outer renames.
	renamed := RequalifyCorrelation(Subquery{Node: node, Correlation: &ScopeRequirement{Sources: map[string][]Column{"parent": {{Name: "id"}}}}}, "renamed")
	if renamed.Err != nil || renamed.Node.Source.relationKeys.empty.Source.Table != "targets" {
		t.Fatal("type witness changed")
	}
}

func TestLimitedRelationGoldenAndShape(t *testing.T) {
	node := limitedTestNode(t, false)
	c := Compiler{}
	c.TrackShape()
	template, err := c.CompileSelect(node)
	if err != nil {
		t.Fatal(err)
	}
	statement := c.Statement(template)
	const want = `SELECT "foundry_limited"."foundry_value_0", "foundry_limited"."foundry_value_1", "foundry_keys"."position", "foundry_keys"."members" FROM (SELECT "u"."key", min("u"."n") AS "position", count(*) AS "members" FROM unnest(COALESCE($1, ARRAY(SELECT "targets"."fk" FROM "targets" LIMIT $2))) WITH ORDINALITY AS "u"("key", "n") GROUP BY "u"."key") AS "foundry_keys" CROSS JOIN LATERAL (SELECT "targets"."id" AS "foundry_value_0", "targets"."fk" AS "foundry_value_1", "targets"."id" AS "foundry_order_0" FROM "targets" WHERE ("targets"."fk" = "foundry_keys"."key") ORDER BY "targets"."id" DESC LIMIT $3) AS "foundry_limited" ORDER BY "foundry_keys"."position" ASC, "foundry_limited"."foundry_order_0" DESC LIMIT $4`
	if statement.SQLText != want {
		t.Fatalf("SQL mismatch\n%s", statement.SQLText)
	}
	shape := want
	for _, p := range []string{"$1", "$2", "$3", "$4"} {
		shape = strings.ReplaceAll(shape, p, "?")
	}
	if statement.Shape != shape {
		t.Fatalf("shape mismatch: %s", statement.Shape)
	}
	if !reflect.DeepEqual(statement.Bindings, c.Arguments) {
		t.Fatal("statement lost key bindings")
	}
}

func TestUnlimitedRelationSQLUnchanged(t *testing.T) {
	columns := []Column{{Name: "id"}, {Name: "fk"}}
	node := SelectNode{Source: TableSource{Table: "targets", Columns: columns}, Selections: ColumnSelections("targets", columns), Orders: []OrderNode{{Expression: FieldRef{"targets", "id"}}}}
	sql, err := new(Compiler).CompileSelect(node)
	const want = `SELECT "targets"."id", "targets"."fk" FROM "targets" ORDER BY "targets"."id" ASC`
	if err != nil || sql != want {
		t.Fatal(sql, err)
	}
}

func TestLimitedRelationScalarFallback(t *testing.T) {
	for _, tc := range []struct {
		kind   codec.ParameterType
		values []any
	}{
		{codec.TypeFloat, []any{float64(1.5), float64(2.5)}},
		{codec.TypeBytes, []any{[]byte{1}, []byte{2}}},
		{codec.TypeInterval, []any{"1 day", "2 days"}},
		{codec.ParameterType(0), []any{"a", "b"}},
	} {
		node := limitedTestNode(t, false)
		node.Source.relationKeys.keys.Kind = tc.kind
		node.Source.relationKeys.keys.Values = RetainComparisonValues(tc.values)
		c := Compiler{}
		sql, err := c.CompileSelect(node)
		if err != nil {
			t.Fatal(err)
		}
		want := `unnest(ARRAY[COALESCE($1, (SELECT "targets"."fk" FROM "targets" LIMIT $3)), $2]) WITH ORDINALITY`
		if !strings.Contains(sql, want) {
			t.Fatal(sql)
		}
		if !reflect.DeepEqual(c.Arguments[:2], tc.values) {
			t.Fatalf("scalar bindings changed: %v", c.Arguments)
		}
	}
}
