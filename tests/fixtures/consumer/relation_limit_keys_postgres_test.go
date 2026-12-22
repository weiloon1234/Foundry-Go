package consumer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/relation"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
	"strings"
	"testing"
)

type limitedParent[K comparable] struct {
	ID       int64
	Key      value.Nullable[K]
	Children relation.Many[limitedChild[K]]
}
type limitedChild[K comparable] struct {
	ID        int64
	FK        K
	Rank      int64
	DeletedAt value.Nullable[temporal.DateTime]
}
type limitedParentTable[K comparable] struct {
	orm.Table[limitedParent[K], int64]
	KeyValue orm.NullableColumn[limitedParent[K], K]
	Children orm.Many[limitedParent[K], limitedChild[K]]
}
type limitedChildTable[K comparable] struct {
	orm.Table[limitedChild[K], int64]
	FK        orm.Column[limitedChild[K], K]
	Rank      orm.Number[limitedChild[K], int64]
	DeletedAt orm.SoftDelete[limitedChild[K], temporal.DateTime]
}
type limitRecorder struct {
	database.Executor
	sql   string
	args  []any
	calls int
}

func (r *limitRecorder) Query(ctx context.Context, sql string, args ...any) (*database.Rows, error) {
	r.sql = sql
	r.args = args
	r.calls++
	return r.Executor.Query(ctx, sql, args...)
}

