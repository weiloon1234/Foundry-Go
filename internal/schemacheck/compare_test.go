package schemacheck

import (
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/codec"
)

func field(column string, kind codec.ParameterType, nullable bool) Field {
	f := Field{Column: column, Name: strings.ToUpper(column), Type: "string", Inner: "string", Nullable: nullable, Kind: kind}
	if nullable {
		f.Type = "value.Nullable[string]"
	}
	return f
}

func live(name, base string, notNull bool) Column {
	return Column{Name: name, Type: base, Base: base, Modifier: -1, NotNull: notNull}
}

func key(name, base string) Column {
	c := live(name, base, true)
	c.Primary = true
	return c
}

func TestCompareAcceptsMatchingAndExtraOptionalColumns(t *testing.T) {
	model := Model{Table: "admins", Name: "Admin", Primary: "id", Fields: []Field{
		field("id", codec.TypeUUID, false), field("email", codec.TypeText, false), field("note", codec.TypeText, true),
	}}
	filled := live("created_by", "text", true)
	filled.Filled = true
	relation := Relation{Kind: "r", Columns: []Column{key("id", "uuid"), live("email", "varchar", true), live("note", "text", false), live("extra", "text", false), filled}}
	if got := Compare([]Model{model}, []Relation{relation}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCompareReportsEveryDifferenceSorted(t *testing.T) {
	model := Model{Table: "admins", Name: "Admin", Primary: "id", Fields: []Field{
		field("id", codec.TypeUUID, false), field("email", codec.TypeText, false), field("note", codec.TypeText, true),
		field("age", codec.TypeInteger, false), field("gone", codec.TypeText, false),
	}}
	relation := Relation{Kind: "r", Columns: []Column{
		live("id", "uuid", true), live("email", "text", false), live("note", "text", true), live("age", "text", true), live("legacy", "text", true),
	}}
	other := Model{Table: "absent", Name: "Absent", Primary: "id"}
	got := Compare([]Model{model, other}, []Relation{relation, {}})
	want := []string{
		"absent: missing table", "admins.age: column type text cannot", "admins.email: column allows NULL",
		"admins.gone: missing column", "admins.id: the table has no primary key", "admins.legacy: column is NOT NULL without a default",
		"admins.note: column is NOT NULL but",
	}
	if len(got) != len(want) || !slices.IsSorted(got) {
		t.Fatal(strings.Join(got, "\n"))
	}
	for i, prefix := range want {
		if !strings.HasPrefix(got[i], prefix) {
			t.Errorf("line %d: %q, want prefix %q", i, got[i], prefix)
		}
	}
	if exact := "admins.email: column allows NULL but the model field Admin.EMAIL is string; use value.Nullable[string] or add NOT NULL"; got[2] != exact {
		t.Error(got[2])
	}
}

func TestCompareTypeJudgement(t *testing.T) {
	numeric := int64(10<<16 | 2 + 4)
	for _, test := range []struct {
		name     string
		kind     codec.ParameterType
		base     string
		modifier int64
		report   bool
	}{
		{"unknown codec", 0, "bool", -1, false},
		{"unknown column type", codec.TypeInteger, "", -1, false},
		{"unjudged builtin", codec.TypeInteger, "inet", -1, false},
		{"text in timestamp", codec.TypeText, "timestamptz", -1, true},
		{"integer in numeric", codec.TypeInteger, "numeric", -1, false},
		{"integer in scaled numeric", codec.TypeInteger, "numeric", numeric, true},
		{"float in numeric", codec.TypeFloat, "numeric", -1, true},
		{"instant in timestamp", codec.TypeDateTime, "timestamp", -1, false},
		{"instant in text", codec.TypeDateTime, "text", -1, true},
		{"json in text", codec.TypeJSON, "text", -1, false},
		{"uuid in bigint", codec.TypeUUID, "int8", -1, true},
	} {
		model := Model{Table: "t", Name: "T", Primary: "v", Fields: []Field{field("v", test.kind, false)}}
		column := key("v", test.base)
		column.Modifier = test.modifier
		got := Compare([]Model{model}, []Relation{{Kind: "r", Columns: []Column{column}}})
		if (len(got) != 0) != test.report {
			t.Errorf("%s: %q", test.name, got)
		}
	}
}

func TestCompareRelationKindsAndKeys(t *testing.T) {
	model := Model{Table: "t", Name: "T", Primary: "id", Fields: []Field{field("id", codec.TypeUUID, false)}}
	composite := []Column{key("id", "uuid"), key("day", "date")}
	composite[1].Filled = true
	for _, test := range []struct {
		name     string
		relation Relation
		lines    int
	}{
		{"view has no constraints", Relation{Kind: "v", Columns: []Column{live("id", "uuid", false), live("x", "text", false)}}, 0},
		{"composite key", Relation{Kind: "r", Columns: composite}, 1},
		{"partitioned composite key", Relation{Kind: "p", Columns: composite}, 0},
		{"index", Relation{Kind: "i"}, 1},
	} {
		if got := Compare([]Model{model}, []Relation{test.relation}); len(got) != test.lines {
			t.Errorf("%s: %q", test.name, got)
		}
	}
}
