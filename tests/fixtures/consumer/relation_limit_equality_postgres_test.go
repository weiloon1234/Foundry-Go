package consumer_test

import (
	"database/sql/driver"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/temporal"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
	"slices"
	"testing"
)

func compareLimitedKeyGrouping[K comparable](t *testing.T, sqlType string, keys []K, stored []any, opts ...orm.ColumnOption[K]) {
	t.Helper()
	db := pgtest.Isolate(t).Open(t)
	ctx := t.Context()
	if sqlType == "text COLLATE limit_casefold" {
		rows, err := db.Query(ctx, `SELECT 1 FROM pg_collation WHERE collprovider='i' LIMIT 1`)
		if err != nil {
			t.Fatal(err)
		}
		available := rows.Next()
		rowErr := rows.Err()
		rows.Close()
		if rowErr != nil {
			t.Fatal(rowErr)
		}
		if !available {
			t.Skip("server has no ICU collations")
		}
		if _, err := db.Exec(ctx, `CREATE COLLATION limit_casefold (provider=icu,locale='und-u-ks-level2',deterministic=false)`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(ctx, `CREATE TABLE limit_children(id bigint PRIMARY KEY,fk `+sqlType+`,rank bigint NOT NULL,deleted_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	for i, key := range stored {
		if _, err := db.Exec(ctx, `INSERT INTO limit_children VALUES ($1,$2,0,NULL)`, int64(i+1), key); err != nil {
			t.Fatal(err)
		}
	}
	p, c := defineLimitedKeyTables(opts...)
	rel := orm.HasManyOf(p.Children, p.KeyValue, c.FK)
	parents := make([]limitedParent[K], len(keys))
	for i, key := range keys {
		parents[i] = limitedParent[K]{ID: int64(i + 1), Key: value.Of(key)}
	}
	for _, reverse := range []bool{false, true} {
		if reverse {
			slices.Reverse(parents)
		}
		unlimited, err := orm.LoadFrom(ctx, db, p.Query().With(rel), parents)
		if err != nil {
			t.Fatal(err)
		}
		counter := &limitRecorder{Executor: db}
		limited, err := orm.LoadFrom(ctx, counter, p.Query().With(rel.Limit(1)), parents)
		if err != nil {
			t.Fatal(err)
		}
		if counter.calls != 1 {
			t.Fatalf("expected one batch: %d", counter.calls)
		}
		total := 0
		for i, parent := range limited {
			got, loaded := parent.Children.Get()
			want, _ := unlimited[i].Children.Get()
			if !loaded || len(got) != len(want) {
				t.Fatalf("parent %d grouping changed: got %d, want %d", i, len(got), len(want))
			}
			for j := range got {
				if got[j].ID != want[j].ID {
					t.Fatal("changed child identity")
				}
			}
			total += len(got)
		}
		if total != len(stored) {
			t.Fatalf("children duplicated or lost: %d", total)
		}
	}
}

func TestLimitedRelationSQLEquality(t *testing.T) {
	compareLimitedKeyGrouping(t, "text COLLATE limit_casefold", []string{"a", "A"}, []any{"a"})
}

func TestLimitedRelationFallbackKeys(t *testing.T) {
	t.Run("float64", func(t *testing.T) {
		compareLimitedKeyGrouping(t, "float8", []float64{1.5, 2.5}, []any{float64(1.5), float64(2.5)})
	})
	t.Run("xid", func(t *testing.T) {
		// xid has equality but no ordering operator; the driver decodes it to a number.
		c := codec.New(func(v string) (driver.Value, error) { return v, nil }, func(raw any) (string, error) { return fmt.Sprint(raw), nil })
		compareLimitedKeyGrouping(t, "xid", []string{"10", "20"}, []any{"10", "20"}, orm.Codec(c.WithParameterType(codec.TypeText)))
	})
	t.Run("interval", func(t *testing.T) {
		compareLimitedKeyGrouping(t, "interval", []temporal.Interval{temporal.Days(1), temporal.Days(2)}, []any{"1 day", "2 days"}, orm.Codec(codec.Interval()))
	})
	for _, specified := range []bool{false, true} {
		t.Run(fmt.Sprintf("bytes_kind_%v", specified), func(t *testing.T) {
			c := codec.New(func(v [2]byte) (driver.Value, error) { return []byte{v[0], v[1]}, nil }, func(raw any) ([2]byte, error) {
				data, ok := raw.([]byte)
				if !ok || len(data) != 2 {
					return [2]byte{}, fmt.Errorf("invalid binary key")
				}
				return [2]byte{data[0], data[1]}, nil
			})
			if specified {
				c = c.WithParameterType(codec.TypeBytes)
			}
			compareLimitedKeyGrouping(t, "bytea", [][2]byte{{0, 1}, {0, 2}}, []any{[]byte{0, 1}, []byte{0, 2}}, orm.Codec(c))
		})
	}
}
