package rows_test

import (
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestCountEachReadsAllNumbersWithOneStatement(t *testing.T) {
	m := declareMembers()
	state := &driverState{columns: []string{"count_1", "count_2", "count_3", "count_4"}, rows: [][]driver.Value{{int64(3), int64(1), int64(8), int64(8)}}}
	var ada, unnamed, all int64
	total, err := rows.CountEach(t.Context(), openTest(t, state), m.Query().Where(orm.Ne(m.ID, 10)).OrderBy(orm.Asc(m.Name)),
		rows.CountWhere(&ada, expr.ModelPredicate(orm.Eq(m.Name, "Ada")), expr.ModelPredicate(orm.Ne(m.ID, 90))),
		rows.CountWhere(&unnamed, expr.ModelPredicate(orm.IsNull(m.Nickname))), rows.CountWhere[member](&all))
	if err != nil || total != 8 || ada != 3 || unnamed != 1 || all != 8 {
		t.Fatal(total, ada, unnamed, all, err)
	}
	want := `SELECT COUNT(*) FILTER (WHERE ("members"."name" = $1) AND ("members"."id" <> $2)) AS "count_1", ` +
		`COUNT(*) FILTER (WHERE ("members"."nickname" IS NULL)) AS "count_2", COUNT(*) AS "count_3", COUNT(*) AS "count_4" FROM "members" WHERE ("members"."id" <> $3)`
	if state.sql != want {
		t.Fatalf("\n got %s\nwant %s", state.sql, want)
	}
	arguments := make([]any, len(state.arguments))
	for i, argument := range state.arguments {
		arguments[i] = argument.Value
	}
	if !reflect.DeepEqual(arguments, []any{"Ada", int64(90), int64(10)}) || !state.closed {
		t.Fatal(arguments, state.closed)
	}
}

func TestCountEachRefusesBeforeSQLAndKeepsNumbers(t *testing.T) {
	m, other := declareMembers(), declareMembers()
	number := int64(7)
	list := func(counters ...rows.Counter[member]) []rows.Counter[member] { return counters }
	for name, tc := range map[string]struct {
		query    orm.Query[member]
		counters []rows.Counter[member]
		text     string
	}{
		"limit":           {m.Query().Limit(5), list(rows.CountWhere[member](&number)), "remove Limit and Offset"},
		"offset":          {m.Query().Offset(5), list(rows.CountWhere[member](&number)), "remove Limit and Offset"},
		"no counter":      {m.Query(), nil, "at least one CountWhere"},
		"no destination":  {m.Query(), list(rows.CountWhere[member](&number), rows.CountWhere[member](nil)), "non-nil destination"},
		"zero counter":    {m.Query(), list(rows.Counter[member]{}), "non-nil destination"},
		"other table":     {m.Query(), list(rows.CountWhere(&number, expr.ModelPredicate(orm.Eq(other.Name, "Ada")))), ""},
		"zero query":      {orm.Query[member]{}, list(rows.CountWhere[member](&number)), ""},
		"empty condition": {m.Query(), list(rows.CountWhere(&number, expr.ModelPredicate(orm.Predicate[member]{}))), ""},
	} {
		state := &driverState{columns: []string{"count_1", "count_2"}, rows: [][]driver.Value{{int64(1), int64(2)}}}
		total, err := rows.CountEach(t.Context(), openTest(t, state), tc.query, tc.counters...)
		if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), tc.text) || state.sql != "" || total != 0 || number != 7 {
			t.Fatal(name, total, number, err, state.sql)
		}
	}
	state := &driverState{columns: []string{"count_1", "count_2"}, rows: [][]driver.Value{{int64(1), int64(2)}}, closeErr: errors.New("connection lost")}
	if total, err := rows.CountEach(t.Context(), openTest(t, state), m.Query(), rows.CountWhere[member](&number)); err == nil || total != 0 || number != 7 {
		t.Fatal("failed read changed a number", total, number, err)
	}
}
