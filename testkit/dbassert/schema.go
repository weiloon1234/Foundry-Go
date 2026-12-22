package dbassert

import (
	"context"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/internal/schemacheck"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// SchemaMatches compares every declared model table with the live PostgreSQL
// catalogue and reports all differences at once, one sorted line each. Run it
// after migrations. Tables resolve through the executor's search_path, and only
// pg_catalog is read. It reports missing tables and columns, NOT NULL columns
// without a default that the model omits, nullability and primary key
// differences, and column types the field's codec cannot read or write.
// Codecs without a declared SQL representation, and column types outside the
// common built-in scalars, are not judged. Extra nullable or defaulted columns
// are accepted. Example: dbassert.SchemaMatches(t, t.Context(), db, Orders, Users).
func SchemaMatches(t testing.TB, ctx context.Context, executor database.Executor, tables ...orm.CheckedTable) {
	t.Helper()
	if executor == nil {
		t.Error("database schema comparison requires an executor")
		return
	}
	models, err := orm.FoundrySchemaModels(sqlowner.Metadata(), tables...)
	if err != nil {
		t.Errorf("database schema comparison failed: %v", err)
		return
	}
	relations, err := schemacheck.Read(ctx, executor, models)
	if err != nil {
		t.Errorf("database schema query failed: %v", err)
		return
	}
	if differences := schemacheck.Compare(models, relations); len(differences) != 0 {
		t.Errorf("database schema does not match the models:\n%s", strings.Join(differences, "\n"))
	}
}
