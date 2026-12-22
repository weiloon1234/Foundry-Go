package schemacheck

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// One statement covers at most maxTables tables and maxColumns of their columns.
const (
	maxTables  = 4096
	maxColumns = 1 << 17
)

// to_regclass resolves each quoted name through the session's search_path,
// exactly as the compiled statements' table references do.
const catalogueQuery = `WITH RECURSIVE wanted AS (
SELECT w.slot, pg_catalog.to_regclass(w.name)::pg_catalog.oid AS relation
FROM pg_catalog.jsonb_array_elements_text($1::pg_catalog.text::pg_catalog.jsonb) WITH ORDINALITY AS w(name, slot)
), fields AS (
SELECT w.slot, a.attnum, a.attname, a.atttypid AS type, a.atttypmod AS modifier, a.attnotnull AS required,
a.atthasdef OR a.attidentity <> '' OR a.attgenerated <> '' AS filled
FROM wanted w JOIN pg_catalog.pg_attribute a ON a.attrelid = w.relation AND a.attnum > 0 AND NOT a.attisdropped
), resolved AS (
SELECT slot, attnum, type, modifier, required, filled FROM fields
UNION ALL
SELECT r.slot, r.attnum, d.typbasetype, CASE WHEN r.modifier = -1 THEN d.typtypmod ELSE r.modifier END,
r.required OR d.typnotnull, r.filled OR d.typdefaultbin IS NOT NULL
FROM resolved r JOIN pg_catalog.pg_type d ON d.oid = r.type AND d.typtype = 'd'
), live AS (
SELECT f.slot, f.attnum, f.attname, pg_catalog.format_type(f.type, f.modifier) AS declared,
CASE WHEN n.nspname = 'pg_catalog' THEN t.typname::pg_catalog.text ELSE '' END AS base,
r.modifier, r.required, r.filled
FROM fields f
JOIN resolved r ON r.slot = f.slot AND r.attnum = f.attnum
JOIN pg_catalog.pg_type t ON t.oid = r.type AND t.typtype <> 'd'
JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
)
SELECT w.slot, COALESCE(c.relkind::pg_catalog.text, ''), COALESCE(l.attname::pg_catalog.text, ''),
COALESCE(l.declared, ''), COALESCE(l.base, ''), COALESCE(l.modifier, -1)::pg_catalog.int8,
COALESCE(l.required, false), COALESCE(l.filled, false),
EXISTS (SELECT 1 FROM pg_catalog.unnest(i.indkey::pg_catalog.int2[]) WITH ORDINALITY AS k(num, place)
WHERE k.num = l.attnum AND k.place <= i.indnkeyatts)
FROM wanted w
LEFT JOIN pg_catalog.pg_class c ON c.oid = w.relation
LEFT JOIN live l ON l.slot = w.slot
LEFT JOIN pg_catalog.pg_index i ON i.indrelid = w.relation AND i.indisprimary
ORDER BY w.slot, l.attnum
LIMIT $2`

// Read returns the live relation for each declared table name, in order. It
// reads pg_catalog only, in one statement.
func Read(ctx context.Context, executor database.Executor, models []Model) (relations []Relation, err error) {
	if len(models) > maxTables {
		return nil, safeerror.NewFault(fault.Invalid, "schema comparison has too many tables")
	}
	names := make([]string, len(models))
	for i, model := range models {
		parts := strings.Split(model.Table, ".")
		for j, part := range parts {
			parts[j] = `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
		}
		names[i] = strings.Join(parts, ".")
	}
	encoded, err := json.Marshal(names)
	if err != nil {
		return nil, safeerror.WrapFault(fault.Internal, "cannot encode schema comparison tables", err)
	}
	rows, err := executor.Query(ctx, catalogueQuery, string(encoded), int64(maxColumns+1))
	if err != nil {
		return nil, err
	}
	defer func() { err = safeerror.Join("operation failed", err, rows.Close()) }()
	relations = make([]Relation, len(models))
	count := 0
	for rows.Next() {
		var slot int64
		var kind string
		var column Column
		if err := rows.Scan(&slot, &kind, &column.Name, &column.Type, &column.Base, &column.Modifier, &column.NotNull, &column.Filled, &column.Primary); err != nil {
			return nil, err
		}
		if count++; count > maxColumns || slot < 1 || slot > int64(len(relations)) {
			return nil, safeerror.NewFault(fault.Invalid, "schema comparison result exceeds its bound")
		}
		relation := &relations[slot-1]
		relation.Kind = kind
		if column.Name != "" {
			relation.Columns = append(relation.Columns, column)
		}
	}
	return relations, rows.Err()
}
