package orm_test

import (
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/internal/goroutinetest"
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

// Every returned row once had a goroutine of its own. The runtime may start a few
// goroutines meanwhile.
func TestPostgresInsertManyStartsNoGoroutineForEachRow(t *testing.T) {
	db := pgtest.Open(t)
	namespace := pgtest.Namespace(t, db)
	inputs := orm.Define("mood_inputs", func(b orm.Builder[moodInput], m *moodInput) moodInputTable {
		return moodInputTable{orm.TableOf(b, &m.ID), orm.TextOf(b, &m.Name)}
	})
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, statement := range []string{`SET LOCAL search_path TO "` + namespace + `"`, `CREATE TABLE mood_inputs(id bigint PRIMARY KEY,name text NOT NULL)`} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		next := int64(0)
		insert := func(count int) int {
			values := make([][]orm.Assignment[moodInput], count)
			for i := range values {
				next++
				values[i] = []orm.Assignment[moodInput]{orm.Set(inputs.Key(), next), orm.Set(inputs.Name, "calm")}
			}
			return goroutinetest.Started(func() {
				items, err := orm.InsertMany(t.Context(), tx, inputs.Table, values)
				if err != nil || len(items) != count || items[count-1].ID != next {
					t.Fatal(len(items), err)
				}
			})
		}
		insert(1)
		if one, many := insert(1), insert(200); many-one > 50 {
			t.Fatalf("%d goroutines for 200 rows, %d for one", many, one)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
