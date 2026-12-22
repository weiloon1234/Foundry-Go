package orm

import (
	"reflect"
	"regexp"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/schemacheck"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// ormSchema is promoted by table schemas; relation descriptors do not have it.
func (t Table[M, K]) ormSchema() *tableCore { return t.core }

// FoundrySchemaModels describes declared tables for a live schema comparison,
// after Check accepts them. Relation descriptors own no table and are skipped.
// Example: FoundrySchemaModels(sqlowner.Metadata(), Orders).
func FoundrySchemaModels(seal sqlowner.MetadataSeal, tables ...CheckedTable) ([]schemacheck.Model, error) {
	if !seal.Valid() {
		return nil, safeerror.NewFault(fault.Invalid, "invalid SQL owner capability")
	}
	if err := Check(tables...); err != nil {
		return nil, err
	}
	models := make([]schemacheck.Model, 0, len(tables))
	for _, table := range tables {
		schema, ok := table.(interface{ ormSchema() *tableCore })
		if !ok {
			continue
		}
		core := schema.ormSchema()
		described := schemacheck.Model{Table: core.model.Table, Name: core.typ.Name(), Primary: core.model.Primary}
		for _, column := range core.columns {
			described.Fields = append(described.Fields, schemacheck.Field{
				Column: column.metadata.Name, Name: column.field.Name,
				Type: schemaTypeName(column.field.Type), Inner: schemaTypeName(column.stored),
				Nullable: column.metadata.Nullable, Kind: column.kind,
			})
		}
		models = append(models, described)
	}
	if len(models) == 0 {
		return nil, invalid("no model tables to compare; pass the application's declared tables")
	}
	return models, nil
}

var schemaTypePath = regexp.MustCompile(`(?:[A-Za-z0-9_.~-]+/)+`)

// schemaTypeName drops import paths, which reflect retains in type arguments.
func schemaTypeName(typ reflect.Type) string {
	return schemaTypePath.ReplaceAllString(typ.String(), "")
}
