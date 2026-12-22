// Package schemacheck compares declared model tables with the PostgreSQL
// catalogue. Compare is pure; Read is the thin catalogue query behind it.
package schemacheck

import (
	"fmt"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/database/codec"
)

// Model is one declared table as its model describes it.
type Model struct {
	Table   string // declared name, optionally schema-qualified
	Name    string // Go model type name
	Primary string // primary key column
	Fields  []Field
}

// Field is one persisted model field. A zero Kind means the codec does not
// declare its SQL representation, so its column type is not judged.
type Field struct {
	Column   string
	Name     string // Go field name
	Type     string // Go field type
	Inner    string // Type without value.Nullable
	Nullable bool
	Kind     codec.ParameterType
}

// Relation is what the catalogue holds for one Model. An empty Kind means the
// name resolves to nothing; otherwise it is pg_class.relkind.
type Relation struct {
	Kind    string
	Columns []Column
}

// Column is one live column, with domains resolved to their base type.
type Column struct {
	Name     string
	Type     string // formatted declared type
	Base     string // pg_catalog type name, or empty for any other type
	Modifier int64  // pg_attribute.atttypmod of the base type
	NotNull  bool
	Filled   bool // default, identity or generated
	Primary  bool
}

// The builtin scalar types whose compatibility is known. Every other type
// (extension, enum, array, composite) is left unjudged.
var judged = []string{
	"bool", "int2", "int4", "int8", "float4", "float8", "numeric", "text", "varchar", "bpchar", "uuid",
	"date", "time", "timetz", "timestamp", "timestamptz", "bytea", "interval", "json", "jsonb",
}

type representation struct {
	column   string   // suggested column type
	accepted []string // judged types the codec can both read and write
}

func textual(column string, more ...string) representation {
	return representation{column, append([]string{column, "text", "varchar", "bpchar"}, more...)}
}

var representations = map[codec.ParameterType]representation{
	codec.TypeBoolean: {"boolean", []string{"bool"}},
	codec.TypeInteger: {"bigint", []string{"int2", "int4", "int8", "numeric"}},
	codec.TypeFloat:   {"double precision", []string{"float4", "float8"}},
	// The driver returns these as text or bytes; booleans, integers, floats,
	// dates and timestamps arrive as other Go types and cannot be read.
	codec.TypeText:          textual("text", "uuid", "numeric", "time", "timetz", "interval", "json", "jsonb", "bytea"),
	codec.TypeUUID:          textual("uuid"),
	codec.TypeDecimal:       textual("numeric"),
	codec.TypeDate:          textual("date"),
	codec.TypeTime:          textual("time"),
	codec.TypeLocalDateTime: textual("timestamp"),
	codec.TypeDateTime:      {"timestamptz", []string{"timestamptz", "timestamp"}},
	codec.TypeBytes:         {"bytea", []string{"bytea", "json", "jsonb"}},
	codec.TypeInterval:      textual("interval"),
	codec.TypeJSON:          textual("jsonb", "json"),
}

// Compare reports every difference between models and the relations at the
// same positions, one sorted line each.
func Compare(models []Model, relations []Relation) []string {
	var lines []string
	report := func(format string, arguments ...any) { lines = append(lines, fmt.Sprintf(format, arguments...)) }
	for i, model := range models {
		var relation Relation
		if i < len(relations) {
			relation = relations[i]
		}
		switch relation.Kind {
		case "":
			report("%s: missing table for model %s; add a migration that creates it, or check the search_path", model.Table, model.Name)
			continue
		case "r", "p", "f", "v", "m":
		default:
			report("%s: is not a table or view but model %s declares it as one; rename the table or the relation", model.Table, model.Name)
			continue
		}
		// A view's columns carry no NOT NULL constraints, defaults or keys.
		view := relation.Kind == "v" || relation.Kind == "m"
		columns := make(map[string]Column, len(relation.Columns))
		var key []string
		for _, column := range relation.Columns {
			columns[column.Name] = column
			if column.Primary {
				key = append(key, column.Name)
			}
		}
		declared := make(map[string]bool, len(model.Fields))
		for _, field := range model.Fields {
			declared[field.Column] = true
			at := model.Table + "." + field.Column
			goField := model.Name + "." + field.Name
			column, found := columns[field.Column]
			if !found {
				report("%s: missing column for model field %s; add a migration, or correct the column= tag", at, goField)
				continue
			}
			if !view && !column.NotNull && !field.Nullable {
				report("%s: column allows NULL but the model field %s is %s; use value.Nullable[%s] or add NOT NULL", at, goField, field.Type, field.Type)
			}
			if !view && column.NotNull && field.Nullable {
				report("%s: column is NOT NULL but the model field %s is %s; use %s or drop NOT NULL", at, goField, field.Type, field.Inner)
			}
			if want, known := representations[field.Kind]; known && slices.Contains(judged, column.Base) {
				// An integer cannot be read back from a numeric with a scale.
				if !slices.Contains(want.accepted, column.Base) || field.Kind == codec.TypeInteger && column.Base == "numeric" && scale(column.Modifier) > 0 {
					report("%s: column type %s cannot be read or written by model field %s (%s); change the column to %s or change the field type", at, column.Type, goField, field.Type, want.column)
				}
			}
		}
		if view {
			continue
		}
		for _, column := range relation.Columns {
			if !declared[column.Name] && column.NotNull && !column.Filled {
				report("%s.%s: column is NOT NULL without a default and model %s has no field for it; add the field or give the column a DEFAULT", model.Table, column.Name, model.Name)
			}
		}
		if _, found := columns[model.Primary]; !found || relation.Kind == "f" {
			continue
		}
		// A partitioned table's key must also include its partition columns.
		if slices.Contains(key, model.Primary) && (len(key) == 1 || relation.Kind == "p") {
			continue
		}
		current := "the table has no primary key"
		if len(key) != 0 {
			current = "the primary key is (" + strings.Join(key, ", ") + ")"
		}
		report("%s.%s: %s but model %s uses this column as its key; make PRIMARY KEY (%s)", model.Table, model.Primary, current, model.Name, model.Primary)
	}
	slices.Sort(lines)
	return slices.Compact(lines)
}

// scale decodes a numeric type modifier; an unconstrained numeric has none.
func scale(modifier int64) int64 {
	if modifier < 4 {
		return 0
	}
	// PostgreSQL stores the scale as an eleven-bit signed number.
	return ((modifier-4)&0x7ff ^ 0x400) - 0x400
}
