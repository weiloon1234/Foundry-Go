package jsonqueries_test

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"strings"
	"testing"

	"foundry.test/consumer/jsonqueries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	rowset "github.com/weiloon1234/Foundry-Go/database/orm/rows"
)

func TestPostgresJSONInvalidStoredShapeDiscardsCollectedRows(t *testing.T) {
	runJSON(t, func(tx *database.Tx, _ []jsonqueries.Document) error {
		// An external writer can bypass the Go schema. Hydration must still validate.
		if _, err := tx.Exec(t.Context(), `UPDATE json_documents SET settings='{"unknown":true}'::jsonb WHERE id=3`); err != nil {
			return err
		}
		q, f := jsonqueries.Documents.Query(), jsonqueries.Documents
		rows, err := orm.All(t.Context(), tx, q.OrderBy(orm.Asc(f.Key())))
		if err == nil || rows != nil {
			t.Fatal("bad shape returned partial models", rows, err)
		}
		message := err.Error()
		for _, text := range []string{"column json_documents.settings: ", "invalid typed JSON value or schema: $: the object has a member that the Go type does not declare"} {
			if strings.Count(message, text) != 1 {
				t.Fatalf("%q is not in the error once: %s", text, message)
			}
		}
		if strings.Contains(message, "unknown") || strings.Contains(message, "\n") {
			t.Fatal("the error must name the column and the mismatch once, without the stored key", message)
		}
		if rows, err := rowset.ReadScalar(rowset.SelectScalar(rowset.From(q.OrderBy(orm.Asc(f.Key()))), expr.AsSelected(expr.Row(expr.Value(f.Settings))))).All(t.Context(), tx); err == nil || rows != nil {
			t.Fatal("bad shape returned partial JSON values", rows, err)
		}
		// A decode error is not a SQL transaction error; subsequent valid reads work.
		if row, err := orm.RequireKey(t.Context(), tx, jsonqueries.Documents.Table, 1); err != nil || row.ID != 1 {
			t.Fatal(row, err)
		}
		return nil
	})
}
