package orm_test

import (
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

type moodInput struct {
	ID   int64
	Name string
}
type moodInputTable struct {
	orm.Table[moodInput, int64]
	Name orm.Text[moodInput, string]
}
type moodCopy struct {
	ID    int64 `foundry:"default=database"`
	Name  string
	State string
}
type moodCopyTable struct {
	orm.Table[moodCopy, int64]
	Name  orm.Text[moodCopy, string]
	State orm.Column[moodCopy, string]
}

func TestPostgresInsertSelectStoresFixedNativeEnumInput(t *testing.T) {
	db := pgtest.Open(t)
	namespace := pgtest.Namespace(t, db)
	source := orm.Define("mood_inputs", func(b orm.Builder[moodInput], m *moodInput) moodInputTable {
		return moodInputTable{orm.TableOf(b, &m.ID), orm.TextOf(b, &m.Name)}
	})
	copies := orm.Define("mood_copies", func(b orm.Builder[moodCopy], m *moodCopy) moodCopyTable {
		return moodCopyTable{orm.TableOf(b, &m.ID), orm.TextOf(b, &m.Name), orm.ColumnOf(b, &m.State, orm.Codec(codec.String[string]().WithoutCollation()))}
	})
	err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, ddl := range []string{
			`SET LOCAL search_path TO "` + namespace + `"`,
			`CREATE TYPE copy_mood AS ENUM ('calm','busy')`,
			`CREATE TABLE mood_inputs(id bigint PRIMARY KEY,name text NOT NULL)`,
			`INSERT INTO mood_inputs(id,name) VALUES(1,'first'),(2,'second')`,
			`CREATE TABLE mood_copies(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,name text NOT NULL,state copy_mood NOT NULL)`,
		} {
			if _, err := tx.Exec(t.Context(), ddl); err != nil {
				return err
			}
		}
		inserted, err := rows.InsertFrom(rows.From(source.Query()), copies.Query(), rows.MapInsert(copies.Name, expr.Value(source.Name))).
			Values(orm.Set(copies.State, "busy")).Exec(t.Context(), tx)
		if err != nil {
			return err
		}
		var stored int64
		if err := database.ScanOne(t.Context(), tx, `SELECT count(*) FROM mood_copies WHERE state='busy'`, nil, &stored); err != nil {
			return err
		}
		if inserted != 2 || stored != 2 {
			return errors.New("fixed enum input was not stored for every selected row")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