func exerciseLimitKeys[K comparable](t *testing.T, sqlType string, keys []K, arguments []any) {
	t.Helper()
	db := pgtest.Isolate(t).Open(t)
	ctx := t.Context()
	if sqlType == "limit_enum" {
		if _, err := db.Exec(ctx, `CREATE TYPE limit_enum AS ENUM ('a','b','c')`); err != nil {
			t.Fatal(err)
		}
	}
	if sqlType == "limit_domain" {
		if _, err := db.Exec(ctx, `CREATE DOMAIN limit_domain AS text CHECK (VALUE <> '')`); err != nil {
			t.Fatal(err)
		}
	}
	if sqlType == "citext" {
		rows, err := db.Query(ctx, `SELECT 1 FROM pg_extension WHERE extname='citext'`)
		if err != nil {
			t.Fatal(err)
		}
		available := rows.Next()
		rows.Close()
		if !available {
			t.Skip("citext extension not installed")
		}
	}
	for _, sql := range []string{`CREATE TABLE limit_parents(id bigint PRIMARY KEY,key ` + sqlType + `)`, `CREATE TABLE limit_children(id bigint PRIMARY KEY,fk ` + sqlType + `,rank bigint NOT NULL,deleted_at timestamptz)`, `CREATE INDEX ON limit_children(fk,rank DESC,id ASC)`} {
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	p, c := defineLimitedKeyTables[K]()
	// Three populated keys have zero, two and many children; a fourth local key is NULL.
	const many = 10000
	for i, n := range []int{0, 2, many} {
		if n == 0 {
			continue
		}
		if _, err := db.Exec(ctx, `INSERT INTO limit_children SELECT $1::bigint+g,$2,(g/2),NULL FROM generate_series(1,$3::int) g`, int64(i*100000), arguments[i], n); err != nil {
			t.Fatal(err)
		}
	}
	// Soft delete the last child of the third key; its ids start after 200000.
	if _, err := db.Exec(ctx, `UPDATE limit_children SET deleted_at=now() WHERE id=$1`, int64(200000+many)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO limit_children VALUES (400000,$1,99999,NULL)`, arguments[2]); err != nil {
		t.Fatal(err)
	}
	// A bulk load has no statistics yet; the plan assertion below needs them, as a live table has.
	if _, err := db.Exec(ctx, `ANALYZE limit_children`); err != nil {
		t.Fatal(err)
	}
	rel := orm.HasManyOf(p.Children, p.KeyValue, c.FK).OrderBy(orm.Desc(c.Rank)).Limit(2)
	parents := []limitedParent[K]{{ID: 1, Key: value.Of(keys[0])}, {ID: 2, Key: value.Of(keys[1])}, {ID: 3, Key: value.Of(keys[2])}, {ID: 4}, {ID: 5, Key: value.Of(keys[2])}}
	recorder := &limitRecorder{Executor: db}
	q := orm.WithRelationLimits(p.Query().With(rel), orm.RelationLimits{BatchSize: 2, MaxRows: 10, MaxDepth: 4})
	loaded, err := orm.LoadFrom(ctx, recorder, q, parents)
	if err != nil {
		t.Fatal(err)
	}
	if recorder.calls != 2 {
		t.Fatalf("batch statements: %d", recorder.calls)
	}
	for i, want := range []int{0, 2, 2, 0, 2} {
		got, ok := loaded[i].Children.Get()
		if !ok || len(got) != want {
			t.Fatalf("parent %d: %d loaded=%v", i, len(got), ok)
		}
	}
	chosen, _ := loaded[2].Children.Get()
	if chosen[0].ID != 200000+many-2 || chosen[1].ID != 200000+many-1 {
		t.Fatalf("order/tie/visibility: %v", chosen)
	}
	filtered, err := orm.LoadFrom(ctx, db, p.Query().With(rel.Where(orm.Lt(c.Rank, int64(3)))), parents[2:3])
	if err != nil {
		t.Fatal(err)
	}
	chosen, _ = filtered[0].Children.Get()
	if chosen[0].ID != 200004 || chosen[1].ID != 200005 {
		t.Fatal("filter did not precede limit", chosen)
	}
	defaultOrder, err := orm.LoadFrom(ctx, db, p.Query().With(orm.HasManyOf(p.Children, p.KeyValue, c.FK).Limit(2)), parents[2:3])
	if err != nil {
		t.Fatal(err)
	}
	chosen, _ = defaultOrder[0].Children.Get()
	if chosen[0].ID != 200001 || chosen[1].ID != 200002 {
		t.Fatal("missing primary-key default order")
	}
	// Explain the actual emitted limited relation query in a transaction-local planner setting.
	err = db.Transaction(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan=off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, FORMAT JSON) `+recorder.sql, recorder.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return fmt.Errorf("missing explain")
		}
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var plans []struct{ Plan map[string]any }
		if err := json.Unmarshal(raw, &plans); err != nil {
			return err
		}
		found := false
		var visit func(map[string]any) error
		visit = func(plan map[string]any) error {
			if name, _ := plan["Relation Name"].(string); name == "limit_children" && strings.Contains(fmt.Sprint(plan["Node Type"]), "Index") && plan["Actual Loops"] != float64(0) {
				found = true
				if rows, ok := plan["Actual Rows"].(float64); !ok || rows != 2 {
					return fmt.Errorf("index scan did not stop: %v", plan)
				}
			}
			if children, ok := plan["Plans"].([]any); ok {
				for _, child := range children {
					if err := visit(child.(map[string]any)); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := visit(plans[0].Plan); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no bounded index scan")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLimitedRelationKeyTypes(t *testing.T) {
	t.Parallel()
	// Each key type runs in its own isolated schema.
	t.Run("bigint", func(t *testing.T) {
		t.Parallel()
		exerciseLimitKeys(t, "bigint", []int64{1, 2, 3}, []any{int64(1), int64(2), int64(3)})
	})
	for _, kind := range []string{"varchar", "limit_enum", "limit_domain", "citext"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			exerciseLimitKeys(t, kind, []string{"a", "b", "c"}, []any{"a", "b", "c"})
		})
	}
	t.Run("uuid", func(t *testing.T) {
		t.Parallel()
		var keys []model.ID[limitedParent[int64]]
		var args []any
		for i := 1; i <= 3; i++ {
			text := fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
			id, err := model.ParseID[limitedParent[int64]](text)
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, id)
			args = append(args, text)
		}
		exerciseLimitKeys(t, "uuid", keys, args)
	})
}

func defineLimitedKeyTables[K comparable](opts ...orm.ColumnOption[K]) (limitedParentTable[K], limitedChildTable[K]) {
	p := orm.Define("limit_parents", func(b orm.Builder[limitedParent[K]], m *limitedParent[K]) limitedParentTable[K] {
		return limitedParentTable[K]{orm.TableOf(b, &m.ID), orm.NullableColumnOf(b, &m.Key, opts...), orm.ManyOf(b, &m.Children)}
	})
	c := orm.Define("limit_children", func(b orm.Builder[limitedChild[K]], m *limitedChild[K]) limitedChildTable[K] {
		return limitedChildTable[K]{orm.TableOf(b, &m.ID), orm.ColumnOf(b, &m.FK, opts...), orm.NumberOf(b, &m.Rank), orm.SoftDeleteOf(b, &m.DeletedAt)}
	}, orm.WithGlobalScopes(func(c limitedChildTable[K]) []orm.GlobalScope[limitedChild[K]] {
		return []orm.GlobalScope[limitedChild[K]]{orm.Scope(c.Table, "visible_rank", func(context.Context) (orm.Predicate[limitedChild[K]], error) {
			return orm.Lt(c.Rank, int64(60000)), nil
		})}
	}))
	return p, c
}
